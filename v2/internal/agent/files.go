package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nextshell.dev/v2/internal/sftpfs"
)

// FileBackend is the optional part of a Backend that serves file_transfer over the session's own
// SSH connection. A Backend without it answers file_transfer with `unavailable`.
type FileBackend interface {
	// SFTP runs fn with an SFTP client on the connection of the live session id.
	SFTP(ctx context.Context, session string, fn func(*sftpfs.Client) error) error
	// AgentDownloadDir is the local directory file_transfer writes into and uploads from; "" means DefaultDownloadDir.
	AgentDownloadDir() string
}

// file_transfer limits.
const (
	DefaultMaxDownload = int64(1 << 30)
	fileTransferTime   = 30 * time.Minute
)

// DefaultDownloadDir is where file_transfer writes when neither the gateway nor the backend names a
// directory: ~/Downloads/NextShell.
func DefaultDownloadDir() string {
	home, e := os.UserHomeDir()
	if e != nil {
		return ""
	}
	return filepath.Join(home, "Downloads", "NextShell")
}

// SetDownloadDir overrides the local directory file_transfer writes into ("" restores the default).
func (g *Gateway) SetDownloadDir(dir string) { g.mu.Lock(); g.downloadDir = dir; g.mu.Unlock() }

// SetMaxDownload sets file_transfer's size cap per file (<= 0 restores 1 GiB).
func (g *Gateway) SetMaxDownload(n int64) { g.mu.Lock(); g.maxDownload = n; g.mu.Unlock() }

func (g *Gateway) downloadRoot() string {
	g.mu.Lock()
	dir := g.downloadDir
	g.mu.Unlock()
	if dir == "" {
		if fb, ok := g.backend.(FileBackend); ok {
			dir = fb.AgentDownloadDir()
		}
	}
	if dir == "" {
		dir = DefaultDownloadDir()
	}
	return dir
}

func (g *Gateway) downloadCap() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.maxDownload > 0 {
		return g.maxDownload
	}
	return DefaultMaxDownload
}

// fileErr maps an SFTP or local file error to a tool error.
func fileErr(e error) Result {
	var coded *CodedError
	switch {
	case errors.As(e, &coded):
		return failErr(e)
	case errors.Is(e, fs.ErrNotExist):
		return fail("not_found", e.Error())
	case errors.Is(e, fs.ErrPermission):
		return fail("forbidden", e.Error())
	}
	return failErr(e)
}

func (g *Gateway) withSFTP(ctx context.Context, target string, fn func(*sftpfs.Client) error) error {
	fb, ok := g.backend.(FileBackend)
	if !ok {
		return Coded("unavailable", errors.New("file access is not available in this build"))
	}
	return fb.SFTP(ctx, target, fn)
}

// fileVerdict judges a file_transfer download before it runs: a credential file, named directly or
// reached through a link, is Sensitive. ctx bounds the lookup of where the path leads.
func (g *Gateway) fileVerdict(ctx context.Context, a Arguments) (Verdict, error) {
	var v Verdict
	paths := []string{a.Path}
	e := g.withSFTP(ctx, a.Target, func(c *sftpfs.Client) error {
		if p, _, e := c.Resolve(a.Path); e == nil {
			paths = append(paths, p)
		}
		if p, e := c.RealPath(a.Path); e == nil {
			paths = append(paths, p)
		}
		return nil
	})
	if e != nil {
		return v, e
	}
	if slices.ContainsFunc(paths, sensitivePath) {
		v.sense("reads a credential file")
	}
	return v, nil
}

// checkLocalName validates file_transfer's localName: a relative path that stays inside the download directory
// (written by a download, read by an upload).
func checkLocalName(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, 0) {
		return "", errors.New("localName is empty")
	}
	slash := strings.ReplaceAll(name, `\`, "/")
	if filepath.IsAbs(name) || strings.HasPrefix(slash, "/") || filepath.VolumeName(name) != "" {
		return "", errors.New("localName must be relative to the download directory")
	}
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", errors.New("localName must not contain ..")
		}
	}
	clean := path.Clean(slash)
	if clean == "." || !fs.ValidPath(clean) {
		return "", errors.New("localName is not a valid relative file name")
	}
	return filepath.FromSlash(clean), nil
}

// runFile executes file_transfer (download or upload).
func (g *Gateway) runFile(ctx context.Context, a Arguments) Result {
	var res Result
	e := g.withSFTP(ctx, a.Target, func(c *sftpfs.Client) error {
		if a.Direction == "upload" {
			res = g.fileUpload(ctx, c, a)
		} else {
			res = g.fileDownload(ctx, c, a)
		}
		return nil
	})
	if e != nil {
		return fileErr(e)
	}
	return res
}

// localTarget makes the directories for name inside root and returns the file's path, refusing any
// link on the way that could lead out of root.
func localTarget(root, name string) (string, error) {
	if root == "" {
		return "", errors.New("no download directory")
	}
	if e := os.MkdirAll(root, 0o755); e != nil {
		return "", e
	}
	dir := root
	parts := strings.Split(name, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		v, e := os.Lstat(dir)
		switch {
		case errors.Is(e, fs.ErrNotExist):
			if e = os.Mkdir(dir, 0o755); e != nil {
				return "", e
			}
		case e != nil:
			return "", e
		case v.Mode()&os.ModeSymlink != 0 || !v.IsDir():
			return "", Coded("forbidden", errors.New("localName passes through a link or file inside the download directory"))
		}
	}
	local := filepath.Join(dir, parts[len(parts)-1])
	if v, e := os.Lstat(local); e == nil && (v.Mode()&os.ModeSymlink != 0 || !v.Mode().IsRegular()) {
		return "", Coded("forbidden", errors.New("localName names a link or directory"))
	}
	realRoot, e := filepath.EvalSymlinks(root)
	if e != nil {
		return "", e
	}
	realDir, e := filepath.EvalSymlinks(dir)
	if e != nil {
		return "", e
	}
	if rel, e := filepath.Rel(realRoot, realDir); e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", Coded("forbidden", errors.New("localName leads out of the download directory"))
	}
	return local, nil
}

func (g *Gateway) fileDownload(ctx context.Context, c *sftpfs.Client, a Arguments) Result {
	name, e := checkLocalName(a.LocalName)
	if e != nil {
		return fail("invalid_argument", e.Error())
	}
	p, v, e := c.Resolve(a.Path)
	if e != nil {
		return fileErr(e)
	}
	if sensitivePath(p) && !a.AllowSensitive {
		return fail("consent_required", "reads a credential file")
	}
	if !v.Mode().IsRegular() {
		return fail("invalid_argument", "download source must be a regular file")
	}
	limit := g.downloadCap()
	if v.Size() > limit {
		return fail("invalid_argument", "file is larger than the download limit")
	}
	local, e := localTarget(g.downloadRoot(), name)
	if e != nil {
		return fileErr(e)
	}
	if _, e := os.Lstat(local); e == nil && !a.Overwrite {
		return fail("invalid_argument", "local file exists; pass overwrite: true to replace it")
	}
	src, e := c.Open(p)
	if e != nil {
		return fileErr(e)
	}
	defer src.Close()
	temp, e := os.CreateTemp(filepath.Dir(local), ".nextshell-*.part")
	if e != nil {
		return fileErr(e)
	}
	tmp := temp.Name()
	defer os.Remove(tmp)
	h := sha256.New()
	n, e := io.CopyBuffer(io.MultiWriter(temp, h), io.LimitReader(&sftpfs.CtxReader{Ctx: ctx, R: src}, limit+1), make([]byte, 128<<10))
	if e2 := temp.Close(); e == nil {
		e = e2
	}
	if e == nil {
		e = ctx.Err()
	}
	if e != nil {
		return fileErr(e)
	}
	if n > limit {
		return fail("invalid_argument", "file grew past the download limit")
	}
	if a.Overwrite {
		e = os.Rename(tmp, local)
	} else {
		e = sftpfs.Publish(tmp, local)
	}
	if e != nil {
		return fileErr(e)
	}
	return ok(map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "localPath": local, "bytes": n, "sha256": hex.EncodeToString(h.Sum(nil))})
}

// uploadVerdict judges a file_transfer upload before it runs: where it writes, named directly or reached
// through a link, goes through exec's write rules (checkWrite: system directories and SSH/sudo access files
// are a manual approval, /etc/passwd and devices are refused), and a credential file is Sensitive.
func (g *Gateway) uploadVerdict(ctx context.Context, a Arguments) (Verdict, error) {
	var v Verdict
	paths := []string{a.Path}
	e := g.withSFTP(ctx, a.Target, func(c *sftpfs.Client) error {
		paths = append(paths, uploadPaths(c, a.Path)...)
		return nil
	})
	if e != nil {
		return v, e
	}
	judgeUpload(paths, &v)
	return v, nil
}

// uploadPaths lists the absolute places a write to p lands: where its links lead and the server's own
// reading of that, or of its folder for a file that does not exist yet.
func uploadPaths(c *sftpfs.Client, p string) []string {
	var out []string
	if r, _, e := follow(c, p); e == nil {
		out = append(out, r)
		if real, e := c.RealPath(r); e == nil {
			out = append(out, real)
		} else if real, e := c.RealPath(path.Dir(r)); e == nil {
			out = append(out, path.Join(real, path.Base(r)))
		}
	}
	return out
}

// follow is Resolve that also follows a link to a file that does not exist yet: it returns where a write
// to p lands and what is there now (nil when nothing is).
func follow(c *sftpfs.Client, p string) (string, os.FileInfo, error) {
	for range 16 {
		v, e := c.Lstat(p)
		if errors.Is(e, fs.ErrNotExist) {
			return p, nil, nil
		}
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

func judgeUpload(paths []string, v *Verdict) {
	for _, p := range paths {
		checkWrite(path.Clean(p), v)
		if sensitivePath(p) {
			v.sense("writes a credential file")
		}
	}
}

// localSource opens name inside root for reading, refusing any link or non-directory on the way and a
// final component that is not a regular file, so that an upload cannot read outside root.
func localSource(root, name string) (*os.File, os.FileInfo, error) {
	if root == "" {
		return nil, nil, errors.New("no download directory")
	}
	dir := root
	parts := strings.Split(name, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		v, e := os.Lstat(dir)
		if e != nil {
			return nil, nil, e
		}
		if v.Mode()&os.ModeSymlink != 0 || !v.IsDir() {
			return nil, nil, Coded("forbidden", errors.New("localName passes through a link or file inside the download directory"))
		}
	}
	local := filepath.Join(dir, parts[len(parts)-1])
	before, e := os.Lstat(local)
	if e != nil {
		return nil, nil, e
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, nil, Coded("forbidden", errors.New("localName names a link or something other than a regular file"))
	}
	realRoot, e := filepath.EvalSymlinks(root)
	if e != nil {
		return nil, nil, e
	}
	realDir, e := filepath.EvalSymlinks(dir)
	if e != nil {
		return nil, nil, e
	}
	if rel, e := filepath.Rel(realRoot, realDir); e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, Coded("forbidden", errors.New("localName leads out of the download directory"))
	}
	f, e := os.Open(local)
	if e != nil {
		return nil, nil, e
	}
	// The name may have been swapped for a link between the checks and the open: what was opened must be
	// what was checked.
	after, e := f.Stat()
	if e != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, nil, Coded("forbidden", errors.New("localName changed while it was opened"))
	}
	return f, after, nil
}

// capReader fails once more than max bytes were read, so an upload of a file that grows is never published.
type capReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (c *capReader) Read(p []byte) (int, error) {
	n, e := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		return n, Coded("invalid_argument", errors.New("file grew past the transfer limit"))
	}
	return n, e
}

func (g *Gateway) fileUpload(ctx context.Context, c *sftpfs.Client, a Arguments) Result {
	name, e := checkLocalName(a.LocalName)
	if e != nil {
		return fail("invalid_argument", e.Error())
	}
	// Judge where the write lands now: a link may have been changed since the call was judged.
	var v Verdict
	judgeUpload(append([]string{a.Path}, uploadPaths(c, a.Path)...), &v)
	if v.Forbidden {
		return blocked(v)
	}
	if v.Sensitive && !a.AllowSensitive {
		return fail("consent_required", strings.Join(v.Why, "; "))
	}
	src, info, e := localSource(g.downloadRoot(), name)
	if e != nil {
		return fileErr(e)
	}
	defer src.Close()
	limit := g.downloadCap()
	if info.Size() > limit {
		return fail("invalid_argument", "file is larger than the transfer limit")
	}
	// Write to where a link leads, leaving the link a link.
	p, old, e := follow(c, a.Path)
	exists := old != nil
	switch {
	case e != nil:
		return fileErr(e)
	case !exists:
	case !old.Mode().IsRegular():
		return fail("invalid_argument", "remote destination is not a regular file")
	case !a.Overwrite:
		return fail("invalid_argument", "remote file exists; pass overwrite: true to replace it")
	}
	mode := info.Mode()
	if exists {
		mode = old.Mode() // a replaced file keeps its permissions
	}
	h := sha256.New()
	r := &capReader{r: io.TeeReader(src, h), max: limit}
	if e := c.UploadReader(ctx, r, p, exists, mode, nil); e != nil {
		return fileErr(e)
	}
	d := map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "localPath": src.Name(), "bytes": r.n, "sha256": hex.EncodeToString(h.Sum(nil)), "overwritten": exists}
	return ok(d)
}
