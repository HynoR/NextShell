package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

func TestSyncSignInCopyAndSignOut(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	defer server.Close()
	p := desktopFixture(t)

	p.SyncSignIn(server.URL, "", "alice", "wrong", "")
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message == "用户名或密码错误" })
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	var personal string
	deadline := time.Now().Add(5 * time.Second)
	for personal == "" && time.Now().Before(deadline) {
		for _, sp := range p.SyncOverview().Spaces {
			if sp.Personal {
				personal = sp.ID
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if personal == "" {
		t.Fatal("no personal space after sign-in", p.SyncOverview())
	}
	o := p.SyncOverview()
	if !o.SignedIn || o.User != "alice" || o.Role != "admin" {
		t.Fatal(o)
	}

	host := model.Connection{ID: p.NewID(), Name: "box", Host: "10.0.0.5", Port: 22, User: "root", Auth: "password"}
	secret := "pw"
	if e := p.SaveConnection(host, &secret); e != nil {
		t.Fatal(e)
	}
	if e := p.SyncCopy(personal, []string{host.ID}); e != nil {
		t.Fatal(e)
	}
	// The copy reaches the server within a sync.
	c, _ := syncapi.New(server.URL, "", syncapi.Options{})
	c.Login(context.Background(), syncapi.DeviceLogin{User: "alice", Password: "alice-pw"})
	for deadline = time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		ch, e := c.Changes(context.Background(), personal, "", 0)
		if e == nil && len(ch.Records) == 1 && ch.Records[0].Secret != nil && *ch.Records[0].Secret == "pw" {
			break
		}
	}
	if ch, _ := c.Changes(context.Background(), personal, "", 0); len(ch.Records) != 1 {
		t.Fatalf("server has %d records", len(ch.Records))
	}

	p.SyncSignOut(false)
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已退出登录") })
	if p.SyncOverview().SignedIn {
		t.Fatal("still signed in")
	}
	s, _ := p.Snapshot()
	if len(s.Connections) != 1 || s.Connections[0].ID != host.ID || len(s.Spaces) != 0 {
		t.Fatalf("after sign-out: %d hosts, %d spaces", len(s.Connections), len(s.Spaces))
	}
	// The device was revoked on the server.
	ds, _ := c.Devices(context.Background())
	if len(ds) != 1 {
		t.Fatalf("devices left: %d", len(ds))
	}
}

// Signing in does not hold the lock the status UI reads, and shutting down cancels it.
func TestSyncSignInDoesNotBlockStatus(t *testing.T) {
	p := desktopFixture(t)
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer server.Close()
	defer p.Shutdown()
	p.SyncSignIn(server.URL, "", "alice", "pw", "")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("sign-in not started")
	}
	done := make(chan struct{})
	go func() { p.SyncOverview(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a network sign-in held the status lock")
	}
}

// stopSync returns only once the loop has: a sync still writing after sign-out would put the spaces
// and their secrets back.
func TestStopSyncWaitsForTheLoop(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	defer server.Close()
	p := desktopFixture(t)
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	syncLoopExited = func() { time.Sleep(200 * time.Millisecond) } // the loop's last writes, slowed down
	defer func() { syncLoopExited = nil }()
	s := p.sync
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	p.stopSync()
	select {
	case <-done:
	default:
		t.Fatal("stopSync returned with the loop still running")
	}
}

// An edit made while a push is on the wire goes out within seconds, not at the next 30 s pull.
func TestEditDuringSyncIsPushedSoon(t *testing.T) {
	t.Parallel()
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	pushing := make(chan struct{}, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/records") {
			pushing <- struct{}{}
			time.Sleep(300 * time.Millisecond)
		}
		ref.ServeHTTP(w, r)
	}))
	defer server.Close()
	p := desktopFixture(t)
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	var personal string
	for deadline := time.Now().Add(5 * time.Second); personal == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, sp := range p.SyncOverview().Spaces {
			if sp.Personal {
				personal = sp.ID
			}
		}
	}
	save := func(name string) {
		if e := p.SaveCommand(model.Command{ID: p.NewID(), Name: name, Text: name, Meta: model.Meta{Scope: personal}}); e != nil {
			t.Fatal(e)
		}
	}
	save("first")
	<-pushing // the first edit is on the wire: make the second now
	save("second")
	c, _ := syncapi.New(server.URL, "", syncapi.Options{})
	c.Login(context.Background(), syncapi.DeviceLogin{User: "alice", Password: "alice-pw"})
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if ch, e := c.Changes(context.Background(), personal, "", 0); e == nil && len(ch.Records) == 2 {
			return
		}
	}
	t.Fatal("the edit made during a push was not pushed within 8 s")
}

// A panel refuses a device name with control characters or over 200 bytes.
func TestDeviceName(t *testing.T) {
	const prefix = "NextShell · " // 13 bytes
	for host, want := range map[string]string{
		"":                             "NextShell",
		" \t\r\n":                      "NextShell",
		".local":                       "NextShell",
		"\xff":                         "NextShell",
		"macbook.local":                prefix + "macbook",
		"macbook.local\n":              prefix + "macbook",
		"a\x00b\x1b[31m\u0085c":        prefix + "ab[31mc",
		"张伟的电脑":                        prefix + "张伟的电脑",
		strings.Repeat("a", 187):       prefix + strings.Repeat("a", 187),
		strings.Repeat("a", 188):       prefix + strings.Repeat("a", 187),
		strings.Repeat("机", 100):       prefix + strings.Repeat("机", 62),       // 13 + 186, one byte short of 200
		"a" + strings.Repeat("机", 100): prefix + "a" + strings.Repeat("机", 62), // exactly 200
	} {
		got := deviceNameFor(host)
		if got != want || len(got) > maxDeviceName {
			t.Errorf("%q: %q (%d bytes), want %q", host, got, len(got), want)
		}
	}
}
