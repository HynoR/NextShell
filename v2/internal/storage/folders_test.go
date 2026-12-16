package storage

import (
	"testing"

	"nextshell.dev/v2/internal/model"
)

func folderFixture(t *testing.T) *Store {
	t.Helper()
	s := testStore(t)
	for _, f := range []model.Folder{{ID: "a", Name: "A"}, {ID: "b", Name: "B", ParentID: "a"}, {ID: "c", Name: "C", ParentID: "b"}, {ID: "d", Name: "B"}} {
		if e := s.SaveFolder(f); e != nil {
			t.Fatal(e)
		}
	}
	for id, in := range map[string]string{"h1": "a", "h2": "c", "h3": ""} {
		sec := "pw-" + id
		if e := s.SaveConnection(model.Connection{ID: id, Name: id, Host: "h", Port: 22, User: "u", Auth: "password", Encoding: "utf-8", FolderID: in}, &sec); e != nil {
			t.Fatal(e)
		}
	}
	return s
}

func folderOf(t *testing.T, s *Store, host string) model.Connection {
	t.Helper()
	c, e := s.Connection(host)
	if e != nil {
		t.Fatal(e)
	}
	return c
}

// All items move or none: a folder that cannot go leaves the host beside it where it was.
func TestMoveItemsIsAllOrNothing(t *testing.T) {
	s := folderFixture(t)
	for _, folders := range [][]string{{"d"}, {"a"}} { // a second B under A; A under itself
		if e := s.MoveItems([]string{"h3"}, folders, "a"); e == nil {
			t.Fatal("moved", folders)
		}
		if c := folderOf(t, s, "h3"); c.FolderID != "" {
			t.Fatal("the host moved alone", c.FolderID)
		}
	}
	if e := s.MoveItems([]string{"h1", "h3"}, []string{"c"}, "d"); e != nil {
		t.Fatal(e)
	}
	if c := folderOf(t, s, "h3"); c.FolderID != "d" || c.Secret != "pw-h3" {
		t.Fatal("moved to", c.FolderID, "or lost its password")
	}
	if f, _ := get[model.Folder](s, "folder", "c"); f.ParentID != "d" {
		t.Fatal(f)
	}
	if e := s.MoveItems([]string{"h1"}, []string{"c"}, ""); e != nil {
		t.Fatal(e)
	}
	if c := folderOf(t, s, "h1"); c.FolderID != "" {
		t.Fatal(c.FolderID)
	}
}

func TestDeleteFoldersTrashesTheirHosts(t *testing.T) {
	s := folderFixture(t)
	if e := s.DeleteFolders([]string{"a", "b"}); e != nil {
		t.Fatal(e)
	}
	fs, _ := s.Folders()
	if len(fs) != 1 || fs[0].ID != "d" {
		t.Fatal(fs)
	}
	for _, id := range []string{"h1", "h2"} {
		if c := folderOf(t, s, id); !c.Deleted || c.FolderID != "" || c.Secret != "pw-"+id {
			t.Fatal(c)
		}
	}
	if c := folderOf(t, s, "h3"); c.Deleted {
		t.Fatal("a host outside went too")
	}
	c := folderOf(t, s, "h2")
	c.Deleted = false
	if e := s.SaveConnection(c, nil); e != nil {
		t.Fatal("a host of a deleted folder cannot be restored", e)
	}
}

// Hosts in the recycle bin do not hold a folder that looks empty.
func TestDeleteFolderHoldingOnlyTrashedHosts(t *testing.T) {
	s := folderFixture(t)
	c := folderOf(t, s, "h2")
	if e := s.Delete("folder", "c"); e == nil {
		t.Fatal("deleted a folder in use")
	}
	c.Deleted = true
	if e := s.SaveConnection(c, nil); e != nil {
		t.Fatal(e)
	}
	if e := s.Delete("folder", "c"); e != nil {
		t.Fatal(e)
	}
	if c = folderOf(t, s, "h2"); c.FolderID != "" || !c.Deleted {
		t.Fatal(c)
	}
}

// Of two folders a sync put in each other, deleting one leaves the other, at the top, with its hosts.
func TestDeleteFolderInACycleKeepsTheOther(t *testing.T) {
	s := folderFixture(t)
	if e := s.put("folder", "a", model.Folder{ID: "a", Name: "A", ParentID: "b"}, nil); e != nil {
		t.Fatal(e)
	}
	if e := s.DeleteFolders([]string{"b"}); e != nil {
		t.Fatal(e)
	}
	if f, e := get[model.Folder](s, "folder", "a"); e != nil || f.ParentID != "" {
		t.Fatal(f, e)
	}
	if c := folderOf(t, s, "h1"); c.Deleted || c.FolderID != "a" {
		t.Fatal("the host of the folder around went too", c)
	}
	if c := folderOf(t, s, "h2"); !c.Deleted {
		t.Fatal("h2 stays in a folder deleted")
	}
}
