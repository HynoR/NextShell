package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

// rows dumps what the statements return, a line each. Times differ between two runs of the same thing: they
// become whether there is one.
func rows(t *testing.T, s *Store, queries ...string) (out []string) {
	t.Helper()
	for _, q := range queries {
		got, e := queryAll(s.db, func(r *sql.Rows) (string, error) {
			cols, e := r.Columns()
			if e != nil {
				return "", e
			}
			v := make([]any, len(cols))
			p := make([]any, len(cols))
			for i := range v {
				p[i] = &v[i]
			}
			e = r.Scan(p...)
			return fmt.Sprintf("%s", v), e
		}, q)
		must(t, e)
		out = append(out, q)
		out = append(out, got...)
	}
	return out
}

// everything is all the records, tombstones, secrets and generations there are, times included.
func everything(t *testing.T, s *Store) []string {
	return rows(t, s, "SELECT * FROM resources ORDER BY kind,id", "SELECT * FROM deletions ORDER BY kind,id",
		"SELECT * FROM secrets ORDER BY id", "SELECT * FROM profile_state", "SELECT * FROM scope_state ORDER BY scope")
}

// timeless is everything without the times.
func timeless(t *testing.T, s *Store) []string {
	const strip = "json_remove(%s,'$.createdAt','$.updatedAt','$.deletedAt')"
	data := fmt.Sprintf(strip, "CAST(data AS TEXT)")
	return rows(t, s,
		"SELECT kind,id,"+data+",scope,deleted_at='',revision,sync_rev,sync_dirty,sync_base,sync_base_secret,sync_sent,sync_sent_secret,sync_sent_rev FROM resources ORDER BY kind,id",
		"SELECT kind,id,"+data+",scope,sync_rev,sync_dirty,sync_sent,sync_sent_secret,sync_sent_rev FROM deletions ORDER BY kind,id",
		"SELECT id FROM secrets ORDER BY id", "SELECT * FROM profile_state", "SELECT * FROM scope_state ORDER BY scope")
}

// twins opens a profile with hosts here and in a space, in the bin and out of it, synced and not, and a copy
// of it, and returns the hosts of the bin and the space.
func twins(t *testing.T) (a, b *Store, trashed []model.Connection, space string) {
	t.Helper()
	dir := t.TempDir()
	a, e := Open(filepath.Join(dir, "a.db"))
	must(t, e)
	space = makeSpace(t, a)
	for i := range 12 {
		c := model.Connection{Name: fmt.Sprintf("h%02d", i), Deleted: i%4 != 0}
		if i%2 == 1 {
			c.Scope = space
		}
		c = saveHostIn(t, a, c, "pw"+c.Name)
		if i%3 == 0 && c.Scope == space { // the server has it, and an edit of it was on its way
			_, e = a.db.Exec("UPDATE resources SET sync_rev=4,sync_dirty=0,sync_sent='{}',sync_sent_secret='-',sync_sent_rev=3 WHERE id=?", c.ID)
			must(t, e)
		}
	}
	must(t, a.Close())
	raw, e := os.ReadFile(filepath.Join(dir, "a.db"))
	must(t, e, os.WriteFile(filepath.Join(dir, "b.db"), raw, 0o600))
	a, e = Open(filepath.Join(dir, "a.db"))
	must(t, e)
	b, e = Open(filepath.Join(dir, "b.db"))
	must(t, e)
	t.Cleanup(func() { a.Close(); b.Close() })
	cs, e := a.Connections()
	must(t, e)
	for _, c := range cs {
		if c.Deleted {
			trashed = append(trashed, c)
		}
	}
	// By name, as the store lists by ID, which is random: what a test takes first has to hold synced hosts.
	slices.SortFunc(trashed, func(a, b model.Connection) int { return strings.Compare(a.Name, b.Name) })
	if len(trashed) != 9 || !slices.Equal(everything(t, a), everything(t, b)) {
		t.Fatal("the copies differ", len(trashed))
	}
	return a, b, trashed, space
}

func sameStores(t *testing.T, single, batch *Store) {
	t.Helper()
	one, all := timeless(t, single), timeless(t, batch)
	for i := range min(len(one), len(all)) {
		if one[i] != all[i] {
			t.Fatalf("single: %s\nbatch:  %s", one[i], all[i])
		}
	}
	if len(one) != len(all) {
		t.Fatal(len(one), len(all))
	}
}

func TestDeleteConnectionsIsDeleteOfEach(t *testing.T) {
	single, batch, trashed, space := twins(t)
	var ids []string
	for _, c := range trashed[:7] {
		ids = append(ids, c.ID)
		must(t, single.Delete("connection", c.ID))
	}
	before, e := batch.Connections()
	must(t, e, batch.DeleteConnections(ids))
	sameStores(t, single, batch)
	one, e := single.SyncPendingChanges(space)
	must(t, e)
	all, e := batch.SyncPendingChanges(space)
	must(t, e)
	if len(one) == 0 || fmt.Sprint(pushes(one)) != fmt.Sprint(pushes(all)) {
		t.Fatal("pushes differ", pushes(one), pushes(all))
	}
	// The others are as they were, to the byte, their passwords included.
	after, e := batch.Connections()
	must(t, e)
	kept := slices.DeleteFunc(before, func(c model.Connection) bool { return slices.Contains(ids, c.ID) })
	if fmt.Sprint(kept) != fmt.Sprint(after) {
		t.Fatal("a host outside the selection changed")
	}
	for _, c := range kept {
		if got, e := batch.Connection(c.ID); e != nil || got.Secret != "pw"+c.Name {
			t.Fatal(got.Secret, e)
		}
	}
}

func pushes(ps []SyncPending) (out []string) {
	for _, p := range ps {
		out = append(out, fmt.Sprint(p.Kind, p.ID, p.Deleted, p.BaseRevision, p.Revision))
	}
	slices.Sort(out)
	return out
}

func TestSaveConnectionsIsSaveOfEach(t *testing.T) {
	single, batch, cs, _ := twins(t)
	for _, deleted := range []bool{false, true} { // out of the bin, and back into it
		for i := range cs {
			cs[i].Deleted = deleted
			must(t, single.SaveConnection(cs[i], nil))
		}
		must(t, batch.SaveConnections(cs, nil))
		sameStores(t, single, batch)
	}
	for _, c := range cs {
		if got, e := batch.Connection(c.ID); e != nil || got.Secret != "pw"+c.Name {
			t.Fatal(got.Secret, e)
		}
	}
}

// Whatever stops a batch in its middle, the profile is as it was.
func TestConnectionBatchesAreAllOrNothing(t *testing.T) {
	s, _, cs, space := twins(t)
	restored := slices.Clone(cs)
	var ids []string
	for i := range restored {
		restored[i].Deleted = false
		ids = append(ids, restored[i].ID)
	}
	unchanged := func(why string, do func() error) error {
		t.Helper()
		before := everything(t, s)
		e := do()
		if e == nil {
			t.Fatal(why, "was no failure")
		}
		if !slices.Equal(before, everything(t, s)) {
			t.Fatal(why, "left a part done")
		}
		return e
	}

	// The disk: the fifth of them cannot be written.
	for _, on := range []string{"UPDATE", "DELETE"} {
		_, e := s.db.Exec("CREATE TRIGGER stop BEFORE " + on + " ON resources WHEN old.id='" + ids[4] + "' BEGIN SELECT RAISE(ABORT,'disk full'); END")
		must(t, e)
		e = unchanged(on, func() error {
			if on == "DELETE" {
				return s.DeleteConnections(ids)
			}
			return s.SaveConnections(restored, nil)
		})
		if !strings.Contains(e.Error(), "disk full") {
			t.Fatal(e)
		}
		_, e = s.db.Exec("DROP TRIGGER stop")
		must(t, e)
	}

	// One that is not valid, or refers to nothing.
	bad := slices.Clone(restored)
	bad[4].KeyID = "gone"
	if e := unchanged("a missing key", func() error { return s.SaveConnections(bad, nil) }); !strings.HasPrefix(e.Error(), bad[4].Name) {
		t.Fatal("does not name the host", e)
	}

	// A new password goes to all of them or to none.
	pw := "new"
	unchanged("a missing key, with a password", func() error { return s.SaveConnections(bad, &pw) })
	must(t, s.SaveConnections(cs, &pw))
	for _, id := range ids {
		if got, e := s.Connection(id); e != nil || got.Secret != pw {
			t.Fatal(got.Secret, e)
		}
	}

	// A space that has become read-only refuses, in the words of a single save.
	_, e := s.db.Exec("UPDATE sync_spaces SET writable=0 WHERE id=?", space)
	must(t, e)
	var refused refusal
	if e := unchanged("a read-only space, saving", func() error { return s.SaveConnections(restored, nil) }); !errors.As(e, &refused) {
		t.Fatal(e)
	}
	if e := unchanged("a read-only space, deleting", func() error { return s.DeleteConnections(ids) }); !errors.As(e, &refused) {
		t.Fatal(e)
	}
}

// Hosts in a shared space's bin reach the members who may only read it, as the app's bin expects.
func TestASpacesBinIsSynced(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	c := saveHostIn(t, s, model.Connection{Name: "h", Deleted: true, Meta: model.Meta{Scope: space}}, "pw")
	ps, e := s.SyncPendingChanges(space)
	must(t, e)
	if len(ps) != 1 || ps[0].Deleted || !strings.Contains(string(ps[0].Data), `"deleted":true`) {
		t.Fatal(ps)
	}
	_, e = s.db.Exec("UPDATE resources SET sync_dirty=0,sync_rev=1 WHERE id=?", c.ID)
	must(t, e, s.SetSyncSpaces([]syncapi.Space{{ID: space, Name: "space"}}))
	hosts, _ := inScope(t, s, space)
	if !maps.EqualFunc(hosts, map[string]bool{"h": true}, func(c model.Connection, d bool) bool { return c.Deleted == d }) {
		t.Fatal(hosts)
	}
}

// TestEmptyBinTiming compares emptying a bin of 1000 hosts one by one and at once: NEXTSHELL_TIMING=1.
func TestEmptyBinTiming(t *testing.T) {
	if os.Getenv("NEXTSHELL_TIMING") == "" {
		t.Skip("set NEXTSHELL_TIMING=1")
	}
	for _, batch := range []bool{false, true} {
		s := fileStore(t)
		var cs []model.Connection
		var ids []string
		for i := range 1000 {
			c := conn(ID())
			c.Name, c.Deleted = fmt.Sprintf("h%04d", i), true
			cs, ids = append(cs, c), append(ids, c.ID)
		}
		at := time.Now()
		must(t, s.SaveConnections(cs, nil))
		saved := time.Since(at)
		at = time.Now()
		if batch {
			must(t, s.DeleteConnections(ids))
		} else {
			for _, id := range ids {
				must(t, s.Delete("connection", id))
			}
		}
		t.Logf("batch=%v: deleted in %v (saved at once in %v)", batch, time.Since(at), saved)
	}
}
