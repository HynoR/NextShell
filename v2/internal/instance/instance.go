// Package instance keeps one process per profile file: the first launch on a database holds a lock,
// and a later launch on the same file asks it to show its window instead of opening the file again.
//
// The lock is the kernel's, on a small file beside the database (<db>.lock), which goes when the process
// does, however it ends. The file itself stays: removing it would let two launches lock two files. A socket
// only carries the question to the process that holds the lock; it decides nothing.
package instance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Result is what became of a launch.
type Result int

const (
	Held     Result = iota // the profile is this process's, or no lock can be made where it lives
	Shown                  // another process has it and shows its window: this launch should exit
	NoAnswer               // another process has it and does not answer
)

const (
	answerWait = 5 * time.Second       // for the holder to show its window
	closeWait  = 15 * time.Second      // for a holder that is closing to be gone: longer than its shutdown grace
	retryEvery = 50 * time.Millisecond // between two attempts at the lock
	sayShow    = "show\n"              // a later launch asks
	sayShown   = "shown\n"             // the holder's window is up, or about to be
	sayClosing = "closing\n"           // the holder is quitting: wait for the lock
	socketKey  = "nextshell-profile\n" // what the socket's name is a hash of, before the lock file's identity
	ioWait     = 2 * time.Second       // for one read or write on the socket
)

// Lock is the lock of one profile file, held by this process or by another.
type Lock struct {
	db   string
	show func() bool

	answerWait, closeWait time.Duration

	mu       sync.Mutex
	held     bool
	file     *os.File // the locked file, nil where no lock can be made
	path     string   // the socket
	listener net.Listener
	socket   os.FileInfo // our socket file, which Release removes only while it is still ours
}

// New is the lock of the profile at db. show runs, on a goroutine of the lock's, when a later launch on the
// same profile asks this one to come forward: it returns true once the window is up, false when this
// process is quitting.
func New(db string, show func() bool) *Lock {
	return &Lock{db: db, show: show, answerWait: answerWait, closeWait: closeWait}
}

// Take holds the lock, or, while another process holds it, asks that one to show its window. A holder that
// is closing is waited for. asking, when set, runs once before the first question.
func (l *Lock) Take(asking func()) Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held {
		return Held
	}
	f, path, e := openLockFile(l.db)
	if e != nil {
		log.Print("instance: no lock for this profile: ", e)
		l.held = true
		return Held
	}
	socket := SocketPath(lockKey(f, path))
	deadline, closing := time.Now().Add(l.answerWait), false
	for {
		ok, e := tryLock(f)
		if e != nil { // a file system without locks
			f.Close()
			log.Print("instance: no lock for this profile: ", e)
			l.held = true
			return Held
		}
		if ok {
			l.held, l.file, l.path = true, f, socket
			l.listen()
			return Held
		}
		if asking != nil {
			asking()
			asking = nil
		}
		switch ask(socket, deadline) {
		case sayShown:
			f.Close()
			return Shown
		case sayClosing:
			if !closing {
				deadline, closing = time.Now().Add(l.closeWait), true
			}
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return NoAnswer
		}
		time.Sleep(retryEvery)
	}
}

// openLockFile opens the lock file of the profile at db, making it, and the profile's folder as opening the
// profile does, when it is not there. Nothing is ever written to it.
func openLockFile(db string) (*os.File, string, error) {
	if e := os.MkdirAll(filepath.Dir(db), 0o700); e != nil {
		return nil, "", e
	}
	path, e := realPath(db, 40)
	if e != nil {
		return nil, "", e
	}
	path += ".lock"
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // not inherited by child processes
	return f, path, e
}

// realPath is the file that opening path opens, or would make: a profile that does not exist yet, or a link
// to one, has the same lock as once it is there. It resolves before it cleans, since the folder ".." means
// depends on links before it.
func realPath(path string, links int) (string, error) {
	if real, e := filepath.EvalSymlinks(path); e == nil {
		return filepath.Abs(real)
	}
	dir, file := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	dir, e := filepath.EvalSymlinks(dir)
	if e != nil {
		return "", e
	}
	if to, e := os.Readlink(path); e == nil {
		if links == 0 {
			return "", errors.New("too many links: " + path)
		}
		if !filepath.IsAbs(to) {
			to = dir + string(filepath.Separator) + to
		}
		return realPath(to, links-1)
	}
	return filepath.Abs(filepath.Join(dir, file))
}

// SocketPath is a short per-user socket for the key of a lock file: Unix socket paths are limited to about
// 100 bytes.
func SocketPath(key string) string {
	sum := sha256.Sum256([]byte(socketKey + key))
	file := "nextshell-" + strconv.Itoa(os.Getuid()) + "-" + hex.EncodeToString(sum[:8]) + ".sock"
	for _, dir := range []string{os.Getenv("XDG_RUNTIME_DIR"), os.TempDir(), "/tmp"} {
		if dir != "" && len(filepath.Join(dir, file)) < 100 {
			return filepath.Join(dir, file)
		}
	}
	return filepath.Join("/tmp", file)
}

// ask asks the holder that listens on socket to show its window and returns its answer, "" for none.
func ask(socket string, deadline time.Time) string {
	conn, e := net.DialTimeout("unix", socket, time.Second)
	if e != nil {
		return ""
	}
	defer conn.Close()
	allowForeground()
	_ = conn.SetDeadline(deadline)
	if _, e = conn.Write([]byte(sayShow)); e != nil {
		return ""
	}
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	b, _ := io.ReadAll(io.LimitReader(conn, 64))
	return string(b)
}

// listen makes the socket. Whatever is at its path was left by a crash: only the lock's holder listens there.
func (l *Lock) listen() {
	_ = os.Remove(l.path)
	ln, e := net.Listen("unix", l.path)
	if e != nil {
		log.Print("instance: later launches cannot reach this one: ", e)
		return
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	l.socket, _ = os.Stat(l.path)
	l.listener = ln
	go l.serve(ln)
}

func (l *Lock) serve(ln net.Listener) {
	for {
		conn, e := ln.Accept()
		if e != nil {
			return
		}
		go func() {
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(ioWait))
			b, _ := io.ReadAll(io.LimitReader(conn, 64))
			if string(b) != sayShow {
				return
			}
			answer := sayClosing
			if l.show == nil || l.show() {
				answer = sayShown
			}
			_ = conn.SetWriteDeadline(time.Now().Add(ioWait))
			_, _ = io.Copy(conn, strings.NewReader(answer))
		}()
	}
}

// Release gives the lock up, the socket first: once the lock is free the path is the next holder's.
func (l *Lock) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.listener != nil {
		l.listener.Close()
		if fi, e := os.Stat(l.path); e == nil && l.socket != nil && os.SameFile(fi, l.socket) {
			_ = os.Remove(l.path)
		}
	}
	if l.file != nil {
		unlock(l.file)
		l.file.Close()
	}
	l.listener, l.socket, l.file, l.held = nil, nil, nil, false
}
