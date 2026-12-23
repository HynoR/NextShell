package transfer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/testutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(t *testing.T, name string, kind byte, size int64) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if e := tw.WriteHeader(&tar.Header{Name: name, Typeflag: kind, Mode: 0600, Size: size, Linkname: "../outside"}); e != nil {
		t.Fatal(e)
	}
	if kind == tar.TypeReg {
		tw.Write(make([]byte, size))
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}
func TestPackedArchiveSafety(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", `a\escape`} {
		t.Run(name, func(t *testing.T) {
			if e := Extract(context.Background(), bytes.NewReader(archive(t, name, tar.TypeReg, 1)), t.TempDir(), 100); e == nil {
				t.Fatal("path escape accepted")
			}
		})
	}
	for _, kind := range []byte{tar.TypeLink, tar.TypeCont} {
		t.Run(string(kind), func(t *testing.T) {
			if e := Extract(context.Background(), bytes.NewReader(archive(t, "link", kind, 0)), t.TempDir(), 100); e == nil {
				t.Fatal("special entry accepted")
			}
		})
	}
	if e := Extract(context.Background(), bytes.NewReader(archive(t, "big", tar.TypeReg, 101)), t.TempDir(), 100); e == nil {
		t.Fatal("expanded limit ignored")
	}
	valid := archive(t, "ok", tar.TypeReg, 1)
	for _, bad := range [][]byte{valid[:len(valid)-5], append(append([]byte{}, valid[:len(valid)-1]...), valid[len(valid)-1]^1)} {
		if e := Extract(context.Background(), bytes.NewReader(bad), t.TempDir(), 100); e == nil {
			t.Fatal("gzip trailer corruption accepted")
		}
	}
}

// Links and special files are left out of both directions, never followed and never made.
func TestPackedSkipsLinks(t *testing.T) {
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeFifo, tar.TypeChar, tar.TypeBlock} {
		dest := t.TempDir()
		if e := Extract(context.Background(), bytes.NewReader(archive(t, "link", kind, 0)), dest, 100); e != nil {
			t.Fatalf("type %c: %v", kind, e)
		}
		if left, _ := os.ReadDir(dest); len(left) != 0 {
			t.Fatalf("type %c: extracted %v", kind, left)
		}
	}
	root, outside := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0600)
	os.WriteFile(filepath.Join(root, "file"), []byte("kept"), 0600)
	if e := os.Symlink(outside, filepath.Join(root, "link")); e != nil {
		t.Skip("cannot make a symlink:", e)
	}
	var b bytes.Buffer
	if e := Pack(context.Background(), root, &b); e != nil {
		t.Fatal(e)
	}
	dest := t.TempDir()
	if e := Extract(context.Background(), &b, dest, 100); e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadDir(dest); len(got) != 1 || got[0].Name() != "file" {
		t.Fatal("packed", got)
	}
}

// remote is a session on the in-process server, which runs commands in root.
func remote(t *testing.T) (*sshclient.Session, string) {
	t.Helper()
	testutil.RequirePOSIXRemote(t)
	root := t.TempDir()
	server, e := testutil.New(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	s, e := sshclient.Dial(context.Background(), server.Options())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s, root
}

func TestPackedUploadSaysTheTargetExists(t *testing.T) {
	s, root := remote(t)
	target := filepath.Join(root, "taken")
	os.Mkdir(target, 0700)
	if e := UploadPacked(context.Background(), s, t.TempDir(), target, nil); e == nil || !strings.Contains(e.Error(), "file exists") {
		t.Fatal(e)
	}
}

// A file that changes while GNU tar reads it (exit status 1) does not undo the download; the same status
// from another tar, and any other status, does.
func TestPackedDownloadTarStatus(t *testing.T) {
	s, root := remote(t)
	sent := filepath.Join(root, "sent")
	os.WriteFile(sent, archive(t, "log", tar.TypeReg, 4), 0600)
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, c := range []struct {
		gnu, status string
		ok          bool
	}{{"0", "1", true}, {"0", "2", false}, {"64", "1", false}} {
		script := "#!/bin/sh\nif [ \"$2\" = --version ]; then exit " + c.gnu + "; fi\ncat " + Quote(sent) + "\nexit " + c.status + "\n"
		if e := os.WriteFile(filepath.Join(bin, "tar"), []byte(script), 0700); e != nil {
			t.Fatal(e)
		}
		local := filepath.Join(t.TempDir(), "copy")
		e := DownloadPacked(context.Background(), s, root, local, nil)
		got, _ := os.ReadFile(filepath.Join(local, "log"))
		if (e == nil) != c.ok || (len(got) == 4) != c.ok {
			t.Fatalf("GNU probe %s, status %s: %v, %q", c.gnu, c.status, e, got)
		}
	}
}
func TestRealSSHPackedTransferAndQuote(t *testing.T) {
	testutil.RequireLinuxRemote(t)
	root := t.TempDir()
	server, e := testutil.New(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	s, e := sshclient.Dial(context.Background(), server.Options())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	local := t.TempDir()
	os.Mkdir(filepath.Join(local, "nested"), 0700)
	os.WriteFile(filepath.Join(local, "nested", "中文 ' file"), []byte("packed bytes"), 0600)
	remote := filepath.Join(root, "remote ' ; safe")
	var up int64
	if e = UploadPacked(context.Background(), s, local, remote, func(n int64) { up = n }); e != nil || up == 0 {
		t.Fatal(e, up)
	}
	if e = UploadPacked(context.Background(), s, local, remote, nil); e == nil {
		t.Fatal("merged existing tree")
	}
	download := filepath.Join(t.TempDir(), "copy")
	var down int64
	if e = DownloadPacked(context.Background(), s, remote, download, func(n int64) { down = n }); e != nil || down == 0 {
		t.Fatal(e, down)
	}
	got, e := os.ReadFile(filepath.Join(download, "nested", "中文 ' file"))
	if e != nil || string(got) != "packed bytes" {
		t.Fatal(string(got), e)
	}
	if e = DownloadPacked(context.Background(), s, remote, download, nil); e == nil {
		t.Fatal("replaced existing destination")
	}
	marker := filepath.Join(root, "INJECTION")
	if e = DownloadPacked(context.Background(), s, "missing'; touch "+marker+"; '", filepath.Join(t.TempDir(), "bad"), nil); e == nil {
		t.Fatal("bad path accepted")
	}
	if _, e = os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("shell injection")
	}
	entries, _ := os.ReadDir(root)
	for _, v := range entries {
		if v.Name() != filepath.Base(remote) {
			t.Fatal("remote staging left", v.Name())
		}
	}
	if server.Execs.Load() < 4 {
		t.Fatal("did not use real SSH exec")
	}
}
