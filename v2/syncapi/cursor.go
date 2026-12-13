package syncapi

import (
	"strconv"
	"strings"
)

// Cursors are opaque to clients, which send them back verbatim. A plain cursor is a space's change
// sequence number. A page of a read that began at the start (no `after`) carries a scan cursor,
// "f<seq>": such a read reconciles at its end, so it cannot be hurt by tombstones collected below
// its position, and a scan cursor never expires. Without it a server would expire the cursors its
// own pages handed out mid-scan once any tombstone above them was collected, and a space larger
// than one page could never be read in full again. Servers that predate scan cursors never send
// one; clients that predate them send it back like any other cursor.

const scanPrefix = "f"

// PlainCursor is the cursor of position seq.
func PlainCursor(seq int64) string { return strconv.FormatInt(seq, 10) }

// ScanCursor is the cursor of position seq within a read from the start.
func ScanCursor(seq int64) string { return scanPrefix + strconv.FormatInt(seq, 10) }

// ParseCursor reads a cursor; ok is false for one that is malformed or negative.
func ParseCursor(c string) (seq int64, scan, ok bool) {
	c, scan = strings.CutPrefix(c, scanPrefix)
	n, e := strconv.ParseInt(c, 10, 64)
	if e != nil || n < 0 {
		return 0, false, false
	}
	return n, scan, true
}
