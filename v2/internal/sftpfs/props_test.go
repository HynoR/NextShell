package sftpfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// inflight follows the SFTP packets between a client and a server and records how many READ and WRITE
// requests were outstanding at once: one per round trip means a transfer waits a round trip per chunk.
type inflight struct {
	mu                 sync.Mutex
	open               map[uint32]byte
	maxRead, maxWrite  int
	toServer, toClient []byte
	last               time.Time // when the client last sent a packet
}

const (
	fxpRead   = 5
	fxpWrite  = 6
	fxpStatus = 101
	fxpData   = 103
)

// packets cuts whole packets off buf and hands each (type, id) to f.
func packets(buf *[]byte, p []byte, f func(typ byte, id uint32)) {
	*buf = append(*buf, p...)
	for len(*buf) >= 4 {
		n := int(binary.BigEndian.Uint32(*buf))
		if len(*buf) < 4+n {
			return
		}
		pkt := (*buf)[4 : 4+n]
		if len(pkt) >= 5 {
			f(pkt[0], binary.BigEndian.Uint32(pkt[1:5]))
		}
		*buf = (*buf)[4+n:]
	}
}

func (c *inflight) sent(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = time.Now()
	packets(&c.toServer, p, func(typ byte, id uint32) {
		if typ == fxpRead || typ == fxpWrite {
			c.open[id] = typ
		}
	})
	r, w := 0, 0
	for _, t := range c.open {
		if t == fxpRead {
			r++
		} else {
			w++
		}
	}
	c.maxRead, c.maxWrite = max(c.maxRead, r), max(c.maxWrite, w)
}

func (c *inflight) received(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	packets(&c.toClient, p, func(typ byte, id uint32) {
		if typ == fxpStatus || typ == fxpData {
			delete(c.open, id)
		}
	})
}

func (c *inflight) reset() { c.mu.Lock(); c.maxRead, c.maxWrite = 0, 0; c.mu.Unlock() }

type countingWriter struct {
	w io.WriteCloser
	c *inflight
}

func (w countingWriter) Write(p []byte) (int, error) { w.c.sent(p); return w.w.Write(p) }
func (w countingWriter) Close() error                { return w.w.Close() }

type countingReader struct {
	r io.Reader
	c *inflight
}

func (r countingReader) Read(p []byte) (int, error) {
	n, e := r.r.Read(p)
	r.c.received(p[:n])
	return n, e
}

type pipeConn struct {
	io.Reader
	io.WriteCloser
}

// gate holds the server's replies to READ and WRITE requests back until several are outstanding, or the
// client has sent nothing for a moment (it is waiting for a reply): a link with latency, in a box, without
// which an in-process server answers each request before the client can send the next.
type gate struct {
	w io.WriteCloser
	c *inflight
}

func (g gate) Write(p []byte) (int, error) {
	for {
		g.c.mu.Lock()
		n, idle := len(g.c.open), time.Since(g.c.last)
		g.c.mu.Unlock()
		if n == 0 || n >= 16 || idle > 3*time.Millisecond {
			break
		}
		time.Sleep(100 * time.Microsecond)
	}
	return g.w.Write(p)
}
func (g gate) Close() error { return g.w.Close() }

// pipeClient is an sftpfs Client on an in-process pkg/sftp server rooted at a temporary directory, with the
// packets between them counted. It returns the directory as a local path; remoteDir gives the same directory
// as the server's slash path.
func pipeClient(t *testing.T) (*Client, string, *inflight) {
	t.Helper()
	root := t.TempDir()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	count := &inflight{open: map[uint32]byte{}}
	server, e := sftp.NewServer(pipeConn{c2sR, gate{s2cW, count}}, sftp.WithServerWorkingDirectory(root))
	if e != nil {
		t.Fatal(e)
	}
	go server.Serve()
	raw, e := sftp.NewClientPipe(countingReader{s2cR, count}, countingWriter{c2sW, count})
	if e != nil {
		t.Fatal(e)
	}
	// The pipes go first: the client's Close waits for its reader, which only a closed pipe ends.
	t.Cleanup(func() { s2cW.Close(); c2sR.Close(); raw.Close(); server.Close() })
	return &Client{raw}, root, count
}

// remoteDir is the SFTP path of the local directory dir on the in-process server: a slash path, which on
// Windows is the drive path with a leading slash ("/C:/Users/..."), the form pkg/sftp's server maps back to
// "C:\Users\...". A Windows path given as is would be relative and joined onto the server's own directory.
func remoteDir(dir string) string { return path.Join("/", filepath.ToSlash(dir)) }

// Fix cb50fdd. Property: an upload and a download of any file larger than a few chunks keep many requests
// in flight (the loop it replaced kept one WRITE, or four READs, per round trip), reproduce the bytes
// exactly, and report progress that never goes back and ends at the size.
func TestPropTransfersArePipelined(t *testing.T) {
	c, root, count := pipeClient(t)
	r := propRand()
	for i := range 6 {
		size := 512<<10 + r.IntN(2<<20)
		data := make([]byte, size)
		for j := range data {
			data[j] = byte(r.IntN(256))
		}
		var last int64
		progress := func(n int64) {
			if n < last {
				t.Fatalf("progress went back %d -> %d", last, n)
			}
			last = n
		}
		remote := path.Join(remoteDir(root), fmt.Sprintf("f%d", i))
		count.reset()
		if e := c.UploadReader(context.Background(), bytes.NewReader(data), remote, false, 0o640, progress); e != nil {
			t.Fatal(e)
		}
		if last != int64(size) || count.maxWrite < 8 {
			t.Fatalf("upload of %d bytes: progress %d, at most %d writes in flight", size, last, count.maxWrite)
		}
		got, _ := os.ReadFile(filepath.Join(root, fmt.Sprintf("f%d", i)))
		if !bytes.Equal(got, data) {
			t.Fatal("upload corrupted the file")
		}
		local := filepath.Join(t.TempDir(), "back")
		last = 0
		count.reset()
		if e := c.Download(context.Background(), remote, local, false, progress); e != nil {
			t.Fatal(e)
		}
		if last != int64(size) || count.maxRead < 8 {
			t.Fatalf("download of %d bytes: progress %d, at most %d reads in flight", size, last, count.maxRead)
		}
		if got, _ = os.ReadFile(local); !bytes.Equal(got, data) {
			t.Fatal("download corrupted the file")
		}
	}
}

// Invariant (UploadReader's contract, the explicit overwrite of f762969 included), model-based: under any
// sequence of uploads with and without overwrite and cancelled uploads, the remote file is always exactly
// the last upload that succeeded, an upload without overwrite onto an existing file fails and leaves it, a
// cancelled one leaves it, and no temporary file is left beside it.
func TestPropUploadModel(t *testing.T) {
	c, root, _ := pipeClient(t)
	r := propRand()
	remote := path.Join(remoteDir(root), "target")
	var want []byte
	exists := false
	for i := range 150 {
		data := make([]byte, r.IntN(200<<10))
		for j := range data {
			data[j] = byte(r.IntN(256))
		}
		overwrite := r.IntN(2) == 0
		ctx, cancel := context.WithCancel(context.Background())
		cancelled := r.IntN(5) == 0
		var src io.Reader = bytes.NewReader(data)
		if cancelled {
			if r.IntN(2) == 0 {
				cancel() // before the upload starts
			} else {
				src = &cancellingReader{r: src, after: r.IntN(len(data) + 1), cancel: cancel} // part way
			}
		}
		e := c.UploadReader(ctx, src, remote, overwrite, 0o600, nil)
		cancel()
		switch {
		case cancelled:
			if e == nil {
				t.Fatalf("op %d: cancelled upload succeeded", i)
			}
		case exists && !overwrite:
			if e == nil {
				t.Fatalf("op %d: upload replaced an existing file without overwrite", i)
			}
		default:
			if e != nil {
				t.Fatalf("op %d: %v", i, e)
			}
			want, exists = data, true
		}
		got, err := os.ReadFile(filepath.Join(root, "target"))
		if exists != (err == nil) || exists && !bytes.Equal(got, want) {
			t.Fatalf("op %d: remote holds %d bytes (err %v), want %d", i, len(got), err, len(want))
		}
		entries, _ := os.ReadDir(root)
		if len(entries) > 1 {
			t.Fatalf("op %d: left beside the file: %v", i, entries)
		}
	}
}

// cancellingReader cancels its context once after bytes have been read from it, then reads on.
type cancellingReader struct {
	r      io.Reader
	after  int
	n      int
	cancel context.CancelFunc
}

func (c *cancellingReader) Read(p []byte) (int, error) {
	n, e := c.r.Read(p)
	if c.n += n; c.n >= c.after {
		c.cancel()
	}
	return n, e
}

// Fix f762969 (staging). Property: CopyTree of any tree, read-only folders included, either publishes an
// exact copy (contents and folder modes) or, when it fails part way (a link or a special file somewhere,
// or cancellation), leaves the target folder exactly as it was: no staging directory, nothing partial.
func TestPropCopyTreeLeavesNoStaging(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder modes")
	}
	c, root := client(t)
	r := propRand()
	for i := range 25 {
		src := filepath.Join(root, fmt.Sprintf("src%d", i))
		os.Mkdir(src, 0o700)
		var dirs, readonly []string
		dirs = append(dirs, src)
		failing := false
		for range 3 + r.IntN(12) {
			parent := dirs[r.IntN(len(dirs))]
			name := filepath.Join(parent, []string{"a", "b", "m", "z", "中"}[r.IntN(5)]+fmt.Sprint(r.IntN(9)))
			if _, e := os.Lstat(name); e == nil {
				continue
			}
			switch k := r.IntN(10); {
			case k < 3:
				os.Mkdir(name, 0o700)
				dirs = append(dirs, name)
			case k == 3 && r.IntN(2) == 0:
				os.Symlink("elsewhere", name)
				failing = true
			default:
				os.WriteFile(name, []byte(strings.Repeat("x", r.IntN(3000))), 0o640)
			}
		}
		for _, d := range dirs[1:] {
			if r.IntN(2) == 0 {
				readonly = append(readonly, d)
			}
		}
		for j := len(readonly) - 1; j >= 0; j-- {
			os.Chmod(readonly[j], 0o500)
		}
		target := filepath.Join(t.TempDir(), "t")
		os.Mkdir(target, 0o700)
		defer writable(src) // even after a failure: the temp dirs must stay removable
		defer writable(target)
		dest := filepath.Join(target, "copy")
		e := CopyTree(context.Background(), c, c, src, dest, true, nil)
		if failing != (e != nil) {
			t.Fatalf("case %d: link=%v but CopyTree said %v", i, failing, e)
		}
		entries, _ := os.ReadDir(target)
		if e != nil && len(entries) != 0 {
			t.Fatalf("case %d: failed copy left %v", i, entries)
		}
		if e == nil {
			if len(entries) != 1 {
				t.Fatalf("case %d: copy left %v", i, entries)
			}
			filepath.WalkDir(src, func(p string, d fs.DirEntry, _ error) error {
				rel, _ := filepath.Rel(src, p)
				q := filepath.Join(dest, rel)
				si, _ := os.Lstat(p)
				di, err := os.Lstat(q)
				if err != nil || si.Mode() != di.Mode() {
					t.Fatalf("case %d: %s: %v vs %v (%v)", i, rel, si.Mode(), di, err)
				}
				if !d.IsDir() {
					a, _ := os.ReadFile(p)
					b, _ := os.ReadFile(q)
					if !bytes.Equal(a, b) {
						t.Fatalf("case %d: %s differs", i, rel)
					}
				}
				return nil
			})
		}
	}
}

// writable makes every folder under base writable again.
func writable(base string) {
	filepath.WalkDir(base, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
}

// Invariant: UnixMode is ten characters, its type letter and permission letters read back as the mode's
// type, permission bits and setuid/setgid/sticky, for every mode.
func TestPropUnixModeReadsBack(t *testing.T) {
	r := propRand()
	types := []os.FileMode{0, os.ModeDir, os.ModeSymlink, os.ModeNamedPipe, os.ModeSocket, os.ModeDevice | os.ModeCharDevice, os.ModeDevice}
	letters := "-dlpscb"
	for range 20000 {
		ti := r.IntN(len(types))
		m := types[ti] | os.FileMode(r.IntN(0o1000))
		if r.IntN(2) == 0 {
			m |= os.ModeSetuid
		}
		if r.IntN(2) == 0 {
			m |= os.ModeSetgid
		}
		if r.IntN(2) == 0 {
			m |= os.ModeSticky
		}
		s := UnixMode(m)
		if len(s) != 10 || s[0] != letters[ti] {
			t.Fatalf("%v -> %q", m, s)
		}
		var perm os.FileMode
		for i, c := range s[1:] {
			bit := os.FileMode(1) << uint(8-i)
			switch c {
			case 'r', 'w', 'x', 's', 't':
				perm |= bit
			case '-', 'S', 'T':
			default:
				t.Fatalf("%q", s)
			}
		}
		suid := s[3] == 's' || s[3] == 'S'
		sgid := s[6] == 's' || s[6] == 'S'
		sticky := s[9] == 't' || s[9] == 'T'
		if perm != m.Perm() || suid != (m&os.ModeSetuid != 0) || sgid != (m&os.ModeSetgid != 0) || sticky != (m&os.ModeSticky != 0) {
			t.Fatalf("%v -> %q", m, s)
		}
	}
}

// Invariant: the deletion guard refuses every spelling of the root, the current folder and anything above
// it, and every path with a NUL or nothing but blanks.
func TestPropRefuseRootGuard(t *testing.T) {
	r := propRand()
	parts := []string{"/", ".", "..", "a", " ", "\x00", "//", "b/"}
	for range 50000 {
		var b strings.Builder
		for range r.IntN(7) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		p := b.String()
		bad := strings.ContainsRune(p, 0) || strings.TrimSpace(p) == "" || namesNothingBelow(p)
		if bad != (refuseRoot(p) != nil) {
			t.Fatalf("refuseRoot(%q) = %v", p, refuseRoot(p))
		}
	}
}

// namesNothingBelow walks p segment by segment (independently of path.Clean): it is true when p resolves to
// the root, the starting folder, or climbs above the starting folder at any point (a relative path that
// does so keeps a leading "..", which no later segment undoes).
func namesNothingBelow(p string) bool {
	abs := strings.HasPrefix(p, "/")
	depth, climbed := 0, false
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
		case "..":
			if depth > 0 {
				depth--
			} else if !abs {
				climbed = true
			}
		default:
			depth++
		}
	}
	return climbed || depth == 0
}

// Invariant: Copy delivers every byte of any reader to any writer, reports a final progress equal to the
// bytes written, and fails on a writer that reports a short write.
func TestPropCopyIsExact(t *testing.T) {
	r := propRand()
	for range 300 {
		data := make([]byte, r.IntN(400<<10))
		for i := range data {
			data[i] = byte(r.IntN(256))
		}
		var out bytes.Buffer
		var last int64
		if e := Copy(context.Background(), &out, io.LimitReader(bytes.NewReader(data), int64(len(data))), func(n int64) { last = n }); e != nil {
			t.Fatal(e)
		}
		if !bytes.Equal(out.Bytes(), data) || len(data) > 0 && last != int64(len(data)) {
			t.Fatal("copy differs")
		}
		if len(data) > 0 {
			if e := Copy(context.Background(), shortWriter{}, bytes.NewReader(data), nil); !errors.Is(e, io.ErrShortWrite) {
				t.Fatal("short write accepted", e)
			}
		}
	}
}
