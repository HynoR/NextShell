//go:build interop

package interop

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nextshell.dev/v2/internal/transfer"
)

func TestPackedTransferDebian(t *testing.T) {
	for _, v := range []Variant{Debian, Ubuntu} {
		t.Run(v.Name, func(t *testing.T) { packedRoundTrip(t, Shared(t, v)) })
	}
}

func packedRoundTrip(t *testing.T, c *Container) {
	_, s := sftpOn(t, c)
	ctx := context.Background()
	local := filepath.Join(t.TempDir(), "tree")
	makeTree(t, local, 200)
	want := localTree(t, local)

	for _, dest := range []string{"/home/tester/packed", "/home/tester/it's a \"packed\" 目录 $x"} {
		Sh(t, s, "rm -rf ~/packed ~/it*packed*")
		var prog int64
		if err := transfer.UploadPacked(ctx, s, local, dest, func(n int64) { prog = n }); err != nil {
			t.Fatalf("%q: %v", dest, err)
		}
		if got := remoteTree(t, s, dest); !slices.Equal(got, want) {
			t.Fatalf("%q: tree differs", dest)
		}
		t.Logf("%q: %d bytes of tar.gz sent", dest, prog)
		if err := transfer.UploadPacked(ctx, s, local, dest, nil); err == nil || !strings.Contains(err.Error(), "file exists") {
			t.Errorf("%q: packed upload onto an existing destination: %v", dest, err)
		}
		if got := remoteTree(t, s, dest); !slices.Equal(got, want) {
			t.Errorf("%q: refused upload damaged the existing tree", dest)
		}
		if left := strings.TrimSpace(Sh(t, s, "ls -A ~ | grep nextshell-pack || true")); left != "" {
			t.Errorf("%q: staging left behind: %s", dest, left)
		}

		back := filepath.Join(t.TempDir(), "back")
		if err := transfer.DownloadPacked(ctx, s, dest, back, nil); err != nil {
			t.Fatalf("%q: download: %v", dest, err)
		}
		if got := localTree(t, back); !slices.Equal(got, want) {
			t.Fatalf("%q: downloaded tree differs", dest)
		}
		if err := transfer.DownloadPacked(ctx, s, dest, back, nil); err == nil {
			t.Errorf("download over an existing local dir succeeded")
		}
	}
	if err := transfer.DownloadPacked(ctx, s, "/home/tester/does-not-exist", filepath.Join(t.TempDir(), "x"), nil); err == nil {
		t.Error("download of a missing remote dir succeeded")
	}
}

func TestPackedTransferAlpineBusyBox(t *testing.T) {
	// BusyBox tar and mv understand everything packed transfer uses (tar -xzf/-czf, mv -T -n).
	packedRoundTrip(t, Shared(t, Alpine))
}

// Links in a folder do not stop it: symbolic ones are left out in both directions, and a hard-linked file
// arrives under each of its names (GNU tar; BusyBox tar cannot send it that way).
func TestPackedTransferLinks(t *testing.T) {
	c := Shared(t, Debian)
	_, s := sftpOn(t, c)
	Sh(t, s, "rm -rf ~/links ~/links-up; mkdir -p ~/links/v1 && cd ~/links && echo x > v1/a && ln v1/a v1/b && ln -s v1 current && ln -s /nowhere broken && mkfifo pipe")
	back := filepath.Join(t.TempDir(), "back")
	if err := transfer.DownloadPacked(context.Background(), s, "/home/tester/links", back, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if got, err := os.ReadFile(filepath.Join(back, "v1", name)); string(got) != "x\n" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if left, _ := os.ReadDir(back); len(left) != 1 {
		t.Errorf("links downloaded: %v", left)
	}
	if err := os.Symlink("v1", filepath.Join(back, "current")); err != nil {
		t.Fatal(err)
	}
	if err := transfer.UploadPacked(context.Background(), s, back, "/home/tester/links-up", nil); err != nil {
		t.Fatal(err)
	}
	if got := Sh(t, s, "cd ~/links-up && find . | sort"); got != ".\n./v1\n./v1/a\n./v1/b\n" {
		t.Errorf("uploaded %q", got)
	}
}

// A remote whose mv lacks -T (older BusyBox, BSD/macOS, some appliances): the upload must fail with a
// message that names the problem, leave no destination and no staging directory, and never touch
// anything that already exists.
func TestPackedUploadWithoutGNUMv(t *testing.T) {
	c := Start(t, Spec{Variant: Alpine})
	c.Exec(t, `mv /bin/mv /bin/mv.real && printf '#!/bin/sh\ncase " $* " in *" -T "*) echo "mv: unrecognized option: T" >&2; exit 1;; esac\nexec /bin/mv.real "$@"\n' > /bin/mv && chmod +x /bin/mv`)
	_, s := sftpOn(t, c)
	local := filepath.Join(t.TempDir(), "tree")
	makeTree(t, local, 30)
	Sh(t, s, "mkdir -p ~/keep && echo precious > ~/keep/data")

	err := transfer.UploadPacked(context.Background(), s, local, "/home/tester/new", nil)
	if err == nil {
		t.Fatal("upload succeeded although mv -T is unavailable")
	}
	t.Logf("error shown to the user: %v", err)
	if !strings.Contains(err.Error(), "unrecognized option") {
		t.Errorf("error does not carry the remote's complaint: %q", err)
	}
	if out := strings.TrimSpace(Sh(t, s, "ls -A ~ | grep -E '^new$|nextshell' || true")); out != "" {
		t.Fatalf("failed upload left %q behind", out)
	}
	if got := Sh(t, s, "cat ~/keep/data"); got != "precious\n" {
		t.Fatalf("existing data changed: %q", got)
	}
}

// Cancelling a packed upload kills the remote shell, which never gets to run its own cleanup trap:
// the client removes the staging directory, and the destination never appears.
func TestPackedUploadCancelLeavesNothing(t *testing.T) {
	c := Shared(t, Debian)
	_, s := sftpOn(t, c)
	local := filepath.Join(t.TempDir(), "tree")
	if e := os.MkdirAll(local, 0o755); e != nil {
		t.Fatal(e)
	}
	big := make([]byte, 64<<20) // random: gzip cannot shrink it, so the transfer outlasts the cancel
	rand.Read(big)
	if e := os.WriteFile(filepath.Join(local, "big"), big, 0o644); e != nil {
		t.Fatal(e)
	}
	Sh(t, s, "rm -rf ~/cancelled")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	err := transfer.UploadPacked(ctx, s, local, "/home/tester/cancelled", func(n int64) {
		if n > 1<<20 {
			cancel()
		}
	})
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		left := strings.TrimSpace(Sh(t, s, "ls -A ~ | grep -E 'nextshell-pack|^cancelled$' || true"))
		if left == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled upload left %q behind", left)
		}
	}
}
