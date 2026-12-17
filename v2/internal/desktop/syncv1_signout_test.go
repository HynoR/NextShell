package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// "Sync now" pressed while sign-out waits on the server's revoke must not start a loop: its pull would land
// after SignOutSync and write the dropped space's records and secrets back.
func TestSyncNowDuringSignOutWritesNothingBack(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	var armed atomic.Bool
	revokeArrived, releaseRevoke := make(chan struct{}, 1), make(chan struct{})
	changesReady, releaseChanges := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/devices/") {
			revokeArrived <- struct{}{}
			<-releaseRevoke
		}
		if armed.Load() && strings.HasSuffix(r.URL.Path, "/changes") {
			rec := httptest.NewRecorder()
			ref.ServeHTTP(rec, r)
			select {
			case changesReady <- struct{}{}:
			default:
			}
			<-releaseChanges
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			return
		}
		ref.ServeHTTP(w, r)
	}))
	defer server.Close()
	p := desktopFixture(t)
	ctx := context.Background()
	other, _ := syncapi.New(server.URL, "", syncapi.Options{})
	if _, e := other.Login(ctx, syncapi.DeviceLogin{User: "alice", Password: "alice-pw", DeviceName: "other"}); e != nil {
		t.Fatal(e)
	}
	spaces, _ := other.Spaces(ctx)
	personal := spaces[0].ID
	push := func(name string) string {
		id := storage.ID()
		data := `{"id":"` + id + `","name":"` + name + `","host":"10.0.0.1","port":22,"user":"root","auth":"password"}`
		sec := "pw-" + name
		if _, e := other.Push(ctx, personal, []syncapi.Change{{Kind: "connection", ID: id, Data: []byte(data), Secret: &sec}}); e != nil {
			t.Fatal(e)
		}
		return id
	}
	first := push("first")
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, e := p.store.Connection(first); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first sync did not arrive")
		}
	}
	late := push("late")
	armed.Store(true)
	p.SyncSignOut(false)
	<-revokeArrived
	p.SyncNow() // the settings "Sync now" button
	select {
	case <-changesReady: // the bug: a sync started; it is held until sign-out finished
	case <-time.After(300 * time.Millisecond):
	}
	close(releaseRevoke)
	for deadline := time.Now().Add(5 * time.Second); p.SyncOverview().SignedIn; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("sign-out did not finish")
		}
	}
	time.Sleep(100 * time.Millisecond)
	close(releaseChanges)
	time.Sleep(500 * time.Millisecond)
	if c, e := p.store.Connection(late); e == nil {
		t.Fatalf("after sign-out a synced host is back (scope %s), %d secrets on disk", c.ScopeID(), p.store.SecretCount())
	}
	if n := p.store.SecretCount(); n != 0 {
		t.Fatalf("%d secrets on disk after sign-out", n)
	}
}

// No sync loop outlives sign-out, even when "Sync now" was pressed while the revoke was on the wire.
func TestSyncNowDuringSignOutLeavesNoLoopRunning(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	revoking, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/devices/") {
			close(revoking)
			<-release
		}
		ref.ServeHTTP(w, r)
	}))
	defer server.Close()
	p := desktopFixture(t)
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })

	p.SyncSignOut(false)
	select {
	case <-revoking:
	case <-time.After(5 * time.Second):
		t.Fatal("revoke not reached")
	}
	p.SyncNow() // the settings page still shows 立即同步 while the revoke is on the wire
	time.Sleep(300 * time.Millisecond)
	close(release)
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已退出登录") })

	s := p.sync
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("a sync loop is still running after sign-out finished")
		}
	}
}

// A start that read the account just before sign-out began (立即同步 with no loop running) must not install
// its loop once sign-out has finished: its token is stale and its pull would write the removed spaces back.
func TestStartThatReadTheAccountBeforeSignOutInstallsNoLoop(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	defer server.Close()
	p := desktopFixture(t)
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	p.stopSync() // no loop running, as after a failed start

	read, release := make(chan struct{}), make(chan struct{})
	syncStartRead = func() { close(read); <-release }
	defer func() { syncStartRead = nil }()
	started := make(chan struct{})
	go func() { p.startSync(); close(started) }()
	<-read
	p.SyncSignOut(false)
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已退出登录") })
	close(release)
	<-started

	s := p.sync
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done != nil {
		t.Fatal("a sync loop was installed after sign-out finished")
	}
}
