package storage

import (
	"path/filepath"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

// makeSpace registers a writable sync space and returns its ID.
func makeSpace(t *testing.T, s *Store) string {
	t.Helper()
	id := ID()
	if e := s.SetSyncSpaces([]syncapi.Space{{ID: id, Name: "space", Writable: true}}); e != nil {
		t.Fatal(e)
	}
	return id
}

// Records left in a workspace of the retired snapshot sync come back to this device's own hosts;
// its keys and bookkeeping go. Spaces of Sync API v1 are left alone.
func TestRetireSnapshotSyncKeepsTheUsersRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	space := makeSpace(t, s)
	old := ID()
	undoSyncSent(t, s)
	for _, q := range []string{
		"DELETE FROM goose_db_version WHERE version_id=5",
		"CREATE TABLE sync_state(workspace TEXT PRIMARY KEY,head TEXT NOT NULL,baseline INTEGER NOT NULL)",
		"CREATE TABLE sync_recovery(id TEXT PRIMARY KEY,workspace TEXT NOT NULL,envelope BLOB NOT NULL)",
	} {
		if _, e := s.db.Exec(q); e != nil {
			t.Fatal(q, e)
		}
	}
	s.db.Exec("INSERT INTO workspaces(id,name) VALUES(?,?)", old, "old")
	s.db.Exec("INSERT INTO secrets(id,envelope) VALUES(?,x'00')", "workspace:"+old)
	s.db.Exec("INSERT INTO sync_state VALUES(?,'h',0)", old)
	f := model.Folder{ID: ID(), Name: "kept", Meta: model.Meta{Scope: old}}
	if e := s.SaveFolder(f); e != nil {
		t.Fatal(e)
	}
	c := conn(ID())
	c.Scope, c.FolderID = old, f.ID
	pw := "pw"
	if e := s.SaveConnection(c, &pw); e != nil {
		t.Fatal(e)
	}
	inSpace := conn(ID())
	inSpace.Scope = space
	if e := s.SaveConnection(inSpace, nil); e != nil {
		t.Fatal(e)
	}
	s.Close()

	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	got, e := s.Connection(c.ID)
	if e != nil || got.ScopeID() != model.LocalScope || got.Secret != pw || got.FolderID != f.ID {
		t.Fatalf("the old workspace's host: %+v %v", got, e)
	}
	if fs, _ := s.Folders(); len(fs) != 1 || fs[0].ScopeID() != model.LocalScope {
		t.Fatal("folder", fs)
	}
	if kept, _ := s.Connection(inSpace.ID); kept.ScopeID() != space {
		t.Fatal("a Sync API space was touched")
	}
	got.Name = "editable"
	if e := s.SaveConnection(got, nil); e != nil {
		t.Fatal("the returned host cannot be edited", e)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM secrets WHERE id LIKE 'workspace:%'").Scan(&n)
	if n != 0 {
		t.Fatal("workspace keys kept")
	}
	s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name IN ('sync_state','sync_recovery')").Scan(&n)
	if n != 0 {
		t.Fatal("retired tables kept")
	}
	if ss, _ := s.SyncSpaces(); len(ss) != 1 || ss[0].ID != space {
		t.Fatal("spaces", ss)
	}
}
