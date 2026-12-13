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

	"github.com/egoist/mygo"
	"nextshell.dev/v2/internal/desktop"
	"nextshell.dev/v2/internal/model"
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
		exit := make(chan int, 1)
		quitSawTerminating := make(chan bool, 1)
		signalled := rng.IntN(3) != 0
		sig := signals[rng.IntN(len(signals))]
		s.Watch(sigs, func() { quitSawTerminating <- s.Terminating() }, time.Duration(rng.IntN(3))*time.Millisecond, func(code int) { exit <- code })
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
			case code := <-exit:
				if code != 128+int(sig) {
					t.Fatalf("run %d: exit %d for %v", run, code, sig)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("run %d: no forced exit", run)
			}
		}
		wg.Wait()
		s.Finish()
		if n := cleaned.Load(); n != 1 {
			t.Fatalf("run %d (signal %v, %d finishers): cleanup ran %d times", run, signalled, finishers, n)
		}
		if s.Terminating() != signalled {
			t.Fatalf("run %d: terminating=%v without a signal=%v", run, s.Terminating(), signalled)
		}
	}
}

// Property (d7339f2): every launch on a profile file, the real one ("") or any --db file, takes a
// single-instance lock when a tray option lets the window hide; only a profile in memory (which no other
// launch can open) and runs without a tray option take none.
func TestPropEveryProfileFileWithATrayOptionWantsTheLock(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 14))
	for range 2000 {
		prefs := model.DefaultPreferences()
		prefs.MinimizeToTray, prefs.CloseToTray = rng.IntN(2) == 0, rng.IntN(2) == 0
		db := ""
		switch rng.IntN(4) {
		case 0:
			db = ":memory:"
		case 1:
			db = filepath.Join(os.TempDir(), "p"+strconv.Itoa(rng.IntN(1000))+".db")
		case 2:
			db = "rel/" + strconv.Itoa(rng.IntN(1000)) + ".db"
		}
		want := (prefs.MinimizeToTray || prefs.CloseToTray) && db != ":memory:"
		if got := wantsSingleInstance(prefs, options{db: db}); got != want {
			t.Fatalf("db=%q minimize=%v close=%v: %v, want %v", db, prefs.MinimizeToTray, prefs.CloseToTray, got, want)
		}
		if sharedProfile(options{db: db}) != (db != ":memory:") {
			t.Fatalf("db=%q: shared=%v", db, sharedProfile(options{db: db}))
		}
	}
}

// Property (d7339f2): for any set of --db files, the first launch on each file takes that file's lock, a
// second launch on the same file is refused and wakes the first (which shows its hidden window), and
// launches on other files are not affected.
func TestPropTrialProfileLocksArePerFile(t *testing.T) {
	rng := rand.New(rand.NewPCG(15, 16))
	dir := t.TempDir()
	n := 3 + rng.IntN(4)
	woken := make([]atomic.Int32, n)
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	for i := range n {
		db := filepath.Join(dir, "trial-"+strconv.Itoa(rng.IntN(1<<30))+"-"+strconv.Itoa(i)+".db")
		take, release := profileLock(options{db: db}, func() { woken[i].Add(1) })
		releases = append(releases, release)
		if !take() {
			t.Fatalf("first launch on %s refused", db)
		}
		again, release2 := profileLock(options{db: db}, func() { t.Errorf("the second launch on %s was woken", db) })
		if again() {
			release2()
			t.Fatalf("a second launch on %s took the lock too", db)
		}
		release2()
		for deadline := time.Now().Add(3 * time.Second); woken[i].Load() != 1; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the first launch on %s was not woken", db)
			}
		}
		for j := range i {
			if woken[j].Load() != 1 {
				t.Fatalf("launch %d woke an unrelated profile %d", i, j)
			}
		}
	}
}

// Property (986e9f9): in a release build the developer inspector is off whatever NEXTSHELL_DEVTOOLS
// says; in a devtools build only the exact value "1" turns it on.
func TestPropInspectorNeedsTheBuildTagAndTheExactOptIn(t *testing.T) {
	rng := rand.New(rand.NewPCG(17, 18))
	values := []string{"", "1", "0", "true", "yes", "1 ", " 1", "01", "on"}
	for range 200 {
		v := values[rng.IntN(len(values))]
		if rng.IntN(4) == 0 {
			b := make([]byte, rng.IntN(4))
			for i := range b {
				b[i] = byte(32 + rng.IntN(95))
			}
			v = string(b)
		}
		t.Setenv("NEXTSHELL_DEVTOOLS", v)
		want := mygo.DevToolsDisabled
		if developmentInspector && v == "1" {
			want = mygo.DevToolsEnabled
		}
		if got := devToolsMode(); got != want {
			t.Fatalf("NEXTSHELL_DEVTOOLS=%q: %v, want %v", v, got, want)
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
