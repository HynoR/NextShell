package syncengine_test

// Regressions: a sync must finish (or fail one space only) whatever the server and other devices did,
// and must never lose a local edit or bring back a deleted record.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// pagedServer serves syncref with every /changes page forced to one record. When failNext is set,
// the first /changes request with an `after` that follows a read from the start answers 502 once.
func pagedServer(t *testing.T) (s *syncref.Server, url string, failNext *atomic.Bool) {
	s = syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	failNext = &atomic.Bool{}
	sawFull := &atomic.Bool{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/changes") {
			q := r.URL.Query()
			if failNext.Load() {
				if q.Get("after") == "" {
					sawFull.Store(true)
				} else if sawFull.Load() && failNext.CompareAndSwap(true, false) {
					http.Error(w, "bad gateway", http.StatusBadGateway)
					return
				}
			}
			q.Set("limit", "1")
			r.URL.RawQuery = q.Encode()
		}
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return s, ts.URL, failNext
}

func newConn(scope, name string) model.Connection {
	return model.Connection{ID: storage.ID(), Name: name, Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: scope}}
}

func (d *device) save(c model.Connection) {
	d.t.Helper()
	if e := d.st.SaveConnection(c, nil); e != nil {
		d.t.Fatal(e)
	}
}

func (d *device) del(kind, id string) {
	d.t.Helper()
	if e := d.st.Delete(kind, id); e != nil {
		d.t.Fatal(e)
	}
}

// A read from the start spans pages; a tombstone above page 1 was collected. The server must not
// expire the cursor its own page 1 handed out.
func TestPagedFullPullSurvivesCollectedTombstones(t *testing.T) {
	s, url, _ := pagedServer(t)
	a := newDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	var ids []string
	for _, n := range []string{"a", "b", "c"} {
		c := newConn(p, n)
		a.save(c)
		ids = append(ids, c.ID)
	}
	a.sync()
	a.del("connection", ids[2])
	a.sync()
	s.Collect(s.Now().Add(1e15))
	b := newDevice(t, url, "alice")
	b.sync()
	b.conn(ids[0])
	b.conn(ids[1])
	if _, e := b.st.Connection(ids[2]); e == nil {
		t.Fatal("the deleted host reached the new device")
	}
}

// A full resync (cursor expired) cut off after page 1 must start over next time and still prune what
// the server no longer has.
func TestInterruptedFullResyncStillPrunes(t *testing.T) {
	s, url, failNext := pagedServer(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	x := newConn(p, "x")
	a.save(x)
	a.sync()
	b.sync()
	b.conn(x.ID)
	a.del("connection", x.ID)
	a.sync()
	for _, n := range []string{"1", "2", "3"} {
		a.save(newConn(p, n))
	}
	a.sync()
	s.Collect(s.Now().Add(1e15))
	failNext.Store(true)
	if _, e := b.g.Sync(context.Background()); e == nil {
		t.Fatal("the cut-off resync reported success")
	}
	b.sync()
	if _, e := b.st.Connection(x.ID); e == nil {
		t.Fatal("a host deleted elsewhere is still on this device")
	}
}

// pushFaults serves syncref; the next push either never reaches it (lose="request") or reaches it
// and its reply is lost (lose="reply"), both seen by the client as a 502.
func pushFaults(t *testing.T) (url string, lose *atomic.Value) {
	s := syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	lose = &atomic.Value{}
	lose.Store("")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/records") {
			switch lose.Swap("") {
			case "reply":
				s.ServeHTTP(httptest.NewRecorder(), r)
				fallthrough
			case "request":
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
		}
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, lose
}

// The server took a new host but its reply was lost; the user then deleted the host. The deletion
// must reach the server instead of the server's copy coming back.
func TestDeleteAfterLostCreateReplyStaysDeleted(t *testing.T) {
	url, lose := pushFaults(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	c := newConn(p, "x")
	a.save(c)
	lose.Store("reply")
	if _, e := a.g.Sync(context.Background()); e == nil {
		t.Fatal("the push with a lost reply reported success")
	}
	a.del("connection", c.ID)
	a.sync()
	a.sync()
	if _, e := a.st.Connection(c.ID); e == nil {
		t.Fatal("the deleted host came back")
	}
	b.sync()
	if _, e := b.st.Connection(c.ID); e == nil {
		t.Fatal("the deleted host is still on the other device")
	}
}

// A create whose push never reached the server, then deleted, needs nothing from the server.
func TestDeleteAfterFailedCreatePushNeedsNothing(t *testing.T) {
	url, lose := pushFaults(t)
	a := newDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	a.save(newConn(p, "y")) // something else pushed with it
	c := newConn(p, "x")
	a.save(c)
	lose.Store("request")
	if _, e := a.g.Sync(context.Background()); e == nil {
		t.Fatal("the lost push reported success")
	}
	a.del("connection", c.ID)
	a.sync()
	if pend, _ := a.st.SyncPendingChanges(p); len(pend) != 0 {
		t.Fatalf("still pending: %+v", pend)
	}
}

// Another device deleted a key this device's unsynced host uses. The key stays and is written back
// (an edit beats a deletion), so the host is accepted and keeps its key.
func TestRemoteDeletionOfAKeyInUseKeepsIt(t *testing.T) {
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	k := model.Key{ID: storage.ID(), Name: "k", Private: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n-----END OPENSSH PRIVATE KEY-----\n", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveKey(k); e != nil {
		t.Fatal(e)
	}
	a.sync()
	b.sync()
	c := model.Connection{ID: storage.ID(), Name: "d", Host: "10.0.0.1", Port: 22, User: "root", Auth: "key", KeyID: k.ID, Meta: model.Meta{Scope: p}}
	b.save(c)
	a.del("key", k.ID)
	a.sync()
	b.sync() // fails on rejection
	kb, e := b.st.Key(k.ID)
	if e != nil || kb.Private != k.Private {
		t.Fatalf("the key in use is gone here: %v", e)
	}
	a.sync()
	if _, e := a.st.Key(k.ID); e != nil {
		t.Fatalf("the key was not written back: %v", e)
	}
	a.conn(c.ID)
}

// A writer made read-only with an unpushed edit: the server's version shows in the space, the edit
// is kept as a copy in this device's own list, and nothing is left that cannot be deleted.
func TestReadOnlyAfterEditKeepsALocalCopy(t *testing.T) {
	s, url := setup(t)
	ctx := context.Background()
	alice := newDevice(t, url, "alice")
	sp, e := alice.g.Client.CreateSpace(ctx, "team")
	if e != nil {
		t.Fatal(e)
	}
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
	hb := bob.conn(h.ID)
	hb.Port, hb.User = 2200, "bob"
	bob.save(hb)
	s.SetRole("bob", syncapi.RoleMember)
	ha := alice.conn(h.ID)
	ha.Port = 2300
	alice.save(ha)
	alice.sync()
	r := bob.sync()
	if len(r.ConflictCopies) != 0 || r.KeptLocal != 1 {
		t.Fatalf("report %+v", r)
	}
	if got := bob.conn(h.ID); got.Port != 2300 || got.User != "root" {
		t.Fatalf("the read-only space shows %+v, not the server's version", got)
	}
	cs, _ := bob.st.Connections()
	var copies []model.Connection
	for _, c := range cs {
		if c.Scope == model.LocalScope {
			copies = append(copies, c)
		}
	}
	if len(copies) != 1 || copies[0].Port != 2200 || copies[0].User != "bob" {
		t.Fatalf("local copies %+v", copies)
	}
	if e := bob.st.Delete("connection", copies[0].ID); e != nil {
		t.Fatal(e)
	}
	if pend, _ := bob.st.SyncPendingChanges(sp.ID); len(pend) != 0 {
		t.Fatalf("pending in a read-only space: %+v", pend)
	}
	if r := bob.sync(); r.KeptLocal != 0 {
		t.Fatalf("second sync %+v", r)
	}
}

// One record ID that this device holds in another space is skipped and reported; the space and every
// space after it still sync.
func TestRecordIDHeldByAnotherSpaceIsSkipped(t *testing.T) {
	_, url := setup(t)
	ctx := context.Background()
	alice := newDevice(t, url, "alice")
	t1, _ := alice.g.Client.CreateSpace(ctx, "a-team")
	t2, _ := alice.g.Client.CreateSpace(ctx, "b-team")
	alice.sync()
	x := newConn(t1.ID, "x")
	alice.save(x)
	alice.sync()
	data := `{"id":"` + x.ID + `","name":"dup","host":"1.1.1.1","port":22,"user":"root","auth":"password"}`
	res, e := alice.g.Client.Push(ctx, t2.ID, []syncapi.Change{{Kind: "connection", ID: x.ID, Data: []byte(data)}})
	if e != nil || res.Results[0].Status != syncapi.StatusOK {
		t.Fatalf("push %v %+v", e, res)
	}
	y := newConn(t2.ID, "y")
	alice.save(y)
	alice.sync()
	bob := newDevice(t, url, "bob")
	r := bob.sync()
	if len(r.Skipped) != 1 || r.Skipped[0].ID != x.ID {
		t.Fatalf("report %+v", r)
	}
	bob.conn(y.ID)
	if got := bob.conn(x.ID); got.Scope != t1.ID || got.Name != "x" {
		t.Fatalf("x is %+v", got)
	}
	if r := bob.sync(); len(r.Skipped) != 0 {
		t.Fatalf("the cursor did not move past the skipped record: %+v", r)
	}
}

// One space failing does not stop the others.
func TestOneFailingSpaceDoesNotStopTheOthers(t *testing.T) {
	s := syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	var broken atomic.Value
	broken.Store("")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := broken.Load().(string); id != "" && strings.Contains(r.URL.Path, "/spaces/"+id+"/") {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	ctx := context.Background()
	a, b := newDevice(t, ts.URL, "alice"), newDevice(t, ts.URL, "alice")
	t1, _ := a.g.Client.CreateSpace(ctx, "a-team")
	t2, _ := a.g.Client.CreateSpace(ctx, "b-team")
	a.sync()
	b.sync()
	y := newConn(t2.ID, "y")
	a.save(y)
	a.sync()
	broken.Store(t1.ID) // sorted first by name
	if _, e := b.g.Sync(ctx); e == nil || !strings.Contains(e.Error(), "a-team") {
		t.Fatalf("sync error %v", e)
	}
	b.conn(y.ID)
}

// A deletion conflict with no current record must not cancel the re-push a merge earlier in the
// batch asked for.
func TestDeletionConflictKeepsTheMergeRepush(t *testing.T) {
	s := syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	var hook atomic.Pointer[func()]
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/records") {
			if f := hook.Swap(nil); f != nil {
				(*f)()
			}
		}
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	a, b := newDevice(t, ts.URL, "alice"), newDevice(t, ts.URL, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	c, z := newConn(p, "c"), newConn(p, "z")
	a.save(c)
	a.save(z)
	a.sync()
	b.sync()
	b.conn(z.ID)
	a.del("connection", z.ID)
	a.sync()
	b.del("connection", z.ID)    // B's pending deletion, base rev 1
	s.Collect(s.Now().Add(1e15)) // z's tombstone is gone from the server
	cb := b.conn(c.ID)
	cb.Port, cb.User = 2200, "bob"
	b.save(cb)
	// A's edit of C lands between B's pull and B's push.
	f := func() {
		ca := a.conn(c.ID)
		ca.Port, ca.Name = 2300, "c-a"
		a.save(ca)
		a.sync()
	}
	hook.Store(&f)
	if _, e := b.g.Sync(context.Background()); e != nil {
		t.Fatal(e)
	}
	if pend, _ := b.st.SyncPendingChanges(p); len(pend) > 0 {
		t.Fatalf("after one Sync %d merged changes were left unpushed", len(pend))
	}
}

// A shared space deleted on the server while this device has an unpushed host in it: the host is
// kept in this device's own list, with its password, and the report says so.
func TestDroppedSpaceKeepsUnpushedEdits(t *testing.T) {
	_, url := setup(t)
	ctx := context.Background()
	alice := newDevice(t, url, "alice")
	sp, _ := alice.g.Client.CreateSpace(ctx, "team")
	alice.sync()
	clean := newConn(sp.ID, "clean")
	alice.save(clean)
	alice.sync()
	h := newConn(sp.ID, "offline")
	if e := alice.st.SaveConnection(h, str("pw")); e != nil {
		t.Fatal(e)
	}
	if e := alice.g.Client.DeleteSpace(ctx, sp.ID); e != nil {
		t.Fatal(e)
	}
	r := alice.sync()
	if len(r.Dropped) != 1 || r.KeptLocal != 1 {
		t.Fatalf("report %+v", r)
	}
	if _, e := alice.st.Connection(clean.ID); e == nil {
		t.Fatal("a synced record of the dropped space is still here")
	}
	cs, _ := alice.st.Connections()
	var kept *model.Connection
	for i := range cs {
		if cs[i].Scope == model.LocalScope && cs[i].Host == h.Host && strings.HasPrefix(cs[i].Name, "offline") {
			kept = &cs[i]
		}
	}
	if kept == nil {
		t.Fatalf("the unpushed host is gone with the space: %+v", cs)
	}
	if pw := alice.conn(kept.ID).Secret; pw != "pw" {
		t.Fatalf("its password: %q", pw)
	}
}
