package sftpfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Existing is a file found where a transfer would write, as it was then: what the user is asked about, and
// what an agreement to replace it is bound to. SFTP gives ModTime in whole seconds, so one read from a
// server compares with that server's later answer, and a Local one with the local disk's.
type Existing struct {
	Path    string
	Local   bool // on this machine, not on a server
	Size    int64
	ModTime time.Time
}

// is reports whether v, found at p, is still the file agreed on: a regular file of the same size and time.
func (x *Existing) is(p string, v os.FileInfo) bool {
	return x != nil && v.Mode().IsRegular() && x.Path == p && x.Size == v.Size() && x.ModTime.Equal(v.ModTime())
}

// ExistsError says that a transfer's destination is taken. Replaceable is set when both the source and what
// is there are regular files: folders, links and special files are never replaced.
type ExistsError struct {
	Existing
	Replaceable bool
	text        string
}

func (e *ExistsError) Error() string        { return e.text }
func (e *ExistsError) Is(target error) bool { return target == fs.ErrExist }

// taken is the error for v in the way at p; file tells that the source is a regular file.
func taken(p string, local bool, v os.FileInfo, file bool) error {
	text := "remote destination"
	if local {
		text = "local destination"
	}
	switch m := v.Mode(); {
	case m.IsDir():
		text += " is an existing folder"
	case m&os.ModeSymlink != 0:
		text += " is an existing link"
	case !m.IsRegular():
		text += " is an existing special file"
	default:
		text += " exists"
	}
	return &ExistsError{Existing{p, local, v.Size(), v.ModTime()}, file && v.Mode().IsRegular(), text}
}

// nested is e for an item inside a folder being copied, where two names may land on one (a server that
// ignores case): a folder is never merged, so there is nothing to agree to.
func nested(e error) error {
	var t *ExistsError
	if errors.As(e, &t) {
		t.Replaceable = false
	}
	return e
}

// Free fails when something is at remote, where a folder is to go.
func (c *Client) Free(remote string) error {
	if v, e := c.Lstat(remote); e == nil {
		return taken(remote, false, v, false)
	}
	return nil
}

// LocalFree is Free for a local path.
func LocalFree(local string) error {
	if v, e := os.Lstat(local); e == nil {
		return taken(local, true, v, false)
	}
	return nil
}

// over is what may happen to a file already at a destination. The zero value never replaces it.
type over struct {
	any    bool      // replace whatever file is there
	agreed *Existing // replace this one, and only as it was
	keep   bool      // the new file takes the permissions of the one it replaces
}

// turns lets one transfer at a time put a file of a given name in place. Two approved for the same file,
// maybe by different paths, would otherwise both find it unchanged and the last would win. Names that differ
// in case share a turn: they may be one file.
var turns = struct {
	sync.Mutex
	held map[string]chan struct{}
}{held: map[string]chan struct{}{}}

func turn(ctx context.Context, p string) (done func(), err error) {
	name := strings.ToLower(path.Base(filepath.ToSlash(p)))
	for {
		turns.Lock()
		busy := turns.held[name]
		if busy == nil {
			mine := make(chan struct{})
			turns.held[name] = mine
			turns.Unlock()
			return func() {
				turns.Lock()
				delete(turns.held, name)
				turns.Unlock()
				close(mine)
			}, nil
		}
		turns.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (c *Client) canReplace() error {
	if _, ok := c.HasExtension("posix-rename@openssh.com"); !ok {
		return errors.New("server lacks atomic overwrite extension; original destination left intact")
	}
	return nil
}

// replaceAgreed renames from over the file agreed on, unless that one has changed. gone reports that
// nothing is there any more, and nothing was done.
func (c *Client) replaceAgreed(ctx context.Context, from, to string, agreed *Existing) (gone bool, err error) {
	done, e := turn(ctx, to)
	if e != nil {
		return false, e
	}
	defer done()
	v, e := c.Lstat(to)
	switch {
	case os.IsNotExist(e):
		return true, nil
	case e != nil:
		return false, e
	case !agreed.is(to, v):
		return false, taken(to, false, v, true)
	}
	if e = c.canReplace(); e != nil {
		return false, e
	}
	return false, c.PosixRename(from, to)
}

// renameFree renames from to a name that must be free.
func (c *Client) renameFree(ctx context.Context, from, to string) error {
	done, e := turn(ctx, to)
	if e != nil {
		return e
	}
	defer done()
	if v, e := c.Lstat(to); e == nil {
		return taken(to, false, v, true)
	}
	if e = c.Rename(from, to); e != nil {
		if v, e2 := c.Lstat(to); e2 == nil { // it came in between
			return taken(to, false, v, true)
		}
	}
	return e
}

// MoveOver renames from to to, which must be free or, for a file, still be the one agreed on (nil: none).
func (c *Client) MoveOver(ctx context.Context, from, to string, agreed *Existing) error {
	if e := CheckPath(from); e != nil {
		return e
	}
	if e := CheckPath(to); e != nil {
		return e
	}
	if path.Clean(from) == "/" || path.Clean(from) == "." {
		return errors.New("refusing root rename")
	}
	if agreed != nil {
		v, e := c.Lstat(from)
		if e != nil {
			return e
		}
		if v.Mode().IsRegular() && !c.sameName(from, to) {
			if gone, e := c.replaceAgreed(ctx, from, to, agreed); !gone {
				return e
			}
		}
	}
	e := c.renameFree(ctx, from, to)
	var t *ExistsError
	if errors.As(e, &t) {
		if c.sameName(from, to) {
			return errors.New("source and destination are the same file")
		}
		v, e := c.Lstat(from)
		if e != nil {
			return e
		}
		t.Replaceable = t.Replaceable && v.Mode().IsRegular()
	}
	return e
}

// sameName reports whether a and b are one name in one folder, also when linked folders lead there.
func (c *Client) sameName(a, b string) bool {
	if path.Clean(a) == path.Clean(b) {
		return true
	}
	if path.Base(a) != path.Base(b) {
		return false
	}
	x, e := c.RealPath(path.Dir(a))
	y, e2 := c.RealPath(path.Dir(b))
	return e == nil && e2 == nil && x == y
}

// UploadOver is Upload that may replace the file agreed on (nil: none).
func (c *Client) UploadOver(ctx context.Context, local, remote string, agreed *Existing, progress func(int64)) error {
	return c.upload(ctx, local, remote, over{agreed: agreed, keep: true}, progress)
}

// DownloadOver is Download that may replace the local file agreed on (nil: none).
func (c *Client) DownloadOver(ctx context.Context, remote, local string, agreed *Existing, progress func(int64)) error {
	return c.download(ctx, remote, local, over{agreed: agreed}, progress)
}

// CopyOver is CopyTree that may replace the file agreed on (nil: none) when the source is a file too.
func CopyOver(ctx context.Context, source, target *Client, from, to string, sameServer bool, agreed *Existing, progress func(int64)) error {
	if agreed != nil {
		info, e := source.Lstat(from)
		if e != nil {
			return e
		}
		if info.Mode().IsRegular() {
			if to, e = copyTarget(source, target, from, to, sameServer); e != nil {
				return e
			}
			return cross(ctx, source, target, from, to, over{agreed: agreed, keep: true}, progress)
		}
	}
	return CopyTree(ctx, source, target, from, to, sameServer, progress)
}
