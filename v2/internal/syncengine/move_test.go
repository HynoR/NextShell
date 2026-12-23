package syncengine_test

// Moves between this device's own list and a space, through real sync passes: what leaves a space goes
// from the server and the other devices, what enters one arrives whole, and nothing is lost or comes back.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncengine"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// tree is all that scope holds on d, hosts by their folder path with their secrets and key, folders by
// their path: the same for two devices in step, whatever the IDs.
func (d *device) tree(scope string) []string {
	d.t.Helper()
	fs, e := d.st.Folders()
	if e != nil {
		d.t.Fatal(e)
	}
	byID := map[string]model.Folder{}
	for _, f := range fs {
		byID[f.ID] = f
	}
	path := func(id string) string {
		p := ""
		for n := 0; id != "" && n < 40; n++ {
			f, ok := byID[id]
			if !ok || f.ScopeID() != scope {
				d.t.Fatalf("a folder of %s is not there: %s", scope, id)
			}
			p, id = f.Name+"/"+p, f.ParentID
		}
		return p
	}
	var out []string
	for _, f := range fs {
		if f.ScopeID() == scope {
			out = append(out, fmt.Sprint("folder ", path(f.ID), " ", f.SortIndex))
		}
	}
	cs, _ := d.st.Connections()
	for _, c := range cs {
		if c.ScopeID() != scope {
			continue
		}
		key := ""
		if c.KeyID != "" {
			k, e := d.st.Key(c.KeyID)
			if e != nil || k.ScopeID() != scope {
				d.t.Fatalf("host %s: key %v in %s", c.Name, e, k.ScopeID())
			}
			key = k.Private
		}
		out = append(out, fmt.Sprintf("host %s%s %s fav=%v pin=%s pw=%s key=%s", path(c.FolderID), c.Name, c.Host, c.Favorite, c.Fingerprint, d.conn(c.ID).Secret, key))
	}
	slices.Sort(out)
	return out
}

func (d *device) move(to, into string, hosts, folders []string) storage.Moved {
	d.t.Helper()
	m, e := d.st.MoveToScope(to, into, hosts, folders)
	if e != nil {
		d.t.Fatal(e)
	}
	return m
}

// all are the folders and hosts at the top of scope.
func (d *device) all(scope string) (hosts, folders []string) {
	cs, _ := d.st.Connections()
	for _, c := range cs {
		if c.ScopeID() == scope && c.FolderID == "" {
			hosts = append(hosts, c.ID)
		}
	}
	fs, _ := d.st.Folders()
	for _, f := range fs {
		if f.ScopeID() == scope && f.ParentID == "" {
			folders = append(folders, f.ID)
		}
	}
	return hosts, folders
}

func sameTree(t *testing.T, what string, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("%s: %d records, want %d; from %d on:\n%v\n%v", what, len(got), len(want), i, got[min(i, len(got)):min(i+3, len(got))], want[min(i, len(want)):min(i+3, len(want))])
		}
	}
}

// fillLocal gives d hosts hosts in folders folders, one key for some of them.
func (d *device) fillLocal(hosts, folders int) {
	d.t.Helper()
	b := storage.Bundle{Keys: []model.Key{{ID: storage.ID(), Name: "k", Private: "PRIVATE"}}}
	for i := range folders {
		f := model.Folder{ID: storage.ID(), Name: fmt.Sprintf("f%03d", i), SortIndex: folders - i}
		if i%4 == 3 {
			f.ParentID = b.Folders[i-1].ID
		}
		b.Folders = append(b.Folders, f)
	}
	for i := range hosts {
		c := newConn("", fmt.Sprintf("h%04d", i))
		c.Secret, c.Favorite, c.Fingerprint = fmt.Sprintf("pw%d", i), i%9 == 0, fmt.Sprint("SHA256:", i)
		if i%10 > 0 && folders > 1 { // the last folder stays empty
			c.FolderID = b.Folders[i%(folders-1)].ID
		}
		if i%5 == 0 {
			c.Auth, c.KeyID = "key", b.Keys[0].ID
		}
		b.Connections = append(b.Connections, c)
	}
	if e := d.st.ApplyBundle(b); e != nil {
		d.t.Fatal(e)
	}
}

func TestMoveOfAWholeProfileSyncsBothWays(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	a.fillLocal(1097, 379)
	want := a.tree(model.LocalScope)

	in := func() {
		t.Helper()
		hosts, folders := a.all(model.LocalScope)
		if m := a.move(p, "", hosts, folders); m.Hosts != 1097 || m.Folders != 379 {
			t.Fatalf("%d hosts, %d folders", m.Hosts, m.Folders)
		}
		a.sync()
		sameTree(t, "the space on this device", a.tree(p), want)
		b.sync()
		sameTree(t, "the space on the other device", b.tree(p), want)
		if r := a.sync(); r.Pushed+r.Pulled+len(r.Skipped) != 0 {
			t.Fatalf("not settled: %+v", r)
		}
	}
	in()
	hosts, folders := a.all(p)
	a.move(model.LocalScope, "", hosts, folders)
	a.sync()
	b.sync()
	sameTree(t, "back here", a.tree(model.LocalScope), want)
	sameTree(t, "left in the space", append(a.tree(p), b.tree(p)...), nil)
	if n := b.st.SecretCount(); n != 0 {
		t.Fatalf("%d passwords stayed on the other device", n)
	}
	in() // and once more: the server has tombstones of the first time
}

// A pass meets a move at every request it makes: before the server sees it, and after it answered but
// before this device read the answer. Whatever the order, each host is in one place in the end.
func TestMoveDuringASyncPassLosesNothing(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		for at := range 7 { // the request the move meets, in the first pass (it makes three) or a later one
			t.Run(fmt.Sprint(after, at), func(t *testing.T) {
				ref := syncref.New()
				ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
				var meet func()
				n := 0
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hit := meet != nil && n == at
					if meet != nil {
						n++
					}
					if hit && !after {
						meet()
					}
					rec := httptest.NewRecorder()
					ref.ServeHTTP(rec, r)
					if hit && after {
						meet()
					}
					for k, v := range rec.Header() {
						w.Header()[k] = v
					}
					w.WriteHeader(rec.Code)
					w.Write(rec.Body.Bytes())
				}))
				defer ts.Close()
				a, b := newDevice(t, ts.URL, "alice"), newDevice(t, ts.URL, "alice")
				a.sync()
				b.sync()
				p := a.space(true).ID
				a.fillLocal(40, 8)
				local := a.tree(model.LocalScope)
				hosts, folders := a.all(model.LocalScope)
				a.move(p, "", hosts, folders) // none of it pushed yet when the pass begins
				meet = func() {
					meet = nil
					hosts, folders := a.all(p)
					a.move(model.LocalScope, "", hosts, folders)
				}
				for range 3 {
					a.sync()
				}
				if meet != nil {
					t.Fatal("the move met no request")
				}
				a.sync()
				b.sync()
				sameTree(t, "moved out", a.tree(model.LocalScope), local)
				sameTree(t, "left in the space", append(a.tree(p), b.tree(p)...), nil)

				// Out and synced; back in during a pass that has an edit to push.
				n = 0
				cmd := model.Command{ID: storage.ID(), Name: "ls", Text: "ls", Meta: model.Meta{Scope: p}}
				if e := a.st.SaveCommand(cmd); e != nil {
					t.Fatal(e)
				}
				meet = func() {
					meet = nil
					hosts, folders := a.all(model.LocalScope)
					a.move(p, "", hosts, folders)
				}
				for range 3 {
					a.sync()
				}
				if meet != nil {
					t.Fatal("the move met no request")
				}
				a.sync()
				b.sync()
				sameTree(t, "moved in", a.tree(p), local)
				sameTree(t, "on the other device", b.tree(p), local)
				sameTree(t, "left here", a.tree(model.LocalScope), nil)
			})
		}
	}
}

// Another device edits a host while it is moved out here: its edit brings the host back to the space, as
// an edit does against any deletion, and the copy that moved stays too. Nothing is lost.
func TestMoveOutAgainstAnEditElsewhere(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	c := newConn(p, "h")
	a.save(c)
	a.sync()
	b.sync()
	edit := b.conn(c.ID)
	edit.Notes = "edited"
	b.save(edit)
	b.sync()
	m := a.move(model.LocalScope, "", []string{c.ID}, nil)
	a.sync()
	a.sync()
	if got := a.conn(c.ID); got.ScopeID() != p || got.Notes != "edited" {
		t.Fatalf("the edit: %+v", got)
	}
	if got := a.conn(m.IDs[c.ID]); got.ScopeID() != model.LocalScope {
		t.Fatalf("the one moved: %+v", got)
	}
}

// The profile put back from before a move meets a server that has the moved hosts: both stay, the sync
// works, and moving them again does not double them.
func TestRestoredBackupAfterAMoveIn(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	dir := t.TempDir()
	st, e := storage.Open(filepath.Join(dir, "p.db"))
	if e != nil {
		t.Fatal(e)
	}
	d := &device{t: t, st: st, g: &syncengine.Engine{Store: st, Client: a.g.Client}}
	d.sync()
	p := d.space(true).ID
	d.fillLocal(30, 6)
	want := d.tree(model.LocalScope)
	hosts, folders := d.all(model.LocalScope)
	d.move(p, "", hosts, folders)
	d.sync()
	st.Close()

	files, _ := filepath.Glob(filepath.Join(dir, "p.db.before-move-*.bak"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	if e = os.Rename(files[0], filepath.Join(dir, "p.db")); e != nil {
		t.Fatal(e)
	}
	if st, e = storage.Open(filepath.Join(dir, "p.db")); e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	d.st, d.g.Store = st, st
	if r := d.sync(); len(r.Skipped)+len(r.ConflictCopies) != 0 {
		t.Fatalf("%+v", r)
	}
	sameTree(t, "restored here", d.tree(model.LocalScope), want)
	sameTree(t, "in the space", d.tree(p), want)
	hosts, folders = d.all(model.LocalScope)
	if m := d.move(p, "", hosts, folders); m.Merged != 30 {
		t.Fatalf("%d merged", m.Merged)
	}
	d.sync()
	b.sync()
	sameTree(t, "moved again", d.tree(p), want)
	sameTree(t, "on the other device", b.tree(p), want)
}

// Signed out with a copy kept, in again, out again: the copies and the space never share an ID, and the
// copies do not pile up.
func TestSignOutKeepingACopyAndBackIn(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a := newDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	a.fillLocal(30, 6)
	want := a.tree(model.LocalScope)
	hosts, folders := a.all(model.LocalScope)
	a.move(p, "", hosts, folders)
	a.sync()
	for range 2 {
		if m, e := a.st.SignOutSync(true); e != nil || m.Hosts != 30 {
			t.Fatal(m.Hosts, e)
		}
		sameTree(t, "kept", a.tree(model.LocalScope), want)
		if ss, _ := a.st.SyncSpaces(); len(ss) != 0 {
			t.Fatal("spaces left", ss)
		}
		if r := a.sync(); len(r.Skipped)+len(r.ConflictCopies)+r.Pushed != 0 {
			t.Fatalf("back in: %+v", r)
		}
		sameTree(t, "kept, signed in again", a.tree(model.LocalScope), want)
		sameTree(t, "the space again", a.tree(p), want)
	}
	// Left in both places, they become one again by a move.
	hosts, folders = a.all(model.LocalScope)
	a.move(p, "", hosts, folders)
	if r := a.sync(); r.Pushed != 0 {
		t.Fatalf("%+v", r)
	}
	sameTree(t, "one again", a.tree(p), want)
}

// A folder of the name is already on the server from another device, unseen here: the push mends it.
func TestMoveInMeetsTheSameFolderElsewhere(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	if e := b.st.SaveFolder(model.Folder{ID: storage.ID(), Name: "f000", Meta: model.Meta{Scope: p}}); e != nil {
		t.Fatal(e)
	}
	b.sync()
	a.fillLocal(20, 3)
	hosts, folders := a.all(model.LocalScope)
	a.move(p, "", hosts, folders)
	for range 2 {
		a.sync()
		b.sync()
	}
	sameTree(t, "both devices", a.tree(p), b.tree(p))
	if n := strings.Count(strings.Join(a.tree(p), "\n"), "host "); n != 20 {
		t.Fatalf("%d hosts", n)
	}
}

// A snippet moved into the space arrives on the other device, one moved out goes from it, and one moved in
// again does not meet its own tombstone.
func TestMoveCommandSyncs(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a, b := newDevice(t, url, "alice"), newDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	c := model.Command{ID: storage.ID(), Name: "ls", Group: "g", Text: "ls -la"}
	if e := a.st.SaveCommand(c); e != nil {
		t.Fatal(e)
	}
	in := func(d *device, scope string) (n int) {
		t.Helper()
		cs, e := d.st.Commands()
		if e != nil {
			t.Fatal(e)
		}
		for _, v := range cs {
			if v.Name != c.Name || v.Text != c.Text || v.Group != c.Group {
				t.Fatalf("%+v", v)
			}
			if v.ScopeID() == scope {
				n++
			}
		}
		return n
	}
	id := c.ID
	for _, to := range []string{p, model.LocalScope, p} {
		var e error
		if id, e = a.st.MoveCommand(to, id); e != nil {
			t.Fatal(e)
		}
		a.sync()
		b.sync()
		there, here := 0, 1
		if to == p {
			there, here = 1, 0
		}
		if in(a, p) != there || in(b, p) != there || in(a, model.LocalScope) != here || in(b, model.LocalScope) != 0 {
			t.Fatalf("moved to %s: %d %d in the space, %d %d outside", to, in(a, p), in(b, p), in(a, model.LocalScope), in(b, model.LocalScope))
		}
	}
	if r := a.sync(); r.Pushed+r.Pulled+len(r.Skipped)+len(r.ConflictCopies) != 0 {
		t.Fatalf("not settled: %+v", r)
	}
}
