package syncapi

import "testing"

func TestParseCursor(t *testing.T) {
	for _, c := range []struct {
		in       string
		seq      int64
		scan, ok bool
	}{
		{"0", 0, false, true},
		{"42", 42, false, true},
		{ScanCursor(7), 7, true, true},
		{PlainCursor(9), 9, false, true},
		{"", 0, false, false},
		{"f", 0, false, false},
		{"-1", 0, false, false},
		{"f-1", 0, false, false},
		{"x1", 0, false, false},
	} {
		seq, scan, ok := ParseCursor(c.in)
		if seq != c.seq || scan != c.scan || ok != c.ok {
			t.Errorf("ParseCursor(%q) = %d,%v,%v; want %d,%v,%v", c.in, seq, scan, ok, c.seq, c.scan, c.ok)
		}
	}
}
