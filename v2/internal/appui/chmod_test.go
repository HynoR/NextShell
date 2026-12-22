package appui

import "testing"

// Every mode reads back the same (PropFileModesRoundTrip); here is what is no mode, and how one may be typed.
func TestModesReadFromLsAndTypedOctal(t *testing.T) {
	for _, bad := range []string{"", "rwxr-xr-x", "-rwxr-xr-q", "Lrwxrwxrwx-"} {
		if _, ok := modeOfLs(bad); ok {
			t.Errorf("modeOfLs(%q) read as a mode", bad)
		}
	}
	for s, want := range map[string]uint32{"644": 0o644, "0755": 0o755, " 4755 ": 0o4755, "000": 0} {
		if got, ok := octalMode(s); !ok || got != want {
			t.Errorf("octalMode(%q) = %o %v", s, got, ok)
		}
	}
	for _, bad := range []string{"", "64", "888", "12345", "-644", "6a4"} {
		if _, ok := octalMode(bad); ok {
			t.Errorf("octalMode(%q) taken", bad)
		}
	}
	// The boxes and the octal field say the same, and the special bits the boxes do not show stay.
	var d fileDialog
	d.setMode(0o4750)
	if d.text != "4750" || !d.bits[0] || !d.bits[2] || !d.bits[5] || d.bits[6] || d.bits[8] {
		t.Fatal(d.text, d.bits)
	}
	d.bits[8] = true
	d.boxesChanged()
	if d.text != "4751" {
		t.Fatal(d.text)
	}
}
