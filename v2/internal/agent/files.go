package agent

import (
	"bufio"
	"bytes"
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
	"unicode/utf8"

	"nextshell.dev/v2/internal/sftpfs"
)

// FileBackend is the optional part of a Backend that serves the file_* tools over the session's own
// SSH connection. A Backend without it answers those tools with `unavailable`.
type FileBackend interface {
	// SFTP runs fn with an SFTP client on the connection of the live session id.
	SFTP(ctx context.Context, session string, fn func(*sftpfs.Client) error) error
	// AgentDownloadDir is the local directory file_transfer writes into; "" means DefaultDownloadDir.
	AgentDownloadDir() string
}

// File tool limits.
const (
	fileReadMaxBytes   = 256 << 10 // content returned by one file_read
	fileReadMaxLines   = 5000
	fileReadDefLines   = 200
	fileHashMaxBytes   = 16 << 20 // file_read hashes (and holds) only files up to this size
	fileTailWindow     = 1 << 20  // a tail of a larger file looks at its last MiB
	fileListMax        = 1000
	fileListDef        = 200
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

var fileTools = map[string]bool{"file_stat": true, "file_list": true, "file_read": true, "file_transfer": true}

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

// fileVerdict judges a file_read or file_transfer before it runs: a credential file, named directly or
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

// checkLocalName validates file_transfer's localName: a relative path that stays inside the download directory.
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

func modeType(m os.FileMode) string {
	switch {
	case m.IsDir():
		return "dir"
	case m&os.ModeSymlink != 0:
		return "symlink"
	case m.IsRegular():
		return "file"
	}
	return "other"
}

// runFile executes file_stat, file_list, file_read and file_transfer.
func (g *Gateway) runFile(ctx context.Context, tool string, a Arguments) Result {
	var res Result
	e := g.withSFTP(ctx, a.Target, func(c *sftpfs.Client) error {
		switch tool {
		case "file_stat":
			res = g.fileStat(c, a)
		case "file_list":
			res = g.fileList(c, a)
		case "file_read":
			res = g.fileRead(ctx, c, a)
		case "file_transfer":
			res = g.fileDownload(ctx, c, a)
		}
		return nil
	})
	if e != nil {
		return fileErr(e)
	}
	return res
}

func (g *Gateway) fileStat(c *sftpfs.Client, a Arguments) Result {
	v, e := c.Lstat(a.Path)
	if e != nil {
		return fileErr(e)
	}
	d := map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "type": modeType(v.Mode()), "size": v.Size(), "mode": sftpfs.UnixMode(v.Mode()),
		"mtime": v.ModTime().UTC().Format(time.RFC3339), "isDir": v.IsDir(), "isLink": v.Mode()&os.ModeSymlink != 0}
	if v.Mode()&os.ModeSymlink != 0 {
		if to, e := c.ReadLink(a.Path); e == nil {
			d["linkTarget"] = Redact(to)
		}
		if t, e := c.Stat(a.Path); e == nil {
			d["isDir"], d["size"], d["targetType"] = t.IsDir(), t.Size(), modeType(t.Mode())
		} else {
			d["broken"] = true
		}
	}
	return ok(d)
}

func (g *Gateway) fileList(c *sftpfs.Client, a Arguments) Result {
	dir, v, e := c.Resolve(a.Path)
	if e != nil {
		return fileErr(e)
	}
	if !v.IsDir() {
		return fail("invalid_argument", "not a directory")
	}
	entries, e := c.List(dir)
	if e != nil {
		return fileErr(e)
	}
	slices.SortFunc(entries, func(x, y sftpfs.Entry) int { return strings.Compare(x.Name, y.Name) })
	limit := clamp(a.Limit, 1, fileListMax, fileListDef)
	out := []map[string]any{}
	for i, en := range entries {
		if i < a.Offset || len(out) >= limit {
			continue
		}
		typ := "file"
		switch {
		case en.Symlink:
			typ = "symlink"
		case en.Directory:
			typ = "dir"
		case !strings.HasPrefix(en.Mode, "-"):
			typ = "other"
		}
		item := map[string]any{"name": Redact(en.Name), "type": typ, "size": en.Size, "mode": en.Mode, "mtime": en.Modified.UTC().Format(time.RFC3339)}
		if en.Symlink {
			item["isDir"], item["broken"] = en.Directory, en.Broken
		}
		out = append(out, item)
	}
	return ok(map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "entries": out, "total": len(entries), "offset": a.Offset, "limit": limit,
		"truncated": a.Offset+len(out) < len(entries)})
}

// cutBytes keeps at most n bytes of s, ending at a character boundary.
func cutBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}

func (g *Gateway) fileRead(ctx context.Context, c *sftpfs.Client, a Arguments) Result {
	if a.Tail > 0 && (a.Offset > 0 || a.Limit > 0) {
		return fail("invalid_argument", "pass either tail, or offset and limit")
	}
	p, v, e := c.Resolve(a.Path)
	if e != nil {
		return fileErr(e)
	}
	// The link may have been changed since the call was judged: judge where it leads now.
	if sensitivePath(p) && !a.AllowSensitive {
		return fail("consent_required", "reads a credential file")
	}
	if v.IsDir() {
		return fail("invalid_argument", "is a directory; use file_list")
	}
	if !v.Mode().IsRegular() {
		return fail("invalid_argument", "not a regular file")
	}
	f, e := c.Open(p)
	if e != nil {
		return fileErr(e)
	}
	defer f.Close()
	size := v.Size()
	data := map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "totalBytes": size, "mtime": v.ModTime().UTC().Format(time.RFC3339)}
	var lines []string
	truncated := false
	limit := clamp(a.Limit, 1, fileReadMaxLines, fileReadDefLines)
	r := &sftpfs.CtxReader{Ctx: ctx, R: f}
	if size <= fileHashMaxBytes {
		whole, e := io.ReadAll(io.LimitReader(r, fileHashMaxBytes+1))
		if e != nil {
			return fileErr(e)
		}
		sum := sha256.Sum256(whole)
		data["sha256"] = hex.EncodeToString(sum[:])
		data["totalBytes"] = len(whole)
		if bytes.IndexByte(whole, 0) >= 0 {
			data["binary"], data["content"], data["truncated"] = true, "", len(whole) > 0
			return ok(data)
		}
		all := strings.Split(strings.TrimSuffix(string(whole), "\n"), "\n")
		if len(whole) == 0 {
			all = nil
		}
		data["totalLines"] = len(all)
		if a.Tail > 0 {
			start := max(0, len(all)-min(a.Tail, fileReadMaxLines))
			lines, truncated = all[start:], start > 0
			data["startLine"] = start + 1
		} else {
			start := min(a.Offset, len(all))
			end := min(start+limit, len(all))
			lines, truncated = all[start:end], start > 0 || end < len(all)
			data["startLine"] = start + 1
		}
	} else {
		data["sha256Skipped"] = "file larger than 16 MiB: not hashed"
		if a.Tail > 0 {
			if _, e := f.Seek(size-fileTailWindow, io.SeekStart); e != nil {
				return fileErr(e)
			}
			window, e := io.ReadAll(io.LimitReader(r, fileTailWindow))
			if e != nil {
				return fileErr(e)
			}
			all := strings.Split(strings.TrimSuffix(string(window), "\n"), "\n")
			if len(all) > 1 {
				all = all[1:] // the first line is cut by the window
			}
			lines = all[max(0, len(all)-min(a.Tail, fileReadMaxLines)):]
			truncated = true
		} else {
			sc := bufio.NewScanner(r)
			sc.Buffer(make([]byte, 64<<10), fileReadMaxBytes)
			n := 0
			for sc.Scan() {
				if n >= a.Offset {
					if len(lines) >= limit {
						break
					}
					lines = append(lines, sc.Text())
				}
				n++
			}
			if e := sc.Err(); e != nil && !errors.Is(e, bufio.ErrTooLong) {
				return fileErr(e)
			}
			truncated = true
			data["startLine"] = a.Offset + 1
		}
	}
	content, cut := cutBytes(strings.Join(lines, "\n"), fileReadMaxBytes)
	content = Redact(strings.ToValidUTF8(content, "\uFFFD"))
	data["content"], data["truncated"], data["lines"] = content, truncated || cut, len(lines)
	return ok(data)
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
	if a.Direction != "download" {
		return fail("invalid_argument", "only direction download is supported")
	}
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
		e = os.Link(tmp, local)
	}
	if e != nil {
		return fileErr(e)
	}
	return ok(map[string]any{"sessionId": a.Target, "path": Redact(a.Path), "localPath": local, "bytes": n, "sha256": hex.EncodeToString(h.Sum(nil))})
}
