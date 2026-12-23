//go:build !windows

package sftpfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Overwriting keeps the old file's group and special bits; internal/interop has the owner's side, which
// needs root. The permissions stay the caller's.
func TestOverwriteKeepsGroupAndSpecialBits(t *testing.T) {
	c, root := client(t)
	p := filepath.Join(root, "f")
	gid := func() int {
		v, e := os.Lstat(p)
		if e != nil {
			t.Fatal(e)
		}
		return int(v.Sys().(*syscall.Stat_t).Gid)
	}
	os.WriteFile(p, []byte("old"), 0o600)
	fresh := gid() // what a new file here gets
	groups, _ := os.Getgroups()
	if os.Geteuid() == 0 {
		groups = append(groups, fresh+1)
	}
	for _, g := range groups {
		if g != fresh && os.Chown(p, -1, g) == nil {
			break
		}
	}
	want := gid()
	if want == fresh {
		t.Log("this user has one group only: just the bits are checked")
	}
	if e := os.Chmod(p, 0o750|os.ModeSetuid|os.ModeSetgid); e != nil {
		t.Fatal(e)
	}
	if e := c.UploadReader(context.Background(), strings.NewReader("new"), p, true, 0o710, nil); e != nil {
		t.Fatal(e)
	}
	v, _ := os.Lstat(p)
	if gid() != want || v.Mode() != 0o710|os.ModeSetuid|os.ModeSetgid {
		t.Fatalf("group %d (want %d), mode %v", gid(), want, v.Mode())
	}
}
