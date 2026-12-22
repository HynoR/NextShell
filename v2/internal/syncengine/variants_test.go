package syncengine_test

import (
	"context"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

func pendingIn(t *testing.T, d *device, space string) int {
	t.Helper()
	p, e := d.st.SyncPendingChanges(space)
	if e != nil {
		t.Fatal(e)
	}
	return len(p)
}

func localCopies(d *device) []model.Connection {
	cs, _ := d.st.Connections()
	var out []model.Connection
	for _, c := range cs {
		if c.Scope == model.LocalScope {
			out = append(out, c)
		}
	}
	return out
}

// Lost create reply, then another device of the same account edits the host before this one deletes
// it: the edit wins (as everywhere else), both devices agree, and nothing stays pending.
func TestVariantLostCreateReplyThenRemoteEditThenDelete(t *testing.T) {
	t.Parallel()
	url, lose := pushFaults(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	c := newConn(p, "x")
	a.save(c)
	lose.Store("reply")
	if _, e := a.g.Sync(context.Background()); e == nil {
		t.Fatal("want the lost reply to fail the sync")
	}
	b.sync()
	cb := b.conn(c.ID)
	cb.Port = 2222
	b.save(cb)
	b.sync()
	a.del("connection", c.ID)
	a.sync()
	a.sync()
	b.sync()
	_, ea := a.st.Connection(c.ID)
	_, eb := b.st.Connection(c.ID)
	if (ea == nil) != (eb == nil) {
		t.Fatalf("devices disagree: a=%v b=%v", ea, eb)
	}
	if n := pendingIn(t, a, p); n != 0 {
		t.Fatalf("a has %d pending", n)
	}
}

// A host moved out of a folder and the folder then deleted on one device: the folder stays deleted
// everywhere (a reference the server already dropped must not keep it).
func TestVariantFolderDeletedAfterMovingItsHostOut(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	f := model.Folder{ID: storage.ID(), Name: "f", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveFolder(f); e != nil {
		t.Fatal(e)
	}
	h := newConn(p, "h")
	h.FolderID = f.ID
	a.save(h)
	a.sync()
	b.sync()
	h = a.conn(h.ID)
	h.FolderID = ""
	a.save(h)
	a.del("folder", f.ID)
	a.sync()
	b.sync()
	a.sync()
	b.sync()
	for _, d := range []*device{a, b} {
		fs, _ := d.st.Folders()
		for _, x := range fs {
			if x.ID == f.ID {
				t.Fatal("the deleted folder came back")
			}
		}
	}
}

// A pending deletion, then made read-only: the host comes back from the server and nothing is pending.
func TestVariantReadOnlyAfterDelete(t *testing.T) {
	t.Parallel()
	s, url := setup(t)
	ctx := context.Background()
	alice := newDevice(t, url, "alice")
	sp, _ := alice.g.Client.CreateSpace(ctx, "team")
	bob := newDevice(t, url, "bob")
	me, _ := bob.g.Client.Me(ctx)
	if e := alice.g.Client.SetViewers(ctx, sp.ID, []string{me.ID}); e != nil {
		t.Fatal(e)
	}
	alice.sync()
	h := newConn(sp.ID, "host")
	alice.save(h)
	alice.sync()
	bob.sync()
	bob.del("connection", h.ID)
	n := newConn(sp.ID, "new")
	bob.save(n)
	s.SetRole("bob", "member")
	r := bob.sync()
	bob.conn(h.ID)
	if _, e := bob.st.Connection(n.ID); e == nil {
		t.Fatal("an unpushed host stayed in a read-only space")
	}
	if r.KeptLocal != 1 || len(localCopies(bob)) != 1 {
		t.Fatalf("kept %d, copies %+v", r.KeptLocal, localCopies(bob))
	}
	if c := pendingIn(t, bob, sp.ID); c != 0 {
		t.Fatalf("%d pending", c)
	}
	if r := bob.sync(); r.KeptLocal != 0 {
		t.Fatal("kept again")
	}
}
