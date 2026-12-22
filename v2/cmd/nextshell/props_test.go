package main

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"nextshell.dev/v2/internal/desktop"
)

// Property (5bd5930): however the ways out of the process race (OnQuit, the end of main, the signal
// watchdog, any number of concurrent Finish calls), the cleanup (save tabs, close sessions, remove
// mcp.json) runs exactly once; a signal marks the shutdown as the system's before the app is asked to quit
// (so window close handlers no longer ask), and a stuck UI thread ends with 128+signal.
func TestPropShutdownCleansUpOnceWhateverTheOrder(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	signals := []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP}
	for run := range 60 {
		var cleaned atomic.Int32
		s := &shutdown{cleanup: func() { cleaned.Add(1) }}
		sigs := make(chan os.Signal, 1)
		exit := make(chan [2]int, 1) // the code, and the cleanups run before it
		quitSawTerminating := make(chan bool, 2)
		signalled := rng.IntN(3) != 0
		sig := signals[rng.IntN(len(signals))]
		s.Watch(sigs, func() { quitSawTerminating <- s.Terminating() }, time.Duration(rng.IntN(3))*time.Millisecond, func(code int) { exit <- [2]int{code, int(cleaned.Load())} })
		var wg sync.WaitGroup
		finishers := rng.IntN(6)
		for range finishers {
			wg.Add(1)
			go func() { defer wg.Done(); s.Finish() }()
		}
		if signalled {
			sigs <- sig
			if !<-quitSawTerminating {
				t.Fatalf("run %d: quit ran before the shutdown was marked as the system's", run)
			}
			select {
			case got := <-exit:
				if got != [2]int{128 + int(sig), 1} {
					t.Fatalf("run %d: exit %d for %v, cleaned %d times before it", run, got[0], sig, got[1])
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("run %d: no forced exit", run)
			}
		}
		wg.Wait()
		s.Finish()
		if len(quitSawTerminating) != 0 {
			t.Fatalf("run %d: the app was asked to quit twice", run)
		}
		if n := cleaned.Load(); n != 1 {
			t.Fatalf("run %d (signal %v, %d finishers): cleanup ran %d times", run, signalled, finishers, n)
		}
		if s.Terminating() != signalled {
			t.Fatalf("run %d: terminating=%v without a signal=%v", run, s.Terminating(), signalled)
		}
	}
}

// Property (7e4e000): a file larger than a key backup can be is refused before it is read or the profile
// touched, whatever its content; no profile file appears.
func TestPropRestoreKeyRefusesOversizedFilesUntouched(t *testing.T) {
	rng := rand.New(rand.NewPCG(19, 20))
	dir := t.TempDir()
	// A real backup, padded with JSON whitespace: past the limit it is refused although it would parse.
	src, e := desktop.Open(filepath.Join(dir, "source.db"))
	if e != nil {
		t.Fatal(e)
	}
	real := filepath.Join(dir, "real.json")
	e = src.BackupDeviceKey(real)
	src.Shutdown()
	if e != nil {
		t.Fatal(e)
	}
	backup, e := os.ReadFile(real)
	if e != nil {
		t.Fatal(e)
	}
	for i := range 12 {
		file := filepath.Join(dir, "backup-"+strconv.Itoa(i)+".json")
		size := keyBackupLimit + 1 + rng.IntN(4096)
		b := append([]byte{}, backup...)
		for len(b) < size {
			b = append(b, " \n\t\r"[rng.IntN(4)])
		}
		if e := os.WriteFile(file, b, 0o600); e != nil {
			t.Fatal(e)
		}
		profile := filepath.Join(dir, "profile-"+strconv.Itoa(i)+".db")
		e := restoreKey(profile, nil, file)
		if e == nil || e.Error() != "这不是 NextShell 的设备密钥备份文件" {
			t.Fatalf("%d bytes: %v", size, e)
		}
		if _, err := os.Stat(profile); err == nil {
			t.Fatalf("%d bytes: the profile was created", size)
		}
	}
	// The same backup within the limit is not refused for its size.
	if e := restoreKey(filepath.Join(dir, "source.db"), nil, real); e != nil && e.Error() == "这不是 NextShell 的设备密钥备份文件" {
		t.Fatal("a real backup within the limit was refused:", e)
	}
}
