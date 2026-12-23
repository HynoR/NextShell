package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"nextshell.dev/v2/internal/desktop"
	"nextshell.dev/v2/internal/instance"
)

const runMainEnv = "NEXTSHELL_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" { // the real program, as another process (launchMain)
		main()
		return
	}
	os.Exit(m.Run())
}

func launchMain(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	return cmd
}

func inline(f func()) { f() }

// A later launch shows the window, on the main thread; while the app starts there is none yet, and it is
// answered at once; once the app quits it is told so, also when the main thread never gets to the window.
func TestLaterLaunchIsAnswered(t *testing.T) {
	s, shown := newSingle(":memory:"), 0
	main := func(func()) { t.Fatal("asked the main thread, which is busy starting") }
	if !s.shown(main) {
		t.Fatal("starting")
	}
	s.bringForward() // nothing to show yet
	s.ready(func() { shown++ })
	if !s.shown(inline) || shown != 1 {
		t.Fatal("shown", shown)
	}
	stuck, answer := make(chan func(), 1), make(chan bool)
	go func() { answer <- s.shown(func(f func()) { stuck <- f }) }()
	late := <-stuck
	s.quitting()
	if <-answer {
		t.Fatal("a launch during the quit was told that the window shows")
	}
	late()
	if s.shown(inline) || shown != 1 {
		t.Fatal("shown while quitting", shown)
	}
	s.quitting()
	s.release()

	// The quit was next in the main thread's queue when the window was asked for.
	s = newSingle(":memory:")
	s.ready(func() {})
	if s.shown(func(f func()) { f(); s.quitting() }) {
		t.Fatal("told that the window shows, just before the quit")
	}
}

// The program does not touch a profile that another process has: it exits with 0, and says why.
func TestSecondLaunchLeavesTheProfileAlone(t *testing.T) {
	db := filepath.Join(t.TempDir(), "a.db")
	shown := 0
	l := instance.New(db, func() bool { shown++; return true })
	if l.Take(nil) != instance.Held {
		t.Fatal("not held")
	}
	defer l.Release()
	for _, args := range [][]string{{"--db", db}, {"--db", db, "--smoke"}} {
		var stderr bytes.Buffer
		cmd := launchMain(args...)
		cmd.Stderr = &stderr
		if e := cmd.Run(); e != nil {
			t.Fatal(args, e, stderr.String())
		}
		if !strings.Contains(stderr.String(), "已在运行") || strings.Count(stderr.String(), "\n") != 1 {
			t.Fatalf("%v: stderr %q", args, stderr.String())
		}
	}
	if shown != 2 {
		t.Fatal("shown", shown)
	}
	if _, e := os.Stat(db); !os.IsNotExist(e) {
		t.Fatal("the profile was opened", e)
	}
}

// The real app: of two launches at once on a new profile one stays; a launch while that one quits starts
// once it is gone. It opens windows, so it only runs when asked, as TestSIGTERMEndsTheRunningApp….
func TestLaunchesOfTheRunningApp(t *testing.T) {
	if os.Getenv("NEXTSHELL_GUI_TESTS") == "" || runtime.GOOS == "windows" {
		t.Skip("opens a window; set NEXTSHELL_GUI_TESTS=1 (Unix)")
	}
	db := filepath.Join(t.TempDir(), "new", "a.db")
	type ended struct {
		cmd *exec.Cmd
		err error
	}
	exits := make(chan ended, 3)
	start := func() *exec.Cmd {
		cmd := launchMain("--db", db)
		cmd.Stderr = os.Stderr
		if e := cmd.Start(); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		go func() { exits <- ended{cmd, cmd.Wait()} }()
		return cmd
	}
	next := func() ended {
		t.Helper()
		select {
		case e := <-exits:
			return e
		case <-time.After(30 * time.Second):
			t.Fatal("nothing exited")
			panic("")
		}
	}
	first, second := start(), start()
	e := next()
	if e.err != nil {
		t.Fatal("the launch turned away:", e.err)
	}
	if e.cmd == first {
		first = second
	}
	time.Sleep(2 * time.Second) // its window is up
	_ = first.Process.Signal(syscall.SIGTERM)
	third := start()
	if e = next(); e.cmd != first {
		t.Fatal("the launch during the quit is gone", e.err)
	}
	time.Sleep(2 * time.Second)
	if len(exits) != 0 {
		t.Fatal("the launch during the quit did not stay")
	}
	_ = third.Process.Signal(syscall.SIGTERM)
	next()
	p, err := desktop.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	p.Shutdown()
}
