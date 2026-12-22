package syncengine_test

import (
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// A device signing in after something was deleted gets that deletion with its first pull, for a record
// it never had: nothing to remove, and no failure.
func TestFirstSyncAfterADeletion(t *testing.T) {
	t.Parallel()
	_, url := setup(t)
	a := newDevice(t, url, "alice")
	a.sync()
	p := a.space(true).ID
	c := model.Connection{ID: storage.ID(), Name: "gone", Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveConnection(c, str("pw")); e != nil {
		t.Fatal(e)
	}
	a.sync()
	if e := a.st.Delete("connection", c.ID); e != nil {
		t.Fatal(e)
	}
	a.sync()
	b := newDevice(t, url, "alice")
	b.sync()
	if _, e := b.st.Connection(c.ID); e == nil {
		t.Fatal("a deleted host came back")
	}
}
