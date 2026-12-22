package instance

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// A socket left by a crash does not keep the profile locked.
func TestStaleSocketIsTakenOver(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	db := filepath.Join(t.TempDir(), "crash.db")
	l := New(db, nil)
	ln, e := net.Listen("unix", l.path)
	if e != nil {
		t.Fatal(e)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // the file stays, nobody listens
	if _, e := os.Stat(l.path); e != nil {
		t.Fatal("no stale socket to test with", e)
	}
	if !l.Take() {
		t.Fatal("a stale socket kept the profile locked")
	}
	l.Release()
}
