package instance

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const childEnv = "NEXTSHELL_LOCK_CHILD"

func TestMain(m *testing.M) {
	if db := os.Getenv(childEnv); db != "" {
		child(db)
		return
	}
	os.Exit(m.Run())
}

// child is another process launched on db: it says how Take ended, then does what it is told on stdin.
func child(db string) {
	if db == "sleep" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	var mode atomic.Value
	mode.Store("show")
	in := bufio.NewScanner(os.Stdin)
	l := New(db, func() bool {
		if mode.Load() == "hang" {
			select {}
		}
		return mode.Load() == "show"
	})
	l.answerWait = time.Second
	fmt.Println(name(l.Take(nil)))
	for in.Scan() {
		switch in.Text() {
		case "close", "hang":
			mode.Store(in.Text())
			fmt.Println("ok")
		case "spawn": // as a local terminal's shell does, it outlives this process
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), childEnv+"=sleep")
			_, _ = cmd.StdinPipe()
			fmt.Println("ok", cmd.Start())
		case "release":
			l.Release()
			fmt.Println("ok")
		}
	}
}

func name(r Result) string { return [...]string{"held", "shown", "no answer"}[r] }

type process struct {
	t    *testing.T
	cmd  *exec.Cmd
	in   io.Writer
	out  *bufio.Reader
	kill func()
}

func launch(t *testing.T, db string) *process {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), childEnv+"="+db)
	cmd.Stderr = os.Stderr
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	p := &process{t: t, cmd: cmd, in: in, out: bufio.NewReader(out), kill: func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }}
	t.Cleanup(p.kill)
	return p
}

func (p *process) says() string {
	p.t.Helper()
	s, e := p.out.ReadString('\n')
	if e != nil {
		p.t.Fatal(e)
	}
	return strings.TrimSpace(s)
}

func (p *process) want(what string) {
	p.t.Helper()
	if got := p.says(); got != what {
		p.t.Fatalf("got %q, want %q", got, what)
	}
}

func (p *process) do(order string) {
	p.t.Helper()
	fmt.Fprintln(p.in, order)
	if got := p.says(); !strings.HasPrefix(got, "ok") {
		p.t.Fatalf("%s: %q", order, got)
	}
}

func sockets(t *testing.T) {
	t.Helper()
	dir, e := os.MkdirTemp("", "ns") // short: a socket's path may have about 100 bytes
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
}

// Launches at the same moment on a profile whose folder is not there yet, and again right after the holder
// was killed: one of them has it, and the others see its window.
func TestOneOfManyLaunchesHasTheProfile(t *testing.T) {
	sockets(t)
	db := filepath.Join(t.TempDir(), "new", "folder", "a.db")
	for round := range 5 {
		var all []*process
		for range 6 {
			all = append(all, launch(t, db))
		}
		held := 0
		for _, p := range all {
			switch got := p.says(); got {
			case "held":
				held++
			case "shown":
			default:
				t.Fatalf("round %d: %q", round, got)
			}
		}
		if held != 1 {
			t.Fatalf("round %d: %d launches have the profile", round, held)
		}
		for _, p := range all {
			p.kill() // the next round finds the socket it left
		}
	}
	if _, e := os.Stat(db); !os.IsNotExist(e) {
		t.Fatal("the lock made the database", e)
	}
}

// What the holder started and left behind does not hold the profile.
func TestKilledHolderLeavesNothingToItsChildren(t *testing.T) {
	sockets(t)
	db := filepath.Join(t.TempDir(), "a.db")
	p := launch(t, db)
	p.want("held")
	p.do("spawn")
	p.kill()
	launch(t, db).want("held")
}

// A launch while the holder quits is not lost: it has the profile once the holder let it go, and not before.
func TestLaunchWaitsForAHolderThatIsClosing(t *testing.T) {
	sockets(t)
	db := filepath.Join(t.TempDir(), "a.db")
	p := launch(t, db)
	p.want("held")
	p.do("close")
	asked, done := make(chan bool, 1), make(chan Result, 1)
	l := New(db, nil)
	l.answerWait = time.Second // shorter than the holder takes
	go func() { done <- l.Take(func() { asked <- true }) }()
	<-asked
	select {
	case r := <-done:
		t.Fatal("did not wait: ", name(r))
	case <-time.After(1500 * time.Millisecond):
	}
	p.do("release")
	if r := <-done; r != Held {
		t.Fatal(name(r))
	}
	l.Release()
}

func TestHolderThatDoesNotAnswer(t *testing.T) {
	sockets(t)
	db := filepath.Join(t.TempDir(), "a.db")
	p := launch(t, db)
	p.want("held")
	p.do("hang")
	launch(t, db).want("no answer")
	// Closing that never ends is no answer either.
	q := launch(t, filepath.Join(filepath.Dir(db), "b.db"))
	q.want("held")
	q.do("close")
	l := New(filepath.Join(filepath.Dir(db), "b.db"), nil)
	l.closeWait = 100 * time.Millisecond
	if r := l.Take(nil); r != NoAnswer {
		t.Fatal(name(r))
	}
	// Nor is a holder without a socket.
	os.RemoveAll(os.Getenv("XDG_RUNTIME_DIR"))
	r := launch(t, filepath.Join(filepath.Dir(db), "c.db"))
	r.want("held")
	launch(t, filepath.Join(filepath.Dir(db), "c.db")).want("no answer")
}

// Every way to call a profile is the same profile, before the database is there and after.
func TestNamesOfOneProfile(t *testing.T) {
	sockets(t)
	root := t.TempDir()
	if e := os.MkdirAll(filepath.Join(root, "real", "sub"), 0o700); e != nil {
		t.Fatal(e)
	}
	t.Chdir(root)
	link := func(to, name string) {
		if e := os.Symlink(to, filepath.Join(root, filepath.FromSlash(name))); e != nil {
			t.Skip("no symbolic links here: ", e)
		}
	}
	link("real", "folder")
	link(filepath.Join("real", "sub"), "deep")
	link(filepath.Join("folder", "a.db"), "link.db")
	names := []string{
		filepath.Join(root, "real", "a.db"),
		filepath.Join("real", "a.db"),
		filepath.Join(root, "folder", "a.db"),
		filepath.Join("real", "sub") + "/../a.db",
		"link.db", // to a database that is not there yet
	}
	if runtime.GOOS != "windows" { // Windows takes the .. off before it follows the link
		names = append(names, "deep/../a.db")
	}
	check := func(when string) {
		t.Helper()
		for _, held := range names {
			l := New(held, func() bool { return true })
			if r := l.Take(nil); r != Held {
				t.Fatalf("%s: %s: %s", when, held, name(r))
			}
			for _, n := range names {
				if r := New(n, nil).Take(nil); r != Shown {
					t.Fatalf("%s: %s held, %s: %s", when, held, n, name(r))
				}
			}
			l.Release()
		}
	}
	check("no database")
	if e := os.WriteFile(filepath.Join(root, "real", "a.db"), nil, 0o600); e != nil {
		t.Fatal(e)
	}
	check("with a database")

	// A disk that ignores case has one file for both spellings.
	upper := filepath.Join(root, "real", "A.db")
	if _, e := os.Stat(upper); e == nil {
		l := New(names[0], func() bool { return true })
		l.Take(nil)
		defer l.Release()
		if r := New(upper, nil).Take(nil); r != Shown {
			t.Fatal("other case: ", name(r))
		}
	}
}

// Where no lock can be made the app starts as if it were alone, and what is there is left as it is.
func TestNoLockPossible(t *testing.T) {
	sockets(t)
	dir := t.TempDir()
	db := filepath.Join(dir, "a.db")
	if e := os.Mkdir(db+".lock", 0o700); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if r := New(db, nil).Take(nil); r != Held {
			t.Fatal(name(r))
		}
	}
	// A file of the user's by that name is locked, not written.
	db = filepath.Join(dir, "b.db")
	if e := os.WriteFile(db+".lock", []byte("mine"), 0o600); e != nil {
		t.Fatal(e)
	}
	l := New(db, nil)
	l.Take(nil)
	l.Release()
	if b, e := os.ReadFile(db + ".lock"); e != nil || string(b) != "mine" {
		t.Fatal(string(b), e)
	}
}

// A socket left by a crash does not keep the profile locked, and is replaced.
func TestStaleSocketIsTakenOver(t *testing.T) {
	sockets(t)
	db := filepath.Join(t.TempDir(), "crash.db")
	l := New(db, func() bool { return true })
	l.Take(nil)
	path := l.path
	l.Release()
	ln, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // the file stays, nobody listens
	if _, e := os.Stat(path); e != nil {
		t.Fatal("no stale socket to test with", e)
	}
	if r := l.Take(nil); r != Held {
		t.Fatal(name(r))
	}
	defer l.Release()
	if r := New(db, nil).Take(nil); r != Shown {
		t.Fatal("cannot be reached: ", name(r))
	}
}
