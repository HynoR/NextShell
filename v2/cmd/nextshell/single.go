package main

import (
	"fmt"
	"log"
	"os"
	"sync"

	"github.com/egoist/mygo"
	"nextshell.dev/v2/internal/instance"
)

// single is this process as the only one on its profile: later launches ask it to show its window.
type single struct {
	lock *instance.Lock // nil for a profile in memory, which nothing opens again

	mu      sync.Mutex
	show    func() // brings the main window forward, on the main thread; nil while the app is starting
	closing chan struct{}
	once    sync.Once
}

func newSingle(db string) *single {
	s := &single{closing: make(chan struct{})}
	if db != ":memory:" {
		s.lock = instance.New(db, func() bool { return s.shown(mygo.RunOnMain) })
	}
	return s
}

// take holds the profile's lock before anything opens the profile. A launch that does not get it exits here:
// at once when the process that has it shows its window, else after a dialog.
func (s *single) take(o options, path string, args []string) {
	if s.lock == nil {
		return
	}
	// mygo's own lock, one for the app, is asked for its side effect alone, whatever it answers: it hands the
	// right to come to the front over to the process that holds it (the activation token on Wayland).
	foreground := func() {}
	if o.db == "" {
		mygo.App.OnSecondInstance(func([]string, string) { s.bringForward() }) // on the main thread, with the token
		foreground = func() { mygo.App.RequestSingleInstanceLock() }
	}
	switch s.lock.Take(foreground) {
	case instance.Held:
		foreground()
	case instance.Shown:
		fmt.Fprintln(os.Stderr, "NextShell 已在运行，已显示它的窗口。配置文件："+path)
		os.Exit(0)
	case instance.NoAnswer:
		log.Print("NextShell 已在运行，但没有响应。配置文件：" + path)
		notResponding(path, args)
	}
}

// ready is told how to show the main window once it is there.
func (s *single) ready(show func()) {
	s.mu.Lock()
	s.show = show
	s.mu.Unlock()
}

// quitting is told once nothing can stop the quit any more: a launch from then on waits for its turn.
func (s *single) quitting() { s.once.Do(func() { close(s.closing) }) }

// release lets the next launch in. Only once the profile is closed.
func (s *single) release() {
	s.quitting()
	if s.lock != nil {
		s.lock.Release()
	}
}

// shown shows the window, on the main thread through run, and returns true once that is done. While the app
// is starting its window is about to appear anyway. It returns false when the app is quitting.
func (s *single) shown(run func(func())) bool {
	s.mu.Lock()
	starting := s.show == nil
	s.mu.Unlock()
	if starting || s.isClosing() {
		return !s.isClosing()
	}
	done := make(chan struct{})
	go func() {
		run(s.bringForward)
		run(func() { close(done) }) // after a quit that was waiting its turn; never runs once the app has quit
	}()
	select {
	case <-done:
		return !s.isClosing()
	case <-s.closing:
		return false
	}
}

// bringForward shows the window, if it is there. Main thread only.
func (s *single) bringForward() {
	s.mu.Lock()
	show := s.show
	s.mu.Unlock()
	if show != nil && !s.isClosing() {
		show()
	}
}

func (s *single) isClosing() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}
