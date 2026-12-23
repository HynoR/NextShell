package sftpfs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"
)

func TestDownloadWhereHardLinksDoNotWork(t *testing.T) {
	c, root, _ := pipeClient(t)
	os.WriteFile(filepath.Join(root, "f"), []byte("data"), 0o600)
	link = func(old, new string) error {
		return &os.LinkError{Op: "link", Old: old, New: new, Err: errors.ErrUnsupported}
	}
	t.Cleanup(func() { link = os.Link })
	dir := t.TempDir()
	local := filepath.Join(dir, "f")
	if e := c.Download(context.Background(), remoteDir(root)+"/f", local, false, nil); e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadFile(local); string(got) != "data" {
		t.Fatalf("%q", got)
	}
	// a file that is there by the time of publishing stays
	tmp := filepath.Join(dir, "tmp")
	os.WriteFile(tmp, []byte("new"), 0o600)
	if e := Publish(tmp, local); !errors.Is(e, os.ErrExist) {
		t.Fatal("want ErrExist, got", e)
	}
	if got, _ := os.ReadFile(local); string(got) != "data" {
		t.Fatalf("replaced by %q", got)
	}
	// a failed rename does not leave the empty file that held the name
	if e := Publish(filepath.Join(dir, "missing"), filepath.Join(dir, "free")); e == nil {
		t.Fatal("published nothing")
	}
	if _, e := os.Lstat(filepath.Join(dir, "free")); !os.IsNotExist(e) {
		t.Fatal("placeholder left", e)
	}
}

// noLinks is a server that announces hardlink@openssh.com and then refuses every link, as OpenSSH does for
// a folder on a file system without them.
type noLinks struct{ sftp.FileCmder }

func (n noLinks) Filecmd(r *sftp.Request) error {
	if r.Method == "Link" {
		return sftp.ErrSSHFxFailure
	}
	return n.FileCmder.Filecmd(r)
}

func TestUploadWhereHardLinksDoNotWork(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	h := sftp.InMemHandler()
	h.FileCmd = noLinks{h.FileCmd}
	server := sftp.NewRequestServer(pipeConn{c2sR, s2cW}, h)
	go server.Serve()
	raw, e := sftp.NewClientPipe(s2cR, c2sW)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s2cW.Close(); c2sR.Close(); raw.Close(); server.Close() })
	c := &Client{raw}
	if _, ok := c.HasExtension("hardlink@openssh.com"); !ok {
		t.Fatal("the server does not announce hard links")
	}
	if e := c.UploadReader(context.Background(), strings.NewReader("data"), "/f", false, 0o600, nil); e != nil {
		t.Fatal(e)
	}
	entries, e := c.ReadDir("/")
	if e != nil || len(entries) != 1 || entries[0].Name() != "f" || entries[0].Size() != 4 {
		t.Fatal(entries, e)
	}
}
