package syncapi

// Property tests: cursors and certificate fingerprints.

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	mrand "math/rand"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"testing/quick"
)

// ParseCursor never panics; what it accepts is a non-negative position, a scan cursor exactly when
// the input starts with the scan prefix; and both cursor forms of every position read back as that
// position, in that form. Fix 9c273f0 (scan cursors "f<seq>", sent back verbatim by older clients).
func FuzzParseCursor(f *testing.F) {
	for _, s := range []string{"", "0", "42", "f", "f7", "f-1", "-1", "ff1", "x1", "9223372036854775807", "f9223372036854775808", " 1", "+5"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, c string) {
		seq, scan, ok := ParseCursor(c)
		if !ok {
			if seq != 0 || scan {
				t.Fatalf("%q refused but returned %d,%v", c, seq, scan)
			}
			return
		}
		if seq < 0 {
			t.Fatalf("%q: negative position %d", c, seq)
		}
		if scan != strings.HasPrefix(c, scanPrefix) {
			t.Fatalf("%q: scan=%v", c, scan)
		}
		if s2, sc2, ok2 := ParseCursor(PlainCursor(seq)); !ok2 || sc2 || s2 != seq {
			t.Fatalf("plain cursor of %d reads back as %d,%v,%v", seq, s2, sc2, ok2)
		}
		if s2, sc2, ok2 := ParseCursor(ScanCursor(seq)); !ok2 || !sc2 || s2 != seq {
			t.Fatalf("scan cursor of %d reads back as %d,%v,%v", seq, s2, sc2, ok2)
		}
	})
}

func TestPropCursorRoundTrip(t *testing.T) {
	f := func(n int64) bool {
		if n < 0 {
			n = -(n + 1)
		}
		a, sa, oka := ParseCursor(PlainCursor(n))
		b, sb, okb := ParseCursor(ScanCursor(n))
		return oka && okb && a == n && b == n && !sa && sb && PlainCursor(n) != ScanCursor(n)
	}
	if e := quick.Check(f, &quick.Config{Rand: mrand.New(mrand.NewSource(1)), MaxCount: 2000}); e != nil {
		t.Fatal(e)
	}
}

// The fingerprint ReadCertificate shows, pinned in New, accepts exactly the certificate it was read
// from: for random certificates (as DER bytes), and in upper case, lower case, with or without colons
// and surrounding spaces. Fix 9c273f0 (read the fingerprint instead of copying 95 characters by hand).
func TestPropFingerprintPinsItsCertificate(t *testing.T) {
	rnd := rand.New(rand.NewPCG(31, 32))
	verify := func(c *Client, der []byte) error {
		cfg := c.http.Transport.(*http.Transport).TLSClientConfig
		return cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: der}}})
	}
	for i := range 300 {
		der := make([]byte, 1+rnd.IntN(600))
		for k := range der {
			der[k] = byte(rnd.Uint32())
		}
		fp := FormatFingerprint(der)
		sum := sha256.Sum256(der)
		if strings.ReplaceAll(fp, ":", "") != strings.ToUpper(hex.EncodeToString(sum[:])) || len(fp) != 95 {
			t.Fatalf("case %d: %q is not the SHA-256 as AB:CD:…", i, fp)
		}
		forms := []string{fp, strings.ToLower(fp), strings.ReplaceAll(fp, ":", ""), "  " + fp + "\n"}
		other := append([]byte{^der[0]}, der[1:]...)
		for _, pin := range forms {
			c, e := New("https://sync.example.com", "", Options{Pin: pin})
			if e != nil {
				t.Fatalf("case %d: pin %q refused: %v", i, pin, e)
			}
			if e := verify(c, der); e != nil {
				t.Fatalf("case %d: pin %q does not accept its certificate: %v", i, pin, e)
			}
			if e := verify(c, other); e == nil {
				t.Fatalf("case %d: pin %q accepts another certificate", i, pin)
			}
		}
	}
}
