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
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// A device revoked on the server (a lost laptop, someone who left) forgets the account and every
// synced space with its hosts and passwords at its next sync; its own local hosts stay.
func TestRevokedDeviceForgetsSyncedData(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	defer server.Close()
	p := desktopFixture(t)
	local := model.Connection{ID: p.NewID(), Name: "mine", Host: "10.0.0.9", Port: 22, User: "root", Auth: "password"}
	pw := "local-pw"
	if e := p.SaveConnection(local, &pw); e != nil {
		t.Fatal(e)
	}

	// An admin shares a host into a space before this device signs in.
	admin, _ := syncapi.New(server.URL, "", syncapi.Options{})
	if _, e := admin.Login(context.Background(), syncapi.DeviceLogin{User: "alice", Password: "alice-pw", DeviceName: "admin"}); e != nil {
		t.Fatal(e)
	}
	sp, e := admin.CreateSpace(context.Background(), "运维")
	if e != nil {
		t.Fatal(e)
	}
	secret := "shared-pw"
	data := []byte(`{"id":"6d9f8c4e-0000-4000-8000-000000000001","name":"db","host":"10.1.0.1","port":22,"user":"root","auth":"password"}`)
	if _, e := admin.Push(context.Background(), sp.ID, []syncapi.Change{{Kind: "connection", ID: "6d9f8c4e-0000-4000-8000-000000000001", Data: data, Secret: &secret}}); e != nil {
		t.Fatal(e)
	}

	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s, _ := p.Snapshot()
		if len(s.Connections) == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s, _ := p.Snapshot(); len(s.Connections) != 2 {
		t.Fatalf("the shared host did not arrive: %d hosts", len(s.Connections))
	}

	// Revoke this device from the admin's.
	ds, e := admin.Devices(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, d := range ds {
		if !d.Current {
			if e := admin.RevokeDevice(context.Background(), d.ID); e != nil {
				t.Fatal(e)
			}
		}
	}
	p.SyncNow()
	awaitEvent(t, p, func(e appui.Event) bool { return strings.Contains(e.Message, "已在同步服务器上注销") })
	if p.SyncOverview().SignedIn {
		t.Fatal("still signed in after the revoke")
	}
	s, _ := p.Snapshot()
	if len(s.Connections) != 1 || s.Connections[0].ID != local.ID || len(s.Spaces) != 0 {
		t.Fatalf("after the revoke: %d hosts, %d spaces", len(s.Connections), len(s.Spaces))
	}
	if n := p.store.SecretCount(); n != 1 {
		t.Fatalf("%d secrets left, want only the local host's", n)
	}
}

// A server that does not know the token (the panel was reinstalled, or restored from an old backup)
// takes nothing away: this device may hold the only copy of the synced hosts.
func TestUnknownTokenKeepsSyncedData(t *testing.T) {
	panel := func() *syncref.Server {
		s := syncref.New()
		s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
		return s
	}
	var cur atomic.Pointer[syncref.Server]
	cur.Store(panel())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { cur.Load().ServeHTTP(w, r) }))
	defer server.Close()
	p := desktopFixture(t)
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	var space string
	until("no space", func() bool {
		if s, _ := p.Snapshot(); len(s.Spaces) > 0 {
			space = s.Spaces[0].ID
		}
		return space != ""
	})
	pw := "host-pw"
	h := model.Connection{ID: p.NewID(), Name: "web", Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: space}}
	if e := p.SaveConnection(h, &pw); e != nil {
		t.Fatal(e)
	}
	p.SyncNow()
	until("the host was not pushed", func() bool { c, e := p.store.SyncPendingChanges(space); return e == nil && len(c) == 0 })

	cur.Store(panel())
	p.SyncNow()
	awaitEvent(t, p, func(e appui.Event) bool { return strings.Contains(e.Message, "没有这台设备的登录记录") })
	if o := p.SyncOverview(); o.State != "signed_out" {
		t.Fatalf("state %q", o.State)
	}
	if c, e := p.store.Connection(h.ID); e != nil || c.Secret != pw {
		t.Fatalf("the synced host is gone: %+v %v", c, e)
	}
	// As the message says: copied to this device's own hosts, it outlives signing in again.
	if e := p.SyncCopy(model.LocalScope, []string{h.ID}); e != nil {
		t.Fatal(e)
	}
	p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	s, _ := p.Snapshot()
	n := 0
	for _, c := range s.Connections {
		if c.ScopeID() == model.LocalScope && c.Host == h.Host {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d local copies after signing in again", n)
	}
}
