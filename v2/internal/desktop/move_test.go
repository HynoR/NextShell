package desktop

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// A host moved into the personal space, kept at sign-out and met again in the space after signing in: an
// open session knows it under each new ID, and its old ID never leads away from the one that is there.
func TestMovedHostIsFoundUnderItsNewID(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	defer server.Close()
	p := desktopFixture(t)
	personal := func() string {
		t.Helper()
		p.SyncSignIn(server.URL, "", "alice", "alice-pw", "")
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if o := p.SyncOverview(); o.State == "idle" && o.LastSync != "" && len(o.Spaces) == 1 {
				p.Poll() // the message that it signed in
				return o.Spaces[0].ID
			}
			if time.Now().After(deadline) {
				t.Fatal("no personal space", p.SyncOverview())
			}
		}
	}
	space := personal()
	host := model.Connection{ID: p.NewID(), Name: "box", Host: "10.0.0.5", Port: 22, User: "root", Auth: "password"}
	secret := "pw"
	if e := p.SaveConnection(host, &secret); e != nil {
		t.Fatal(e)
	}
	p.mu.Lock()
	p.credentials["tab"] = host
	p.mu.Unlock()
	session := func() string {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.credentials["tab"].ID
	}

	m, e := p.MoveToScope(space, "", []string{host.ID}, nil)
	if e != nil {
		t.Fatal(e)
	}
	inSpace := m.IDs[host.ID]
	if inSpace == "" || p.current(host.ID) != inSpace || session() != inSpace {
		t.Fatal("after the move", inSpace, p.current(host.ID), session())
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if changes, _ := p.store.SyncPendingChanges(space); len(changes) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not pushed")
		}
	}

	p.SyncSignOut(true)
	kept := ""
	awaitEvent(t, p, func(e appui.Event) bool {
		if e.Moved != nil {
			kept = e.Moved[inSpace]
		}
		return strings.HasPrefix(e.Message, "已退出登录") && strings.Contains(e.Message, "1 个主机已保留")
	})
	if kept == "" || p.current(host.ID) != kept || session() != kept {
		t.Fatal("after signing out", kept, p.current(host.ID), session())
	}
	if c, e := p.store.Connection(kept); e != nil || c.ScopeID() != model.LocalScope || c.Secret != "pw" {
		t.Fatalf("%+v %v", c, e)
	}

	personal()
	if p.current(inSpace) != inSpace || p.current(kept) != kept {
		t.Fatal("signed in again", p.current(inSpace), p.current(kept))
	}
	// Moved in, the copy becomes the one that is there.
	if m, e = p.MoveToScope(space, "", []string{kept}, nil); e != nil || m.Merged != 1 {
		t.Fatal(m, e)
	}
	if p.current(kept) != inSpace || p.current(inSpace) != inSpace || session() != inSpace {
		t.Fatal("moved in again", p.current(kept), p.current(inSpace), session())
	}
}
