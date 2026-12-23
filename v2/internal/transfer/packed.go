package transfer

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"nextshell.dev/v2/internal/sftpfs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// Pack emits a portable tar.gz tree, skipping links and special files rather than following them.
func Pack(ctx context.Context, local string, w io.Writer) error {
	info, e := os.Lstat(local)
	if e != nil {
		return e
	}
	if !info.IsDir() {
		return errors.New("packed upload source must be a directory")
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	walkErr := filepath.Walk(local, func(p string, info os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return nil
		}
		rel, e := filepath.Rel(local, p)
		if e != nil {
			return e
		}
		if rel == "." {
			return nil
		}
		h, e := tar.FileInfoHeader(info, "")
		if e != nil {
			return e
		}
		h.Name = filepath.ToSlash(rel)
		if e = tw.WriteHeader(h); e != nil {
			return e
		}
		if info.IsDir() {
			return nil
		}
		f, e := os.Open(p)
		if e != nil {
			return e
		}
		defer f.Close()
		return sftpfs.Copy(ctx, tw, f, nil)
	})
	ce := tw.Close()
	return cmp.Or(walkErr, ce, gz.Close())
}

// Extract writes only into a NEW staging directory: callers atomically rename it into place.
// Symbolic links and special files are skipped, as in a file by file download; a hard link is an error, since
// skipping it would lose a file.
func Extract(ctx context.Context, r io.Reader, destination string, maxBytes int64) error {
	gz, e := gzip.NewReader(r)
	if e != nil {
		return e
	}
	defer gz.Close()
	if maxBytes < 0 || maxBytes > 1<<50 {
		return errors.New("invalid extraction limit")
	}
	budget := &io.LimitedReader{R: gz, N: maxBytes + (64 << 20) + 1}
	tr := tar.NewReader(budget)
	entries := 0
	var total int64
	for {
		h, e := tr.Next()
		if e == io.EOF {
			if e = sftpfs.Copy(ctx, io.Discard, budget, nil); e != nil {
				return e
			}
			if budget.N == 0 {
				return errors.New("archive metadata exceeds limit")
			}
			return nil
		}
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		entries++
		if entries > 100000 || budget.N == 0 {
			return errors.New("archive entry/metadata limit exceeded")
		}
		name := path.Clean(h.Name)
		if name == "." && h.Typeflag == tar.TypeDir {
			continue
		}
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || strings.IndexByte(name, 0) >= 0 {
			return errors.New("unsafe archive path")
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if !strings.HasPrefix(target, filepath.Clean(destination)+string(filepath.Separator)) {
			return errors.New("archive path escapes destination")
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if e = os.MkdirAll(target, 0700); e != nil {
				return e
			}
		case tar.TypeReg, tar.TypeRegA:
			if h.Size < 0 || h.Size > maxBytes-total {
				return errors.New("archive expanded size exceeds limit")
			}
			total += h.Size
			if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
				return e
			}
			f, e := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if e != nil {
				return e
			}
			e = sftpfs.Copy(ctx, f, io.LimitReader(tr, h.Size), nil)
			if e = cmp.Or(e, f.Close()); e != nil {
				return e
			}
		case tar.TypeSymlink, tar.TypeFifo, tar.TypeChar, tar.TypeBlock:
		default:
			return fmt.Errorf("unsupported archive entry type %d (hard links are refused)", h.Typeflag)
		}
	}
}

type Runner interface {
	Run(context.Context, string, io.Reader, io.Writer, io.Writer) error
}

func UploadPacked(ctx context.Context, runner Runner, local, remoteDestination string, progress func(int64)) error {
	if e := sftpfs.CheckPath(remoteDestination); e != nil {
		return e
	}
	if path.Clean(remoteDestination) == "/" || path.Clean(remoteDestination) == "." {
		return errors.New("packed destination must be a new directory")
	} // never merge/overwrite an existing tree
	parent, _ := path.Split(path.Clean(remoteDestination))
	staging := path.Join(parent, ".nextshell-pack-"+uuid.NewString())
	cleanup := "rm -rf -- " + Quote(staging)
	exists := " || { echo 'file exists' >&2; false; }; }"
	command := "{ test ! -e " + Quote(remoteDestination) + exists + " && test ! -e " + Quote(staging) + " && mkdir -- " + Quote(staging) + " && { trap " + Quote(cleanup) + " EXIT; tar -xzf - -C " + Quote(staging) + " && mv -T -n -- " + Quote(staging) + " " + Quote(remoteDestination) + " && { test ! -e " + Quote(staging) + exists + "; }"
	pr, pw := io.Pipe()
	packErr := make(chan error, 1)
	go func() { e := Pack(ctx, local, pw); pw.CloseWithError(e); packErr <- e }()
	var stderr stderrTail
	e := runner.Run(ctx, command, &sftpfs.CtxReader{Ctx: ctx, R: pr, Progress: progress}, io.Discard, &stderr)
	e = stderr.wrap(e)
	pr.CloseWithError(e)
	if ctx.Err() != nil {
		// A cancelled Run kills the remote shell, so its EXIT trap never removes the staging directory.
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		runner.Run(clean, cleanup, nil, io.Discard, io.Discard)
		stop()
	}
	pe := <-packErr
	return cmp.Or(e, pe)
}
func DownloadPacked(ctx context.Context, runner Runner, remote, local string, progress func(int64)) error {
	if e := sftpfs.CheckPath(remote); e != nil {
		return e
	}
	if e := sftpfs.LocalFree(local); e != nil {
		return e
	}
	stage, e := os.MkdirTemp(filepath.Dir(local), ".nextshell-unpack-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	// GNU tar needs --hard-dereference to send a hard-linked file each time it occurs, and its exit status 1
	// means only that a file (a log, say) changed while it was read. BusyBox has neither: there 1 is any error.
	args := "-czf - -C " + Quote(remote) + " -- ."
	command := "if tar --hard-dereference --version >/dev/null 2>&1; then tar --hard-dereference " + args + "; r=$?; test $r -eq 1 || exit $r; else tar " + args + "; fi"
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var stderr stderrTail
		e := stderr.wrap(runner.Run(ctx, command, nil, &sftpfs.CtxWriter{Ctx: ctx, W: pw, Progress: progress}, &stderr))
		pw.CloseWithError(e)
		done <- e
	}()
	e = Extract(ctx, pr, stage, 10<<30)
	pr.CloseWithError(e)
	remoteErr := <-done
	if e != nil {
		return e
	}
	if remoteErr != nil {
		return remoteErr
	}
	if e = os.Rename(stage, local); e != nil { // maybe something came there meanwhile
		return cmp.Or(sftpfs.LocalFree(local), e)
	}
	return nil
}

// stderrTail keeps the end of a remote command's stderr so a failure says why: "Process exited with
// status 1" alone cannot tell the user that, say, the remote mv has no -T.
type stderrTail struct{ b []byte }

func (w *stderrTail) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if len(w.b) > 1024 {
		w.b = w.b[len(w.b)-1024:]
	}
	return len(p), nil
}
func (w *stderrTail) wrap(e error) error {
	if msg := strings.TrimSpace(string(w.b)); e != nil && msg != "" {
		return fmt.Errorf("%w: %s", e, msg)
	}
	return e
}
