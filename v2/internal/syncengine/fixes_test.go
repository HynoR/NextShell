package syncengine_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/syncapi"
)

// These run against the reference server, or against a panel when NEXTSHELL_E2E_FIX_PANEL names one
// (with NEXTSHELL_E2E_PIN for a self-signed certificate) whose accounts alice and bob (admins) have
// the password "<name>-password".

func fixServer(t *testing.T) string {
	if u := os.Getenv("NEXTSHELL_E2E_FIX_PANEL"); u != "" {
		return u
	}
	_, url := setup(t)
	return url
}

func fixDevice(t *testing.T, url, user string) *device {
	if os.Getenv("NEXTSHELL_E2E_FIX_PANEL") != "" {
		return deviceAs(t, url, user, user+"-password")
	}
	return newDevice(t, url, user)
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func folderMap(d *device, scope string) map[string]model.Folder {
	fs, _ := d.st.Folders()
	out := map[string]model.Folder{}
	for _, f := range fs {
		if f.ScopeID() == scope {
			out[f.ID] = f
		}
	}
	return out
}

// acyclic fails if any of ids sits in a folder cycle. (A panel reused for testing may hold cycles an
// older server let in; only the test's own folders are checked.)
func acyclic(t *testing.T, fs map[string]model.Folder, ids ...string) {
	t.Helper()
	for _, id := range ids {
		seen := map[string]bool{}
		for p := id; p != ""; p = fs[p].ParentID {
			if seen[p] {
				t.Fatalf("folder %s is in a cycle", fs[id].Name)
			}
			seen[p] = true
		}
	}
}

func hostsIn(d *device, scope string) map[string]model.Connection {
	cs, _ := d.st.Connections()
	out := map[string]model.Connection{}
	for _, c := range cs {
		if c.ScopeID() == scope {
			out[c.ID] = c
		}
	}
	return out
}

// Two devices move two folders under each other at once. The second move is refused as a cycle and
// put back where the server has the folder; both devices end with the same tree, without a cycle,
// and the folder stays editable.
func TestConcurrentFolderMovesMakeNoCycle(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	f1 := model.Folder{ID: storage.ID(), Name: fmt.Sprintf("F1-%s", storage.ID()[:6]), Meta: model.Meta{Scope: p}}
	f2 := model.Folder{ID: storage.ID(), Name: fmt.Sprintf("F2-%s", storage.ID()[:6]), Meta: model.Meta{Scope: p}}
	must(t, a.st.SaveFolder(f1))
	must(t, a.st.SaveFolder(f2))
	a.sync()
	b.sync()
	x := folderMap(a, p)[f1.ID]
	x.ParentID = f2.ID
	must(t, a.st.SaveFolder(x))
	y := folderMap(b, p)[f2.ID]
	y.ParentID = f1.ID
	must(t, b.st.SaveFolder(y))
	a.sync()
	b.sync() // refused, mended, sent again
	a.sync()
	fa, fb := folderMap(a, p), folderMap(b, p)
	acyclic(t, fa, f1.ID, f2.ID)
	acyclic(t, fb, f1.ID, f2.ID)
	for _, id := range []string{f1.ID, f2.ID} {
		if fa[id].ParentID != fb[id].ParentID {
			t.Fatalf("devices disagree on %s: %q vs %q", fa[id].Name, fa[id].ParentID, fb[id].ParentID)
		}
	}
	if fa[f1.ID].ParentID != f2.ID || fa[f2.ID].ParentID != "" {
		t.Fatalf("the first move should stand: F1 under %q, F2 under %q", fa[f1.ID].ParentID, fa[f2.ID].ParentID)
	}
	z := fb[f2.ID]
	z.Name += "-renamed"
	must(t, b.st.SaveFolder(z))
}

// Two devices create a folder of the same name in one parent at once: the second is renamed
// "name (2)" and both devices agree; each folder can still be saved.
func TestConcurrentFolderCreatesGetDistinctNames(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	name := "prod-" + storage.ID()[:6]
	must(t, a.st.SaveFolder(model.Folder{ID: storage.ID(), Name: name, Meta: model.Meta{Scope: p}}))
	must(t, b.st.SaveFolder(model.Folder{ID: storage.ID(), Name: name, Meta: model.Meta{Scope: p}}))
	a.sync()
	b.sync()
	a.sync()
	names := func(d *device) []string {
		var out []string
		for _, f := range folderMap(d, p) {
			if strings.HasPrefix(f.Name, name) {
				out = append(out, f.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	want := []string{name, name + " (2)"}
	if !slices.Equal(names(a), want) || !slices.Equal(names(b), want) {
		t.Fatalf("a %v, b %v, want %v", names(a), names(b), want)
	}
	for _, f := range folderMap(a, p) {
		must(t, a.st.SaveFolder(f))
	}
}

// One record over the size limit is reported and held back on its own; everything else in the space,
// many megabytes of it, still goes out in several pushes.
func TestLargeRecordsDoNotHoldBackTheSpace(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	tag := storage.ID()[:6] // a panel reused for testing keeps earlier runs' hosts
	huge := strings.Repeat("x", 2<<20)
	big := strings.Repeat("y", 600<<10)
	var tooBig string
	for i := range 2 {
		c := model.Connection{ID: storage.ID(), Name: fmt.Sprintf("huge-%d", i), Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Notes: huge, Meta: model.Meta{Scope: p}}
		must(t, a.st.SaveConnection(c, str("pw")))
		tooBig = c.ID
	}
	for i := range 20 {
		c := model.Connection{ID: storage.ID(), Name: fmt.Sprintf("big-%s-%d", tag, i), Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Notes: big, Meta: model.Meta{Scope: p}}
		must(t, a.st.SaveConnection(c, str("pw")))
	}
	small := model.Connection{ID: storage.ID(), Name: "small", Host: "10.0.0.2", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: p}}
	must(t, a.st.SaveConnection(small, str("pw")))
	r, e := a.g.Sync(context.Background())
	must(t, e)
	if r.Pushed < 21 || len(r.Rejected) != 2 || r.Rejected[0].Error != syncapi.ErrTooLarge {
		t.Fatalf("pushed %d, rejected %+v", r.Pushed, r.Rejected)
	}
	b.sync() // 12 MiB of hosts: more than one page, each under the clients' limit
	hb := hostsIn(b, p)
	if _, ok := hb[small.ID]; !ok {
		t.Fatal("the small host did not arrive")
	}
	if _, ok := hb[tooBig]; ok {
		t.Fatal("an oversize host arrived")
	}
	n := 0
	for _, c := range hb {
		if strings.HasPrefix(c.Name, "big-"+tag) {
			n++
		}
	}
	if n != 20 {
		t.Fatalf("%d of 20 large hosts arrived", n)
	}
	// Trimmed below the limit, a held-back host goes out with the next sync.
	c := a.conn(tooBig)
	c.Notes = "trimmed"
	must(t, a.st.SaveConnection(c, nil))
	if r, e := a.g.Sync(context.Background()); e != nil || len(r.Rejected) != 1 || r.Pushed != 1 {
		t.Fatalf("after trimming: pushed %d rejected %+v err %v", r.Pushed, r.Rejected, e)
	}
}

// Tags added on two devices at once are merged, not turned into a conflict copy.
func TestConcurrentTagsMerge(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	h := model.Connection{ID: storage.ID(), Name: "tagged", Host: "10.0.0.3", Port: 22, User: "root", Auth: "password", Tags: []string{"prod", "old"}, Meta: model.Meta{Scope: p}}
	must(t, a.st.SaveConnection(h, str("pw")))
	a.sync()
	b.sync()
	x := a.conn(h.ID)
	x.Tags = []string{"prod", "old", "db"}
	must(t, a.st.SaveConnection(x, nil))
	y := b.conn(h.ID)
	y.Tags = []string{"prod", "web"} // adds web, removes old
	must(t, b.st.SaveConnection(y, nil))
	a.sync()
	r := b.sync()
	a.sync()
	if len(r.ConflictCopies) != 0 {
		t.Fatalf("conflict copies: %v", r.ConflictCopies)
	}
	want := []string{"prod", "db", "web"}
	for _, d := range []*device{a, b} {
		got := slices.Clone(d.conn(h.ID).Tags)
		if !slices.Equal(got, want) {
			t.Fatalf("tags %v, want %v", got, want)
		}
	}
}

// The same host edited on two devices again and again leaves one copy per conflict, each with a name
// of its own and a single conflict mark.
func TestRepeatedConflictCopiesHaveDistinctNames(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	h := model.Connection{ID: storage.ID(), Name: "web-" + storage.ID()[:6], Host: "10.0.0.4", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: p}}
	must(t, a.st.SaveConnection(h, str("pw")))
	a.sync()
	b.sync()
	for i := range 3 {
		x := a.conn(h.ID)
		x.Host = fmt.Sprintf("10.1.0.%d", i)
		must(t, a.st.SaveConnection(x, nil))
		y := b.conn(h.ID)
		y.Host = fmt.Sprintf("10.2.0.%d", i)
		must(t, b.st.SaveConnection(y, nil))
		a.sync()
		b.sync()
		a.sync()
	}
	seen := map[string]bool{}
	for _, c := range hostsIn(a, p) {
		if !strings.HasPrefix(c.Name, h.Name+"（冲突副本 ") {
			continue
		}
		if strings.Count(c.Name, "冲突副本") != 1 || seen[c.Name] {
			t.Fatalf("copy name %q", c.Name)
		}
		seen[c.Name] = true
	}
	if len(seen) != 3 {
		t.Fatalf("%d copies, want 3: %v", len(seen), seen)
	}
}

// A name this device itself gave up since the last Sync is free: a folder deleted and created again
// keeps its name, and two folders can swap theirs.
func TestFolderNamesGivenUpInTheSamePush(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	tag := storage.ID()[:6]
	mk := func(name string) model.Folder {
		f := model.Folder{ID: storage.ID(), Name: name + tag, Meta: model.Meta{Scope: p}}
		must(t, a.st.SaveFolder(f))
		return f
	}
	old, x, y := mk("prod"), mk("x"), mk("y")
	a.sync()
	must(t, a.st.Delete("folder", old.ID))
	again := mk("prod")
	rename := func(id, name string) {
		f := folderMap(a, p)[id]
		f.Name = name
		must(t, a.st.SaveFolder(f))
	}
	rename(x.ID, "tmp"+tag)
	rename(y.ID, x.Name)
	rename(x.ID, y.Name)
	a.sync()
	b.sync()
	for _, d := range []*device{a, b} {
		m := folderMap(d, p)
		if _, ok := m[old.ID]; ok || m[again.ID].Name != again.Name || m[x.ID].Name != y.Name || m[y.ID].Name != x.Name {
			t.Fatalf("folders: %+v", m)
		}
	}
}

// A host in a folder that is renamed on the way (its name was taken meanwhile) goes out with it, and
// the Sync does not report the host's first refusal; a change that stays refused is reported once.
func TestHostInMendedFolderIsNotReportedRejected(t *testing.T) {
	t.Parallel()
	url := fixServer(t)
	a, b := fixDevice(t, url, "alice"), fixDevice(t, url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	name := "prod-" + storage.ID()[:6]
	must(t, a.st.SaveFolder(model.Folder{ID: storage.ID(), Name: name, Meta: model.Meta{Scope: p}}))
	f := model.Folder{ID: storage.ID(), Name: name, Meta: model.Meta{Scope: p}}
	must(t, b.st.SaveFolder(f))
	h := model.Connection{ID: storage.ID(), Name: "in-" + name, Host: "10.0.0.5", Port: 22, User: "root", Auth: "password", FolderID: f.ID, Meta: model.Meta{Scope: p}}
	must(t, b.st.SaveConnection(h, str("pw")))
	huge := model.Connection{ID: storage.ID(), Name: "huge", Host: "10.0.0.6", Port: 22, User: "root", Auth: "password", Notes: strings.Repeat("x", syncapi.MaxRecord), Meta: model.Meta{Scope: p}}
	must(t, b.st.SaveConnection(huge, str("pw")))
	a.sync()
	r, e := b.g.Sync(context.Background())
	must(t, e)
	if len(r.Rejected) != 1 || r.Rejected[0].ID != huge.ID {
		t.Fatalf("rejected: %+v", r.Rejected)
	}
	a.sync()
	if got := a.conn(h.ID); got.FolderID != f.ID || folderMap(a, p)[f.ID].Name != name+" (2)" {
		t.Fatalf("host %+v, folder %+v", got, folderMap(a, p)[f.ID])
	}
}
