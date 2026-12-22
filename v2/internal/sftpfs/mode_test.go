package sftpfs

import (
	"os"
	"testing"
)

func TestUnixModeIsWhatLsWrites(t *testing.T) {
	for _, c := range []struct {
		m    os.FileMode
		want string
	}{
		{0o644, "-rw-r--r--"},
		{0o755 | os.ModeDir, "drwxr-xr-x"},
		{0o777 | os.ModeSymlink, "lrwxrwxrwx"},
		{0o755 | os.ModeSetuid, "-rwsr-xr-x"},
		{0o644 | os.ModeSetuid, "-rwSr--r--"},
		{0o755 | os.ModeSetgid | os.ModeDir, "drwxr-sr-x"},
		{0o644 | os.ModeSetgid, "-rw-r-Sr--"},
		{0o777 | os.ModeDir | os.ModeSticky, "drwxrwxrwt"},
		{0o644 | os.ModeSticky, "-rw-r--r-T"},
		{0o644 | os.ModeNamedPipe, "prw-r--r--"},
		{0o755 | os.ModeSocket, "srwxr-xr-x"},
		{0o620 | os.ModeDevice | os.ModeCharDevice, "crw--w----"},
		{0o660 | os.ModeDevice, "brw-rw----"},
		{0o421, "-r---w---x"}, {0o142, "---xr---w-"}, {0o214, "--w---xr--"}, {0, "----------"}, // every bit alone
	} {
		if got := UnixMode(c.m); got != c.want {
			t.Errorf("UnixMode(%v) = %q, want %q", c.m, got, c.want)
		}
	}
}
