package transfer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// chunkRunner fails its command after writing stderr in the given pieces.
type chunkRunner struct {
	chunks []string
	err    error
}

func (r chunkRunner) Run(_ context.Context, _ string, in io.Reader, _, stderr io.Writer) error {
	if in != nil {
		io.Copy(io.Discard, in)
	}
	for _, c := range r.chunks {
		io.WriteString(stderr, c)
	}
	return r.err
}

// Fix 9b666e4. Property: a failed packed transfer's error wraps the remote's error and ends with what the
// remote last wrote on stderr (its last KiB, trimmed), however the remote split its writes; with nothing
// on stderr the error is the remote's own.
func TestPropPackedErrorCarriesStderrTail(t *testing.T) {
	r := propRand()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600)
	alphabet := []string{"mv: unrecognized option: T", "\n", " ", "tar: ", "中文", "x", strings.Repeat("y", 300), "\t"}
	for i := range 300 {
		var chunks []string
		var all strings.Builder
		for range r.IntN(12) {
			c := alphabet[r.IntN(len(alphabet))]
			chunks = append(chunks, c)
			all.WriteString(c)
		}
		base := fmt.Errorf("Process exited with status %d", 1+r.IntN(255))
		tail := all.String()
		if len(tail) > 1024 {
			tail = tail[len(tail)-1024:]
		}
		tail = strings.TrimSpace(tail)
		var e error
		if i%2 == 0 {
			e = UploadPacked(context.Background(), chunkRunner{chunks, base}, dir, "/tmp/new", nil)
		} else {
			e = DownloadPacked(context.Background(), chunkRunner{chunks, base}, "/tmp/x", filepath.Join(t.TempDir(), "out"), nil)
		}
		if !errors.Is(e, base) {
			t.Fatalf("%v does not wrap %v", e, base)
		}
		if tail == "" && e.Error() != base.Error() || tail != "" && e.Error() != base.Error()+": "+tail {
			t.Fatalf("stderr %q: error %q", all.String(), e)
		}
	}
}

// cancelRunner blocks its first command until ctx ends (as a remote tar that is still reading does) and
// records every command with whether its context had ended when it was run.
type cancelRunner struct {
	mu       sync.Mutex
	commands []string
	ended    []bool
	started  chan struct{}
	finish   error // what the first command returns when it is not cancelled
	block    bool
}

func (r *cancelRunner) Run(ctx context.Context, command string, in io.Reader, _, _ io.Writer) error {
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.ended = append(r.ended, ctx.Err() != nil)
	first := len(r.commands) == 1
	r.mu.Unlock()
	if !first {
		return nil
	}
	if in != nil {
		go io.Copy(io.Discard, in)
	}
	close(r.started)
	if !r.block {
		return r.finish
	}
	<-ctx.Done()
	return ctx.Err()
}

var stagingPattern = regexp.MustCompile(`mkdir -- '([^']+)'`)

// Fix ba3e059 (transfer). Property: whenever a packed upload's context ends while the remote runs, the
// client itself removes the staging directory the remote created (a killed shell runs no EXIT trap), with
// a context that has not ended; when the remote finishes on its own (success or failure) the trap does it
// and the client runs nothing more.
func TestPropCancelledUploadRemovesStaging(t *testing.T) {
	r := propRand()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "f"), bytes.Repeat([]byte("x"), 1<<16), 0o600)
	for range 60 {
		mode := r.IntN(3) // 0 cancelled, 1 succeeds, 2 fails
		run := &cancelRunner{started: make(chan struct{}), block: mode == 0}
		if mode == 2 {
			run.finish = errors.New("exit 1")
		}
		ctx, cancel := context.WithCancel(context.Background())
		if mode == 0 {
			go func() { <-run.started; cancel() }()
		}
		e := UploadPacked(ctx, run, dir, "/srv/dest dir/"+fmt.Sprint(r.IntN(100)), nil)
		cancel()
		m := stagingPattern.FindStringSubmatch(run.commands[0])
		if m == nil {
			t.Fatal(run.commands[0])
		}
		switch mode {
		case 0:
			if !errors.Is(e, context.Canceled) || len(run.commands) != 2 || run.commands[1] != "rm -rf -- "+Quote(m[1]) || run.ended[1] {
				t.Fatalf("cancelled upload: %v, commands %q ended %v", e, run.commands, run.ended)
			}
		default:
			if len(run.commands) != 1 {
				t.Fatalf("finished upload ran %q", run.commands[1:])
			}
		}
	}
}

// Invariant: Quote makes any string one literal shell word: sh reads back exactly the string, quotes,
// spaces, $, backquotes, newlines and non-ASCII included.
func TestPropQuoteIsLiteralInSh(t *testing.T) {
	if _, e := exec.LookPath("sh"); e != nil {
		t.Skip("no sh")
	}
	r := propRand()
	alphabet := []string{"'", "\"", " ", "$", "`", "\\", "\n", "*", "?", "~", "中", "a", "-", "$(id)", ";", "&", "|", "'\"'\"'", "\t", "!"}
	var words []string
	var script strings.Builder
	script.WriteString("printf '%s\\001'")
	for range 300 {
		var b strings.Builder
		for range r.IntN(8) {
			b.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		words = append(words, b.String())
		script.WriteString(" " + Quote(b.String()))
	}
	out, e := exec.Command("sh", "-c", script.String()).Output()
	if e != nil {
		t.Fatal(e)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x01"), "\x01")
	if len(got) != len(words) {
		t.Fatalf("%d words back, want %d", len(got), len(words))
	}
	for i := range words {
		if got[i] != words[i] {
			t.Fatalf("Quote(%q) read back as %q", words[i], got[i])
		}
	}
}

// Invariant: Pack then Extract reproduces any tree of directories and regular files byte for byte.
func TestPropPackExtractRoundTrip(t *testing.T) {
	r := propRand()
	for range 25 {
		src := t.TempDir()
		want := map[string]string{}
		dirs := []string{"."}
		for range r.IntN(15) {
			parent := dirs[r.IntN(len(dirs))]
			name := []string{"a", "b c", "中文", ".hidden", "x'y"}[r.IntN(5)] + fmt.Sprint(r.IntN(50))
			p := filepath.Join(parent, name)
			if _, e := os.Lstat(filepath.Join(src, p)); e == nil {
				continue
			}
			if r.IntN(3) == 0 {
				os.Mkdir(filepath.Join(src, p), 0o755)
				dirs = append(dirs, p)
				want[filepath.ToSlash(p)+"/"] = ""
			} else {
				data := make([]byte, r.IntN(70000))
				for i := range data {
					data[i] = byte(r.IntN(256))
				}
				os.WriteFile(filepath.Join(src, p), data, 0o644)
				want[filepath.ToSlash(p)] = string(data)
			}
		}
		var b bytes.Buffer
		if e := Pack(context.Background(), src, &b); e != nil {
			t.Fatal(e)
		}
		dst := filepath.Join(t.TempDir(), "x")
		os.Mkdir(dst, 0o700)
		if e := Extract(context.Background(), &b, dst, 1<<30); e != nil {
			t.Fatal(e)
		}
		got := map[string]string{}
		filepath.WalkDir(dst, func(p string, d fs.DirEntry, _ error) error {
			rel, _ := filepath.Rel(dst, p)
			switch {
			case rel == ".":
			case d.IsDir():
				got[filepath.ToSlash(rel)+"/"] = ""
			default:
				data, _ := os.ReadFile(p)
				got[filepath.ToSlash(rel)] = string(data)
			}
			return nil
		})
		if len(got) != len(want) {
			t.Fatalf("got %d entries want %d", len(got), len(want))
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s differs", k)
			}
		}
	}
}

// Invariant: Extract writes nothing outside its destination, whatever names, types and sizes a (hostile)
// archive holds; it either succeeds or fails, and the destination's parent holds only the destination.
func TestPropExtractNeverEscapes(t *testing.T) {
	r := propRand()
	names := []string{"a", "../a", "../../etc/x", "/abs", "a/../../b", "./c", "d/./e", `f\..\g`, "h\x00i", "..", ".", "", "j/", "a/b/c/../../../..", "k//l"}
	types := []byte{tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink, tar.TypeFifo, tar.TypeChar}
	for range 400 {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		tw := tar.NewWriter(gz)
		for range 1 + r.IntN(5) {
			typ := types[r.IntN(len(types))]
			size := int64(0)
			if typ == tar.TypeReg {
				size = int64(r.IntN(200))
			}
			if tw.WriteHeader(&tar.Header{Name: names[r.IntN(len(names))], Typeflag: typ, Mode: 0o600, Size: size, Linkname: "../../outside"}) != nil {
				continue
			}
			tw.Write(make([]byte, size))
		}
		tw.Close()
		gz.Close()
		parent := t.TempDir()
		dst := filepath.Join(parent, "dst")
		os.Mkdir(dst, 0o700)
		Extract(context.Background(), &b, dst, 100+int64(r.IntN(400)))
		entries, _ := os.ReadDir(parent)
		if len(entries) != 1 || entries[0].Name() != "dst" {
			t.Fatalf("extract wrote beside its destination: %v", entries)
		}
		filepath.WalkDir(dst, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && d.Type()&(fs.ModeSymlink|fs.ModeNamedPipe|fs.ModeDevice) != 0 {
				t.Fatalf("extract made a special file %s", p)
			}
			return nil
		})
	}
}

// Invariant (model-based): under any sequence of adds, cancels, retries, clears, dismissals and finishing
// work, the queue never runs more jobs than its concurrency, job ids stay unique, a retry keeps the id and
// counts one more attempt, and every job ends once released.
func TestPropQueueModel(t *testing.T) {
	r := propRand()
	for round := range 30 {
		conc := 1 + r.IntN(3)
		q := New(conc, nil)
		type ctl struct{ release chan error }
		var mu sync.Mutex
		ctls := map[string]*ctl{}
		attempts := map[string]int{}
		var running, maxRunning int
		work := func(c *ctl) Work {
			return func(ctx context.Context, progress func(int64)) error {
				mu.Lock()
				running++
				maxRunning = max(maxRunning, running)
				mu.Unlock()
				defer func() { mu.Lock(); running--; mu.Unlock() }()
				select {
				case e := <-c.release:
					return e
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		check := func(op string) {
			js := q.List()
			seen := map[string]bool{}
			n := 0
			for _, j := range js {
				if seen[j.ID] {
					t.Fatalf("round %d after %s: duplicate id %s", round, op, j.ID)
				}
				seen[j.ID] = true
				if j.State == "running" {
					n++
				}
				if j.Attempt != attempts[j.ID] {
					t.Fatalf("after %s: %s attempt %d want %d", op, j.ID, j.Attempt, attempts[j.ID])
				}
			}
			if n > conc {
				t.Fatalf("after %s: %d running > %d", op, n, conc)
			}
		}
		var ids []string
		for range 40 {
			var op string
			switch k := r.IntN(8); {
			case k < 3 || len(ids) == 0:
				c := &ctl{release: make(chan error, 1)}
				id, e := q.Add("job", work(c))
				if e != nil {
					t.Fatal(e)
				}
				mu.Lock()
				ctls[id] = c
				attempts[id] = 1
				mu.Unlock()
				ids = append(ids, id)
				op = "add"
			case k == 3:
				q.Cancel(ids[r.IntN(len(ids))])
				op = "cancel"
			case k == 4:
				id := ids[r.IntN(len(ids))]
				var state string
				for _, j := range q.List() {
					if j.ID == id {
						state = j.State
					}
				}
				e := q.Retry(id)
				ended := state == "failed" || state == "cancelled"
				if ended && e != nil {
					t.Fatalf("retry of a %s job: %v", state, e)
				}
				if e == nil {
					if !ended && state != "" {
						// The job may have ended between List and Retry; it must have, then.
						for _, j := range q.List() {
							if j.ID == id && j.Attempt == attempts[id] {
								t.Fatalf("retry of a %s job accepted", state)
							}
						}
					}
					attempts[id]++
				}
				op = "retry"
			case k == 5:
				id := ids[r.IntN(len(ids))]
				mu.Lock()
				select {
				case ctls[id].release <- []error{nil, errors.New("boom")}[r.IntN(2)]:
				default:
				}
				mu.Unlock()
				op = "release"
			case k == 6:
				// Dismiss's predicate runs under the queue lock and keeps queued/running jobs: proven from the
				// code (slices.DeleteFunc in Dismiss); a check from outside would race with jobs ending.
				q.Dismiss(ids[r.IntN(len(ids))])
				op = "dismiss"
			default:
				if r.IntN(2) == 0 {
					q.ClearCompleted()
				} else {
					q.ClearFailed()
				}
				op = "clear"
			}
			check(op)
		}
		// Release everything: every job still listed ends.
		mu.Lock()
		for _, c := range ctls {
			select {
			case c.release <- nil:
			default:
			}
		}
		mu.Unlock()
		deadline := time.Now().Add(3 * time.Second)
		for {
			done := true
			for _, j := range q.List() {
				if j.State == "queued" || j.State == "running" {
					done = false
					// A job retried after its release was consumed needs another.
					mu.Lock()
					select {
					case ctls[j.ID].release <- nil:
					default:
					}
					mu.Unlock()
				}
			}
			if done {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("jobs never ended: %+v", q.List())
			}
			time.Sleep(time.Millisecond)
		}
		q.Close()
		if maxRunning > conc {
			t.Fatalf("%d jobs ran at once with concurrency %d", maxRunning, conc)
		}
	}
}
