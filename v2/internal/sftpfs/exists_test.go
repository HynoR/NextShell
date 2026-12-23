package sftpfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
)

func write(t *testing.T, p, text string, mode os.FileMode) {
	t.Helper()
	if e := os.WriteFile(p, []byte(text), 0o600); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(p, mode); e != nil { // whatever the umask
		t.Fatal(e)
	}
}
func reads(t *testing.T, p, want string) {
	t.Helper()
	if b, e := os.ReadFile(p); e != nil || string(b) != want {
		t.Fatalf("%s: %q %v, want %q", p, b, e, want)
	}
}

// conflict is the typed error of e.
func conflict(t *testing.T, e error) *ExistsError {
	t.Helper()
	var x *ExistsError
	if !errors.As(e, &x) || !errors.Is(e, fs.ErrExist) {
		t.Fatal("want a conflict, got", e)
	}
	return x
}

// Each way of putting one file at a path: it never replaces by itself and says what is there; it replaces
// what was agreed to, and nothing else.
func TestReplacingNeedsAnAgreementToThatFile(t *testing.T) {
	c, root := client(t)
	ctx := context.Background()
	for name, put := range map[string]func(from, to string, agreed *Existing, progress func(int64)) error{
		"upload":   func(from, to string, x *Existing, p func(int64)) error { return c.UploadOver(ctx, from, to, x, p) },
		"download": func(from, to string, x *Existing, p func(int64)) error { return c.DownloadOver(ctx, from, to, x, p) },
		"copy": func(from, to string, x *Existing, p func(int64)) error {
			return CopyOver(ctx, c, c, from, to, true, x, p)
		},
		"move": func(from, to string, x *Existing, _ func(int64)) error { return c.MoveOver(ctx, from, to, x) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, e := filepath.EvalSymlinks(root) // a copy names the resolved path
			if e != nil {
				t.Fatal(e)
			}
			dir = filepath.Join(dir, name)
			os.Mkdir(dir, 0o700)
			from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
			write(t, from, "new contents", 0o644)
			write(t, to, "old", 0o755)
			x := conflict(t, put(from, to, nil, nil))
			if !x.Replaceable || x.Path != to || x.Size != 3 || x.ModTime.IsZero() || x.Local != (name == "download") {
				t.Fatalf("%+v", x)
			}
			reads(t, to, "old")

			// It changed after the user was asked: asked again, about what is there now.
			write(t, to, "changed", 0o755)
			x = conflict(t, put(from, to, &x.Existing, nil))
			if !x.Replaceable || x.Size != 7 {
				t.Fatalf("%+v", x)
			}
			reads(t, to, "changed")
			if name != "move" { // and while the bytes were on their way
				agreed := x.Existing
				again := conflict(t, put(from, to, &agreed, func(int64) { write(t, to, "changed again", 0o755) }))
				if again.Size != 13 {
					t.Fatalf("%+v", again)
				}
				reads(t, to, "changed again")
				x = again
			}

			if e := put(from, to, &x.Existing, nil); e != nil {
				t.Fatal(e)
			}
			reads(t, to, "new contents")
			// The replaced file's permissions stay; a move takes its own along, as mv does.
			if v, _ := os.Lstat(to); name != "move" && v.Mode().Perm() != 0o755 {
				t.Fatal("mode", v.Mode())
			}

			// Agreed to, and gone since: it is put there as if nothing had been.
			write(t, from, "third", 0o644)
			x = conflict(t, put(from, to, nil, nil))
			os.Remove(to)
			if e := put(from, to, &x.Existing, nil); e != nil {
				t.Fatal(e)
			}
			reads(t, to, "third")

			// What is not a file is never up for replacing, even when agreed to.
			write(t, from, "x", 0o644)
			os.Mkdir(filepath.Join(dir, "folder"), 0o700)
			os.Symlink(to, filepath.Join(dir, "link"))
			for _, there := range []string{"folder", "link"} {
				p := filepath.Join(dir, there)
				v, _ := os.Lstat(p)
				for _, agreed := range []*Existing{nil, {Path: p, Size: v.Size(), ModTime: v.ModTime()}} {
					if x := conflict(t, put(from, p, agreed, nil)); x.Replaceable || !strings.Contains(x.Error(), "existing "+there) {
						t.Fatalf("%s: %+v", there, x)
					}
				}
			}
			reads(t, to, "third")
			if left, _ := filepath.Glob(filepath.Join(dir, "*nextshell*")); len(left) != 0 {
				t.Fatal("left behind", left)
			}
		})
	}
}

// A file that comes to the destination during the transfer is a conflict too, not a bare failure.
func TestAFileThatAppearsMeanwhileIsAConflict(t *testing.T) {
	c, root := client(t)
	ctx, from := context.Background(), filepath.Join(root, "from")
	write(t, from, "new", 0o600)
	for name, put := range map[string]func(to string, progress func(int64)) error{
		"upload":   func(to string, p func(int64)) error { return c.UploadOver(ctx, from, to, nil, p) },
		"download": func(to string, p func(int64)) error { return c.DownloadOver(ctx, from, to, nil, p) },
		"copy":     func(to string, p func(int64)) error { return CopyOver(ctx, c, c, from, to, true, nil, p) },
	} {
		to := filepath.Join(root, name)
		if x := conflict(t, put(to, func(int64) { write(t, to, "theirs", 0o600) })); !x.Replaceable || x.Size != 6 {
			t.Fatalf("%s: %+v", name, x)
		}
		reads(t, to, "theirs")
	}
}

// Two transfers approved for one file, reached by two paths: one replaces it, the other finds it changed.
func TestTwoApprovedForOneFileDoNotBothReplaceIt(t *testing.T) {
	c, root := client(t)
	real, linked := filepath.Join(root, "real"), filepath.Join(root, "linked")
	os.Mkdir(real, 0o700)
	os.Symlink(real, linked)
	write(t, filepath.Join(real, "f"), "original", 0o600)
	var ready, done sync.WaitGroup
	ready.Add(2)
	errs := make([]error, 2)
	for i, dir := range []string{real, linked} {
		local, to := filepath.Join(t.TempDir(), "f"), filepath.Join(dir, "f")
		write(t, local, strings.Repeat("x", 20+i), 0o600)
		x := conflict(t, c.UploadOver(t.Context(), local, to, nil, nil))
		done.Go(func() {
			var once sync.Once
			errs[i] = c.UploadOver(t.Context(), local, to, &x.Existing, func(int64) { once.Do(func() { ready.Done(); ready.Wait() }) })
		})
	}
	done.Wait()
	lost := errs[0]
	if lost == nil {
		lost = errs[1]
	} else if errs[1] != nil {
		t.Fatal("neither replaced it", errs)
	}
	if x := conflict(t, lost); !x.Replaceable || x.Size < 20 {
		t.Fatalf("the second is asked again: %+v", x)
	}
}

// realPaths is a server that resolves links in RealPath, as OpenSSH does and pkg/sftp's own does not.
type realPaths struct{ sftp.FileLister }

func (realPaths) RealPath(p string) (string, error) {
	return strings.Replace(p, "/linked", "/real", 1), nil
}

// A file put on itself is refused, also by way of a linked folder.
func TestAFileIsNotReplacedByItself(t *testing.T) {
	c, root := client(t)
	f := filepath.Join(root, "f")
	write(t, f, "data", 0o600)
	v, _ := c.Lstat(f)
	for _, agreed := range []*Existing{nil, {Path: f, Size: v.Size(), ModTime: v.ModTime()}} {
		var x *ExistsError
		if e := c.MoveOver(t.Context(), f, f, agreed); e == nil || errors.As(e, &x) {
			t.Fatal("move", e)
		}
		if e := CopyOver(t.Context(), c, c, f, f, true, agreed, nil); e == nil || errors.As(e, &x) {
			t.Fatal("copy", e)
		}
	}
	reads(t, f, "data")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	h := sftp.InMemHandler()
	h.FileList = realPaths{h.FileList}
	server := sftp.NewRequestServer(pipeConn{c2sR, s2cW}, h)
	go server.Serve()
	raw, e := sftp.NewClientPipe(s2cR, c2sW)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s2cW.Close(); c2sR.Close(); raw.Close(); server.Close() })
	c = &Client{raw}
	if !c.sameName("/real/f", "/linked/f") || c.sameName("/real/f", "/other/f") || c.sameName("/real/f", "/linked/g") {
		t.Fatal("which names are one")
	}
	if _, e := copyTarget(c, c, "/real/f", "/linked/f", true); e == nil {
		t.Fatal("a copy onto its source through a link")
	}
}

// The disk decides what is the same name: one that ignores case finds the file under another spelling.
func TestTheFileSystemDecidesWhatIsTheSameName(t *testing.T) {
	c, root := client(t)
	local := filepath.Join(t.TempDir(), "f")
	write(t, local, "new", 0o600)
	write(t, filepath.Join(root, "Config"), "old", 0o600)
	_, other := os.Lstat(filepath.Join(root, "config"))
	e := c.UploadOver(t.Context(), local, filepath.Join(root, "config"), nil, nil)
	if other == nil {
		conflict(t, e)
	} else if e != nil {
		t.Fatal(e)
	}
	reads(t, filepath.Join(root, "Config"), "old")
}

// A folder's conflicts are not the user's to approve: neither the folder's own nor those of a file in it.
func TestFoldersOfferNothingToReplace(t *testing.T) {
	c, root := client(t)
	from, to := filepath.Join(root, "from"), filepath.Join(root, "to")
	os.Mkdir(from, 0o700)
	write(t, to, "a file", 0o600)
	for name, e := range map[string]error{
		"upload": c.UploadTree(t.Context(), from, to, nil), "download": c.DownloadTree(t.Context(), from, to, nil),
		"copy": CopyTree(t.Context(), c, c, from, to, true, nil), "move": c.RenamePath(from, to),
		"inside": nested(taken(to, false, mustStat(t, to), true)),
	} {
		if x := conflict(t, e); x.Replaceable {
			t.Fatalf("%s: %+v", name, x)
		}
	}
	reads(t, to, "a file")
}
func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	v, e := os.Lstat(p)
	if e != nil {
		t.Fatal(e)
	}
	return v
}

// Without posix-rename nothing can be replaced safely: that is said before any byte is sent, and both files stay.
func TestReplacingWithoutAtomicRename(t *testing.T) {
	if e := sftp.SetSFTPExtensions("hardlink@openssh.com"); e != nil {
		t.Fatal(e)
	}
	defer sftp.SetSFTPExtensions("hardlink@openssh.com", "posix-rename@openssh.com", "statvfs@openssh.com")
	c, root := client(t)
	from, to := filepath.Join(root, "from"), filepath.Join(root, "to")
	write(t, from, "new", 0o600)
	write(t, to, "old", 0o600)
	x := conflict(t, c.UploadOver(t.Context(), from, to, nil, nil)).Existing
	sent := false
	if e := c.UploadOver(t.Context(), from, to, &x, func(int64) { sent = true }); e == nil || !strings.Contains(e.Error(), "lacks atomic overwrite") || sent {
		t.Fatal(e, sent)
	}
	if e := c.MoveOver(t.Context(), from, to, &x); e == nil || !strings.Contains(e.Error(), "lacks atomic overwrite") {
		t.Fatal(e)
	}
	reads(t, from, "new")
	reads(t, to, "old")
}
