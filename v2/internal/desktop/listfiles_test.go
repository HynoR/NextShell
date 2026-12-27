package desktop

import (
	"testing"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/testutil"
)

func TestListFilesReusesItsSFTPChannel(t *testing.T) {
	p := desktopFixture(t)
	server, e := testutil.New(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	p.Connect(server.Options().Connection)
	id := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session.ID
	t.Cleanup(func() { p.CloseSession(id) })
	listed := func(e appui.Event) bool { return e.Files != nil || e.FilesFailed != nil }
	for seq, dir := range []string{"", "missing", "~"} {
		p.ListFiles(id, dir, seq)
		ev := awaitEvent(t, p, listed)
		if failed := ev.FilesFailed != nil; failed != (dir == "missing") {
			t.Fatalf("%q: %+v", dir, ev.FilesFailed)
		}
	}
	if n := server.SFTP.Load(); n != 1 {
		t.Fatalf("%d SFTP channels for three listings", n)
	}
}
