//go:build !windows

package instance

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// tryLock locks f if no other process has it. An error means that f cannot be locked at all.
func tryLock(f *os.File) (bool, error) {
	for {
		e := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case e == nil:
			return true, nil
		case errors.Is(e, syscall.EWOULDBLOCK):
			return false, nil
		case !errors.Is(e, syscall.EINTR):
			return false, e
		}
	}
}

// unlock frees f even while a child being started still has a copy of its descriptor.
func unlock(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// lockKey names the lock file by what it is, not how it was called: a disk that ignores case has one file
// for many spellings of its path.
func lockKey(f *os.File, path string) string {
	if fi, e := f.Stat(); e == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
		}
	}
	return path
}

func allowForeground() {}
