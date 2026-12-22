package syncengine_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncengine"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

type device struct {
	t  *testing.T
	st *storage.Store
	g  *syncengine.Engine
}

func newDevice(t *testing.T, url, user string) *device {
	t.Helper()
	return deviceAs(t, url, user, user+"-pw")
}

func deviceAs(t *testing.T, url, user, password string) *device {
	t.Helper()
	st, e := storage.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	// A panel run with a self-signed certificate is trusted by its fingerprint (panel_e2e_test.go).
	c, e := syncapi.New(url, "", syncapi.Options{Pin: os.Getenv("NEXTSHELL_E2E_PIN")})
	if e != nil {
		t.Fatal(e)
	}
	tok, e := c.Login(context.Background(), syncapi.DeviceLogin{User: user, Password: password, DeviceName: "test"})
	if e != nil {
		t.Fatal(e)
	}
	if e := st.SaveSyncAccount(storage.SyncAccount{Server: url, User: user, AccountID: tok.Account.ID, DeviceID: tok.DeviceID}, tok.Token); e != nil {
		t.Fatal(e)
	}
	return &device{t: t, st: st, g: &syncengine.Engine{Store: st, Client: c}}
}

func (d *device) sync() syncengine.Report {
	d.t.Helper()
	r, e := d.g.Sync(context.Background())
	if e != nil {
		d.t.Fatal(e)
	}
	if len(r.Rejected) > 0 {
		d.t.Fatalf("rejected: %+v", r.Rejected)
	}
	return r
}

func (d *device) space(personal bool) storage.SyncSpace {
	d.t.Helper()
	ss, _ := d.st.SyncSpaces()
	for _, s := range ss {
		if s.Personal == personal {
			return s
		}
	}
	d.t.Fatalf("no space (personal=%v): %+v", personal, ss)
	return storage.SyncSpace{}
}

func (d *device) conn(id string) model.Connection {
	d.t.Helper()
	c, e := d.st.Connection(id)
	if e != nil {
		d.t.Fatalf("connection %s: %v", id, e)
	}
	return c
}

func str(s string) *string { return &s }

func setup(t *testing.T) (*syncref.Server, string) {
	s := syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	s.AddAccount("bob", "bob-pw", syncapi.RoleAdmin)
	s.AddAccount("carol", "carol-pw", syncapi.RoleMember)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts.URL
}

func TestTwoDevicesOneAccount(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	if b.space(true).ID != p {
		t.Fatal("two devices of one account see different personal spaces")
	}
	f := model.Folder{ID: storage.ID(), Name: "生产", Meta: model.Meta{Scope: p}}
	sub := model.Folder{ID: storage.ID(), Name: "web", ParentID: f.ID, Meta: model.Meta{Scope: p}}
	k := model.Key{ID: storage.ID(), Name: "deploy", Private: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n-----END OPENSSH PRIVATE KEY-----\n", Meta: model.Meta{Scope: p}}
	for _, e := range []error{a.st.SaveFolder(f), a.st.SaveFolder(sub), a.st.SaveKey(k)} {
		if e != nil {
			t.Fatal(e)
		}
	}
	c := model.Connection{ID: storage.ID(), Name: "web-1", Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", FolderID: sub.ID, Meta: model.Meta{Scope: p}}
	if e := a.st.SaveConnection(c, str("s3cret")); e != nil {
		t.Fatal(e)
	}
	if r := a.sync(); r.Pushed != 4 {
		t.Fatalf("pushed %d", r.Pushed)
	}
	if r := a.sync(); r.Pushed != 0 || r.Pulled != 0 {
		t.Fatalf("a second sync with nothing new did %+v", r)
	}
	b.sync()
	got := b.conn(c.ID)
	if got.Name != "web-1" || got.FolderID != sub.ID || got.ScopeID() != p {
		t.Fatalf("b got %+v", got)
	}
	if sec := b.conn(c.ID).Secret; sec != "s3cret" {
		t.Fatalf("secret %q", sec)
	}
	if kk, _ := b.st.Key(k.ID); !strings.Contains(kk.Private, "BEGIN") {
		t.Fatal("key material did not sync")
	}

	// Different fields on each device merge; the same field conflicts and the server's wins.
	ca := a.conn(c.ID)
	ca.Port = 2222
	ca.Name = "web-a"
	a.st.SaveConnection(ca, nil)
	cb := b.conn(c.ID)
	cb.User = "deploy"
	cb.Name = "web-b"
	b.st.SaveConnection(cb, nil)
	a.sync()
	r := b.sync()
	if len(r.ConflictCopies) != 1 {
		t.Fatalf("conflict copies: %+v", r)
	}
	a.sync()
	for _, d := range []*device{a, b} {
		m := d.conn(c.ID)
		if m.Name != "web-a" || m.Port != 2222 || m.User != "deploy" {
			t.Fatalf("merged: %+v", m)
		}
		cp := d.conn(r.ConflictCopies[0])
		if !strings.HasPrefix(cp.Name, "web-b（冲突副本 ") || cp.User != "deploy" {
			t.Fatalf("conflict copy: %+v", cp)
		}
		if sec := d.conn(cp.ID).Secret; sec != "s3cret" {
			t.Fatalf("copy secret %q", sec)
		}
	}

	// Delete versus edit: the edit wins.
	if e := a.st.Delete("connection", r.ConflictCopies[0]); e != nil {
		t.Fatal(e)
	}
	ed := b.conn(r.ConflictCopies[0])
	ed.Host = "10.0.0.9"
	b.st.SaveConnection(ed, nil)
	a.sync()
	b.sync()
	a.sync()
	if a.conn(ed.ID).Host != "10.0.0.9" {
		t.Fatal("an edit lost to a deletion")
	}
	// A plain deletion reaches the other device, secret and all.
	if e := a.st.Delete("connection", ed.ID); e != nil {
		t.Fatal(e)
	}
	a.sync()
	b.sync()
	if _, e := b.st.Connection(ed.ID); e == nil {
		t.Fatal("deletion did not sync")
	}
	// A secret changed alone syncs.
	a.st.SaveConnection(a.conn(c.ID), str("rotated"))
	a.sync()
	b.sync()
	if sec := b.conn(c.ID).Secret; sec != "rotated" {
		t.Fatalf("rotated secret %q", sec)
	}
}

func TestSharedSpaceRoles(t *testing.T) {
	t.Parallel()
	s, url := setup(t)
	admin := newDevice(t, url, "alice")
	ctx := context.Background()
	sp, e := admin.g.Client.CreateSpace(ctx, "运维")
	if e != nil {
		t.Fatal(e)
	}
	admin.sync()
	c := model.Connection{ID: storage.ID(), Name: "db", Host: "10.0.0.2", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: sp.ID}}
	if e := admin.st.SaveConnection(c, str("pw")); e != nil {
		t.Fatal(e)
	}
	admin.sync()

	member := newDevice(t, url, "carol")
	member.sync()
	if _, e := member.st.Connection(c.ID); e == nil {
		t.Fatal("a member got a space it was not given")
	}
	var carol string
	for _, a := range []string{"carol"} {
		m := newDevice(t, url, a)
		me, _ := m.g.Client.Me(ctx)
		carol = me.ID
	}
	admin.g.Client.SetViewers(ctx, sp.ID, []string{carol})
	member.sync()
	got := member.conn(c.ID)
	if sec := member.conn(c.ID).Secret; got.Host != "10.0.0.2" || sec != "pw" {
		t.Fatalf("member's copy: %+v %q", got, sec)
	}
	shared := member.space(false)
	if shared.Writable {
		t.Fatal("a member's shared space is writable")
	}
	got.Name = "mine"
	if e := member.st.SaveConnection(got, nil); e == nil || !strings.Contains(e.Error(), "只读") {
		t.Fatalf("a member edited a read-only space: %v", e)
	}
	if e := member.st.Delete("connection", c.ID); e == nil {
		t.Fatal("a member deleted from a read-only space")
	}
	// Off the space: the local copy and its secret go.
	admin.g.Client.SetViewers(ctx, sp.ID, nil)
	r := member.sync()
	if len(r.Dropped) != 1 {
		t.Fatalf("dropped %+v", r.Dropped)
	}
	if _, e := member.st.Connection(c.ID); e == nil {
		t.Fatal("the record outlived the member's access")
	}
	if n := member.st.SecretCount(); n != 0 {
		t.Fatalf("%d secrets outlived the member's access", n)
	}
	_ = s
}

func TestRevokedDevice(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	ds, _ := a.g.Client.Devices(context.Background())
	for _, d := range ds {
		if !d.Current {
			a.g.Client.RevokeDevice(context.Background(), d.ID)
		}
	}
	if _, e := b.g.Sync(context.Background()); !errors.Is(e, syncengine.ErrRevoked) {
		t.Fatalf("got %v", e)
	}
}

func TestCursorExpiry(t *testing.T) {
	t.Parallel()
	s, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	keep := model.Command{ID: storage.ID(), Name: "uptime", Text: "uptime", Meta: model.Meta{Scope: p}}
	gone := model.Command{ID: storage.ID(), Name: "df", Text: "df -h", Meta: model.Meta{Scope: p}}
	a.st.SaveCommand(keep)
	a.st.SaveCommand(gone)
	a.sync()
	b.sync()
	a.st.Delete("command", gone.ID)
	a.sync()
	s.Collect(s.Now().Add(1e15))
	b.sync()
	cs, _ := b.st.Commands()
	if len(cs) != 1 || cs[0].ID != keep.ID {
		t.Fatalf("after a full resync: %+v", cs)
	}
}
