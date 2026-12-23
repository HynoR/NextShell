// Package sftpfs provides bounded, atomic transfer primitives on SSH's SFTP subsystem.
package sftpfs

import (
	"cmp"
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Client struct{ *sftp.Client }
type Entry struct {
	Name, Path         string
	Size               int64
	Mode               string
	Directory, Symlink bool
	// A link takes what it points to: Directory, Size and Modified are the target's, Target is where it
	// points as written, and Broken is set when the target cannot be read (it is gone, or out of reach).
	Target   string
	Broken   bool
	Modified time.Time
}

func (c *Client) List(remote string) ([]Entry, error) {
	entries, e := c.ReadDir(remote)
	if e != nil {
		return nil, e
	}
	out := make([]Entry, 0, len(entries))
	for _, v := range entries {
		out = append(out, Entry{Name: v.Name(), Path: path.Join(remote, v.Name()), Size: v.Size(), Mode: UnixMode(v.Mode()), Directory: v.IsDir(), Symlink: v.Mode()&os.ModeSymlink != 0, Modified: v.ModTime()})
	}
	c.resolveLinks(out)
	return out, nil
}

// UnixMode is m as ls -l writes it, ten letters: the type (d, l, p, s, c, b or -), then rwx for the owner,
// the group and others, with setuid and setgid on the owner's and the group's x (s, or S without x) and
// the sticky bit on others' x (t, or T without x). os.FileMode's own String is Go's, not a server's.
func UnixMode(m os.FileMode) string {
	b := []byte("----------")
	switch {
	case m&os.ModeDir != 0:
		b[0] = 'd'
	case m&os.ModeSymlink != 0:
		b[0] = 'l'
	case m&os.ModeNamedPipe != 0:
		b[0] = 'p'
	case m&os.ModeSocket != 0:
		b[0] = 's'
	case m&os.ModeCharDevice != 0:
		b[0] = 'c'
	case m&os.ModeDevice != 0:
		b[0] = 'b'
	}
	for i, c := range "rwxrwxrwx" {
		if m&(1<<uint(8-i)) != 0 {
			b[1+i] = byte(c)
		}
	}
	special := func(i int, on bool, lower, upper byte) {
		if !on {
			return
		}
		if b[i] == 'x' {
			b[i] = lower
		} else {
			b[i] = upper
		}
	}
	special(3, m&os.ModeSetuid != 0, 's', 'S')
	special(6, m&os.ModeSetgid != 0, 's', 'S')
	special(9, m&os.ModeSticky != 0, 't', 'T')
	return string(b)
}

// resolveLinks looks at where the links among entries lead, a few requests at a time (a folder such as
// /usr/bin has hundreds). Nothing is followed further than the one stat: it is the server that resolves it.
func (c *Client) resolveLinks(entries []Entry) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 16)
	for i := range entries {
		if !entries[i].Symlink {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			e := &entries[i]
			e.Target, _ = c.ReadLink(e.Path)
			t, err := c.Stat(e.Path)
			if err != nil {
				e.Broken = true
				return
			}
			e.Directory, e.Size, e.Modified = t.IsDir(), t.Size(), t.ModTime()
		})
	}
	wg.Wait()
}

// Resolve follows p when it is a link, to the path of what it points to and what that is: a write to the
// resolved path changes the target and leaves the link a link. A link that leads nowhere is an error.
// ponytail: a relative target is joined to the link's folder lexically, so a ".." after a folder that is
// itself a link can differ from the server's own reading; ask the server (RealPath) if that ever matters.
func (c *Client) Resolve(p string) (string, os.FileInfo, error) {
	for range 16 {
		v, e := c.Lstat(p)
		if e != nil {
			return "", nil, e
		}
		if v.Mode()&os.ModeSymlink == 0 {
			return p, v, nil
		}
		to, e := c.ReadLink(p)
		if e != nil {
			return "", nil, e
		}
		if !path.IsAbs(to) {
			to = path.Join(path.Dir(p), to)
		}
		p = to
	}
	return "", nil, errors.New("too many levels of symbolic links")
}
func CheckPath(p string) error {
	if strings.IndexByte(p, 0) >= 0 || strings.TrimSpace(p) == "" {
		return errors.New("invalid remote path")
	}
	return nil
}
func (c *Client) RemovePath(p string) error {
	if e := CheckPath(p); e != nil {
		return e
	}
	if path.Clean(p) == "/" || path.Clean(p) == "." {
		return errors.New("refusing root removal")
	}
	v, e := c.Lstat(p)
	if e != nil {
		return e
	}
	if v.IsDir() {
		return c.RemoveDirectory(p)
	}
	return c.Remove(p)
}

// refuseRoot is the guard of every deletion: never the root, the folder itself or anything above it.
func refuseRoot(p string) error {
	if e := CheckPath(p); e != nil {
		return e
	}
	if q := path.Clean(p); q == "/" || q == "." || q == ".." || strings.HasPrefix(q, "../") {
		return errors.New("refusing root removal")
	}
	return nil
}

// walkTree visits p after everything inside it, the deepest first. Links are never followed: Lstat and
// ReadDir report a link to a folder as a link, not IsDir. Cancelling stops before the next item.
func (c *Client) walkTree(ctx context.Context, p string, v os.FileInfo, visit func(string, os.FileInfo) error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if v.IsDir() {
		entries, e := c.ReadDir(p)
		if e != nil {
			return e
		}
		for _, f := range entries {
			if e = c.walkTree(ctx, path.Join(p, f.Name()), f, visit); e != nil {
				return e
			}
		}
	}
	return visit(p, v)
}

// Tally counts what RemoveTree takes along: the files (a link counts as one, and is never followed) and
// the folders, p itself included.
func (c *Client) Tally(ctx context.Context, p string) (files, dirs int, err error) {
	if err = refuseRoot(p); err != nil {
		return
	}
	v, e := c.Lstat(p)
	if e != nil {
		return 0, 0, e
	}
	err = c.walkTree(ctx, p, v, func(_ string, v os.FileInfo) error {
		if v.IsDir() {
			dirs++
		} else { // a link to a folder is not IsDir here: it is a file to unlink
			files++
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return
}

// RemoveTree deletes p and what is inside it, the deepest first. Links are unlinked, never followed.
// removed is told how many items are gone so far. Cancelling stops between two items; a path that is
// already gone counts as done, so a retry carries on where a failed run stopped.
func (c *Client) RemoveTree(ctx context.Context, p string, removed func(n int)) error {
	if e := refuseRoot(p); e != nil {
		return e
	}
	v, e := c.Lstat(p)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	n := 0
	return c.walkTree(ctx, p, v, func(p string, v os.FileInfo) (e error) {
		if v.IsDir() {
			e = c.RemoveDirectory(p)
		} else {
			e = c.Remove(p)
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		n++
		if removed != nil {
			removed(n)
		}
		return nil
	})
}

// RenamePath renames from to a name that is free.
func (c *Client) RenamePath(from, to string) error {
	return c.MoveOver(context.Background(), from, to, nil)
}

// Copy streams r into w in 128 KiB chunks, checking ctx before each one. Both ends are wrapped so that
// io.CopyBuffer cannot hand off to an os.File's WriterTo or ReaderFrom, which on darwin and windows fall
// back to 32 KiB chunks.
func Copy(ctx context.Context, w io.Writer, r io.Reader, progress func(int64)) error {
	_, e := io.CopyBuffer(&CtxWriter{Ctx: ctx, W: w, Progress: progress}, &CtxReader{Ctx: ctx, R: r}, make([]byte, 128<<10))
	return e
}

// CtxReader/CtxWriter make pkg/sftp's pipelined ReadFrom/WriteTo cancellable and observable. Those keep up
// to 64 x 32 KiB requests in flight. The Read/Write loop this replaces waited one round trip per 32 KiB
// (write) or per 128 KiB (read): at 20 ms RTT that was 1.4 MB/s up and 5.5 MB/s down instead of line rate.
// Progress, if set, is told the running total after each Read or Write that moved bytes.
type CtxReader struct {
	Ctx      context.Context
	R        io.Reader
	n        int64
	Progress func(int64)
}

func (r *CtxReader) Read(p []byte) (int, error) {
	if e := r.Ctx.Err(); e != nil {
		return 0, e
	}
	n, e := r.R.Read(p)
	r.n += int64(n)
	if n > 0 && r.Progress != nil {
		r.Progress(r.n)
	}
	return n, e
}

type CtxWriter struct {
	Ctx      context.Context
	W        io.Writer
	n        int64
	Progress func(int64)
}

func (w *CtxWriter) Write(p []byte) (int, error) {
	if e := w.Ctx.Err(); e != nil {
		return 0, e
	}
	n, e := w.W.Write(p)
	w.n += int64(n)
	if n > 0 && w.Progress != nil {
		w.Progress(w.n)
	}
	return n, e
}

// push streams r into the remote file with pipelined writes. A remote source (*sftp.File, as in
// CopyTree/Cross) is read through a pipe fed by its own pipelined WriteTo, so neither side waits a round
// trip per chunk. Concurrent writes can leave holes after an error; the caller only publishes the file on
// success and removes it otherwise.
func push(ctx context.Context, f *sftp.File, r io.Reader, progress func(int64)) error {
	if src, ok := r.(*sftp.File); ok {
		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() { _, e := src.WriteTo(pw); pw.CloseWithError(e); close(done) }()
		defer func() { pr.CloseWithError(context.Canceled); <-done }()
		r = pr
	}
	_, e := f.ReadFromWithConcurrency(&CtxReader{Ctx: ctx, R: r, Progress: progress}, 0)
	return e
}

// adopt gives temp, which is about to replace old, old's owner and group, or its group alone when only root
// may give a file away. It returns old's setuid, setgid and sticky bits, for the Chmod that must follow
// (chown clears them), less those that would now stand for another user or group.
func (c *Client) adopt(temp string, old os.FileInfo) os.FileMode {
	was, ok := old.Sys().(*sftp.FileStat)
	info, e := c.Lstat(temp)
	if !ok || e != nil {
		return 0
	}
	now, ok := info.Sys().(*sftp.FileStat)
	if !ok {
		return 0
	}
	owner, group := now.UID == was.UID, now.GID == was.GID
	if !owner || !group {
		if c.Chown(temp, int(was.UID), int(was.GID)) == nil {
			owner, group = true, true
		} else if !owner && !group {
			group = c.Chown(temp, int(now.UID), int(was.GID)) == nil
		}
	}
	special := was.Mode & 0o7000
	if !owner {
		special &^= 0o4000
	}
	if !group {
		special &^= 0o2000
	}
	return os.FileMode(special) // as POSIX bits, which Chmod takes
}

// UploadReader writes r beside remote and then puts it in place. A file it overwrites passes on its owner,
// group and special bits, as far as the server lets this user set them; the permissions are mode's.
func (c *Client) UploadReader(ctx context.Context, r io.Reader, remote string, overwrite bool, mode os.FileMode, progress func(int64)) error {
	return c.put(ctx, r, remote, over{any: overwrite}, mode, progress)
}
func (c *Client) put(ctx context.Context, r io.Reader, remote string, may over, mode os.FileMode, progress func(int64)) error {
	if e := CheckPath(remote); e != nil {
		return e
	}
	old, e := c.Lstat(remote)
	if e != nil {
		if !os.IsNotExist(e) {
			return e
		}
		old = nil
	}
	replace := may.any || old != nil && may.agreed.is(remote, old)
	if old != nil && !replace {
		return taken(remote, false, old, true)
	}
	if old != nil && !old.Mode().IsRegular() {
		return errors.New("remote destination is not a regular file")
	}
	if replace { // told before the bytes are sent, not after
		if e = c.canReplace(); e != nil {
			return e
		}
	}
	if old != nil && may.keep {
		mode = old.Mode()
	}
	temp := remote + ".nextshell-" + uuid.NewString() + ".part"
	f, e := c.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if e != nil {
		return e
	}
	defer c.Remove(temp)
	e = push(ctx, f, r, progress)
	if e = cmp.Or(e, f.Close()); e != nil {
		return e
	}
	var special os.FileMode
	if old != nil {
		special = c.adopt(temp, old)
	}
	e = c.Chmod(temp, mode.Perm()|special)
	if e != nil && special != 0 { // some systems refuse these bits instead of dropping them
		e = c.Chmod(temp, mode.Perm())
	}
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if may.any {
		return c.PosixRename(temp, remote)
	}
	if replace {
		if gone, e := c.replaceAgreed(ctx, temp, remote, may.agreed); !gone {
			return e
		}
	}
	if _, ok := c.HasExtension("hardlink@openssh.com"); ok { // a link never replaces what is there
		if e = c.Link(temp, remote); e == nil {
			return nil
		}
		// The server has the extension but the folder's file system may have no hard links (CIFS, FUSE, vfat).
		if v, e2 := c.Lstat(remote); e2 == nil {
			return taken(remote, false, v, true)
		} else if !os.IsNotExist(e2) {
			return e
		}
	}
	return c.renameFree(ctx, temp, remote)
}

// Upload sends a local file; one it overwrites keeps its permissions too.
func (c *Client) Upload(ctx context.Context, local, remote string, overwrite bool, progress func(int64)) error {
	return c.upload(ctx, local, remote, over{any: overwrite, keep: true}, progress)
}
func (c *Client) upload(ctx context.Context, local, remote string, may over, progress func(int64)) error {
	info, e := os.Lstat(local)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("upload source must be a regular file, not a symlink/directory")
	}
	f, e := os.Open(local)
	if e != nil {
		return e
	}
	defer f.Close()
	return c.put(ctx, f, remote, may, info.Mode(), progress)
}
func (c *Client) Download(ctx context.Context, remote, local string, overwrite bool, progress func(int64)) error {
	return c.download(ctx, remote, local, over{any: overwrite}, progress)
}
func (c *Client) download(ctx context.Context, remote, local string, may over, progress func(int64)) error {
	info, e := c.Lstat(remote)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("download source must be a regular file")
	}
	old, e := os.Lstat(local)
	if e != nil {
		old = nil
	} else if old.IsDir() || !may.any && !may.agreed.is(local, old) {
		return taken(local, true, old, true)
	}
	r, e := c.Open(remote)
	if e != nil {
		return e
	}
	defer r.Close()
	temp, e := os.CreateTemp(filepath.Dir(local), ".nextshell-*.part")
	if e != nil {
		return e
	}
	tmp := temp.Name()
	defer os.Remove(tmp)
	_, e = r.WriteTo(&CtxWriter{Ctx: ctx, W: temp, Progress: progress})
	if e = cmp.Or(e, temp.Close()); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if old != nil && old.Mode().IsRegular() {
		os.Chmod(tmp, old.Mode().Perm()) // a disk without permissions may refuse: the download still counts
	}
	if may.any {
		return os.Rename(tmp, local)
	}
	if old != nil {
		if gone, e := replaceLocal(ctx, tmp, local, may.agreed); !gone {
			return e
		}
	}
	e = Publish(tmp, local)
	if errors.Is(e, os.ErrExist) {
		if v, e2 := os.Lstat(local); e2 == nil {
			return taken(local, true, v, true)
		}
	}
	return e
}

// replaceLocal is replaceAgreed on the local disk.
func replaceLocal(ctx context.Context, from, to string, agreed *Existing) (gone bool, err error) {
	done, e := turn(ctx, to)
	if e != nil {
		return false, e
	}
	defer done()
	v, e := os.Lstat(to)
	switch {
	case os.IsNotExist(e):
		return true, nil
	case e != nil:
		return false, e
	case !agreed.is(to, v):
		return false, taken(to, true, v, true)
	}
	return false, os.Rename(from, to)
}

var link = os.Link // a test stands in a file system without hard links

// Publish puts the finished file tmp at local, in the same folder, and never replaces a file already there.
// tmp may be left behind. Where hard links do not work (exFAT, FAT32, some network drives) it reserves the
// name with an empty file and renames over that one.
func Publish(tmp, local string) error {
	e := link(tmp, local)
	if e == nil || errors.Is(e, os.ErrExist) {
		return e
	}
	f, e := os.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	f.Close()
	if e = os.Rename(tmp, local); e != nil {
		os.Remove(local)
	}
	return e
}

// Cross copies a file between servers; one it overwrites keeps its permissions.
func Cross(ctx context.Context, from, to *Client, source, destination string, overwrite bool, progress func(int64)) error {
	return cross(ctx, from, to, source, destination, over{any: overwrite, keep: true}, progress)
}
func cross(ctx context.Context, from, to *Client, source, destination string, may over, progress func(int64)) error {
	v, e := from.Lstat(source)
	if e != nil {
		return e
	}
	if !v.Mode().IsRegular() {
		return errors.New("cross-server source must be regular")
	}
	r, e := from.Open(source)
	if e != nil {
		return e
	}
	defer r.Close()
	return to.put(ctx, r, destination, may, v.Mode(), progress)
}
