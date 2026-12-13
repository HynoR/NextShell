package diagnostics

import (
	"math/rand/v2"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Invariant: whatever the user types as a target, what reaches ping or nexttrace's argv is a canonical
// IP literal: no option ("-x"), no whitespace, no zone, no URL, nothing that a second argument could hide in.
func FuzzPropTargetIPOnlyPassesIPLiterals(f *testing.F) {
	for _, s := range []string{"127.0.0.1", "::1", " 10.0.0.1 ", "-F", "fe80::1%eth0", "1.2.3.4 --tcp", "::ffff:1.2.3.4", "", "2001:db8::1", "1.2.3.4\n-x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ip, e := targetIP(s)
		if e != nil {
			if ip != "" {
				t.Fatalf("%q: error with output %q", s, ip)
			}
			return
		}
		a, err := netip.ParseAddr(ip)
		if err != nil || a.String() != ip || a.Zone() != "" || strings.ContainsAny(ip, " \t\r\n%/-") {
			t.Fatalf("%q passed as %q", s, ip)
		}
	})
}

func TestPropTargetIPRandomStrings(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	alphabet := []byte("0123456789abcdef:.%- \t/[]x\n")
	for range 20000 {
		b := make([]byte, rng.IntN(24))
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		ip, e := targetIP(string(b))
		if e != nil {
			continue
		}
		if a, err := netip.ParseAddr(ip); err != nil || a.String() != ip || a.Zone() != "" || strings.HasPrefix(ip, "-") {
			t.Fatalf("%q passed as %q", b, ip)
		}
	}
}

// Invariant: ParseTrace never panics, and for any input the hops come out in strictly increasing TTL order
// (one hop per TTL), within 1..255, each hop's addresses are distinct, every hop has at least one probe,
// and a hop with an address has at least one answered probe. Every non-blank line becomes a hop probe
// or a note: nothing is lost.
func FuzzPropParseTrace(f *testing.F) {
	f.Add("1|10.0.0.1|ptr|1.5|4134|CN|||||0|0\n2|*||\nNextTrace v1\n")
	f.Add("3|1.1.1.1||2\n1|2.2.2.2||3\n3|1.1.1.1||4\n")
	f.Add("0|x|y|z\n256|a|b|c\n|||\n")
	f.Add("\r\n 1 | 8.8.8.8 | | nan |  \n")
	f.Fuzz(func(t *testing.T, raw string) {
		checkTrace(t, raw)
	})
}

// negativeField spots a "|"-separated field starting with "-": only there can a literal "-1" RTT collide
// with the timeout sentinel (nexttrace never prints one). A negative TTL at the start of a line is not exempt.
var negativeField = regexp.MustCompile(`\|\s*-`)

func checkTrace(t *testing.T, raw string) {
	t.Helper()
	hops, notes := ParseTrace(raw)
	probes := 0
	for i, h := range hops {
		if h.TTL < 1 || h.TTL > 255 || i > 0 && hops[i-1].TTL >= h.TTL {
			t.Fatalf("%q: hops out of order or range: %+v", raw, hops)
		}
		if len(h.RTTs) == 0 {
			t.Fatalf("%q: hop without probes %+v", raw, h)
		}
		answered := 0
		for _, r := range h.RTTs {
			if r != -1 {
				answered++
			}
		}
		// (An answered probe whose RTT is literally "-1" reads as a timeout; nexttrace prints no negative RTT.)
		if !negativeField.MatchString(raw) && (len(h.IPs) > 0 && answered == 0 || len(h.IPs) > answered) {
			t.Fatalf("%q: hop %+v has addresses without answers", raw, h)
		}
		seen := map[string]bool{}
		for _, ip := range h.IPs {
			if seen[ip] || ip == "" || ip == "*" {
				t.Fatalf("%q: hop %+v repeats or holds a placeholder", raw, h)
			}
			seen[ip] = true
		}
		probes += len(h.RTTs)
	}
	lines := 0
	for _, l := range strings.Split(strings.ReplaceAll(raw, "\r", ""), "\n") {
		if strings.TrimSpace(l) != "" {
			lines++
		}
	}
	// Lines with a valid TTL but blank text are counted as probes too; a blank line never is.
	if probes+len(notes) < lines {
		t.Fatalf("%q: %d probes + %d notes for %d lines", raw, probes, len(notes), lines)
	}
}

func TestPropParseTraceRandomTraces(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	field := func() string {
		switch rng.IntN(6) {
		case 0:
			return "*"
		case 1:
			return ""
		case 2:
			return "10.0." + strconv.Itoa(rng.IntN(3)) + ".1"
		case 3:
			return strconv.FormatFloat(rng.Float64()*100, 'f', 2, 64)
		case 4:
			return "AS" + strconv.Itoa(rng.IntN(5))
		}
		return "网络故障"
	}
	for range 3000 {
		var b strings.Builder
		for range rng.IntN(12) {
			if rng.IntN(5) == 0 {
				b.WriteString("note " + strconv.Itoa(rng.IntN(9)) + "\n")
				continue
			}
			parts := []string{strconv.Itoa(rng.IntN(260) - 2)}
			for range 3 + rng.IntN(10) {
				parts = append(parts, field())
			}
			b.WriteString(strings.Join(parts, "|") + "\n")
		}
		checkTrace(t, b.String())
	}
}

// Invariant: Trace's output buffer keeps at most 64 KiB of a run's output, as a prefix, flags the cut, and
// never fails a write (nexttrace would die of SIGPIPE-like errors otherwise).
func TestPropTraceOutputIsABoundedPrefix(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	const limit = 64 << 10
	for range 200 {
		var o boundedOutput
		var all []byte
		for range rng.IntN(40) {
			chunk := make([]byte, rng.IntN(8<<10))
			for i := range chunk {
				chunk[i] = byte('a' + rng.IntN(26))
			}
			all = append(all, chunk...)
			if n, e := o.Write(chunk); n != len(chunk) || e != nil {
				t.Fatal(n, e)
			}
		}
		got := o.b.String()
		if len(got) > limit || !strings.HasPrefix(string(all), got) || len(got) != min(len(all), limit) || o.truncated != (len(all) > limit) {
			t.Fatalf("kept %d of %d, truncated=%v", len(got), len(all), o.truncated)
		}
		if o.truncated != strings.HasSuffix(o.String(), "[输出已截断到 64 KiB]") {
			t.Fatal("marker does not follow the flag")
		}
	}
}
