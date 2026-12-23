package instance

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// tryLock locks f if no other process has it. An error means that f cannot be locked at all.
func tryLock(f *os.File) (bool, error) {
	e := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if errors.Is(e, windows.ERROR_LOCK_VIOLATION) || errors.Is(e, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	return e == nil, e
}

func unlock(f *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}

// lockKey names the lock file by its path, whatever the case it was written in.
func lockKey(_ *os.File, path string) string { return strings.ToLower(path) }

var allowSetForegroundWindow = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")

// allowForeground passes this launch's right to the foreground on: the holder, in the background, could not
// bring its window to the front without it.
func allowForeground() {
	const anyProcess = 0xFFFFFFFF // ASFW_ANY
	if allowSetForegroundWindow.Find() == nil {
		_, _, _ = allowSetForegroundWindow.Call(anyProcess)
	}
}
