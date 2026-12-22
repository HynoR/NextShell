package monitor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// withNetdev replaces the NETDEV section of the fixture probe by body.
func withNetdev(body string) string {
	return strings.Replace(probe, netdevFixture, "---NS_NETDEV---\n"+body, 1)
}

// Fix 96e8735 (lo). Property: every interface /proc/net/dev lists is in Interfaces, loopback included,
// and the server's totals are the sum over all of them except lo, whatever the set and the counters.
func TestPropLoopbackListedButNotCounted(t *testing.T) {
	r := propRand()
	pool := []string{"lo", "eth0", "eth1", "wlan0", "docker0", "veth1a2b", "ens3", "bond0"}
	for range 3000 {
		names := map[string]bool{}
		var lines []string
		var rx, tx uint64
		want := map[string]InterfaceRate{}
		for _, i := range r.Perm(len(pool))[:r.IntN(len(pool)+1)] {
			n := pool[i]
			names[n] = true
			a, b := r.Uint64N(1<<40), r.Uint64N(1<<40)
			want[n] = InterfaceRate{RX: a, TX: b}
			if n != "lo" {
				rx, tx = rx+a, tx+b
			}
			pad := strings.Repeat(" ", r.IntN(3))
			lines = append(lines, fmt.Sprintf("%s%s: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0", pad, n, a, b))
		}
		if len(lines) == 0 {
			continue
		}
		s, e := Parse(withNetdev(strings.Join(lines, "\n")), time.Unix(100, 0), nil)
		if e != nil {
			t.Fatal(e)
		}
		if s.RX != rx || s.TX != tx || len(s.Interfaces) != len(want) {
			t.Fatalf("%v: totals %d/%d want %d/%d, %d interfaces want %d", names, s.RX, s.TX, rx, tx, len(s.Interfaces), len(want))
		}
		for n, w := range want {
			if got, ok := s.Interfaces[n]; !ok || got.RX != w.RX || got.TX != w.TX {
				t.Fatalf("%s: %+v want %+v", n, got, w)
			}
		}
	}
}

// Fix 96e8735 (socket owner). Property: ss and netstat rows name a process and a PID only when the line
// does; a socket of another user (no users:(...) / "-") has PID 0 and an empty name, never a made-up one.
func TestPropSocketOwnerIsNeverInvented(t *testing.T) {
	r := propRand()
	states := []string{"LISTEN", "ESTAB", "UNCONN", "TIME-WAIT"}
	for range 3000 {
		var ss, netstat []string
		type owner struct {
			pid  int
			name string
		}
		var want []owner
		for range 1 + r.IntN(5) {
			o := owner{}
			extra := ""
			switch r.IntN(3) {
			case 1:
				o = owner{1 + r.IntN(99999), []string{"nginx", "sshd", "node app", "中"}[r.IntN(4)]}
				extra = fmt.Sprintf(`users:(("%s",pid=%d,fd=3))`, o.name, o.pid)
			case 2:
				extra = "timer:(keepalive,1min,0)"
			}
			port := 1 + r.IntN(65535)
			ss = append(ss, fmt.Sprintf("tcp %s 0 128 10.0.0.1:%d 10.0.0.2:%d %s", states[r.IntN(len(states))], port, 1+r.IntN(65535), extra))
			pidProg := "-"
			if o.pid > 0 {
				o.name = strings.Fields(o.name)[0] // netstat's program column is one field
				pidProg = fmt.Sprintf("%d/%s", o.pid, o.name)
			}
			netstat = append(netstat, fmt.Sprintf("tcp 0 0 10.0.0.1:%d 10.0.0.2:%d ESTABLISHED %s", port, 1+r.IntN(65535), pidProg))
			want = append(want, o)
		}
		rows := ParseSS(strings.Join(ss, "\n"))
		nrows := ParseNetstat(strings.Join(netstat, "\n"))
		if len(rows) != len(want) || len(nrows) != len(want) {
			t.Fatalf("rows %d/%d want %d", len(rows), len(nrows), len(want))
		}
		for i, o := range want {
			if rows[i].PID != o.pid || (o.pid == 0) != (rows[i].Process == "") {
				t.Fatalf("ss %q: pid %d name %q", ss[i], rows[i].PID, rows[i].Process)
			}
			if nrows[i].PID != o.pid || nrows[i].Process != o.name {
				t.Fatalf("netstat %q: pid %d name %q", netstat[i], nrows[i].PID, nrows[i].Process)
			}
		}
	}
}

// Fix dbae263. Property: a full sample whose process section printed text but yields no process says why,
// quoting the section's first line; one that yields processes, or printed nothing, does not.
func TestPropEmptyProcessListIsExplained(t *testing.T) {
	r := propRand()
	junk := []string{"ps: unrecognized option: no-headers", "BusyBox v1.37.0 multi-call binary.", "", "   ", "Usage: ps [-o COL1,COL2=HEADER]", "error 中文"}
	for range 3000 {
		var lines []string
		procs := 0
		for range r.IntN(5) {
			if r.IntN(3) == 0 {
				procs++
				lines = append(lines, fmt.Sprintf("%d 1 root S 0 20 1.5 2.5 2048 4096 60 cmd %d", 1+r.IntN(1<<20), r.IntN(9)))
			} else {
				lines = append(lines, junk[r.IntN(len(junk))])
			}
		}
		section := strings.Join(lines, "\n")
		raw := strings.Replace(probe, "---NS_DISK---", "---NS_PROCESSES---\n"+section+"\n---NS_NETWORK_SS---\n---NS_DISK---", 1)
		s, e := Parse(raw, time.Now(), nil)
		if e != nil {
			t.Fatal(e)
		}
		var warned string
		for _, w := range s.Warnings {
			if strings.HasPrefix(w, "process list unavailable: ") {
				warned = strings.TrimPrefix(w, "process list unavailable: ")
			}
		}
		text := strings.TrimSpace(Sections(raw)["PROCESSES"])
		switch {
		case len(s.Processes) != procs:
			t.Fatalf("%q: %d processes want %d", section, len(s.Processes), procs)
		case procs == 0 && text != "":
			if warned == "" || warned != strings.SplitN(text, "\n", 2)[0] {
				t.Fatalf("%q: warning %q", section, warned)
			}
		case warned != "":
			t.Fatalf("%q: needless warning %q", section, warned)
		}
	}
}

// Invariant: the parsers never panic, whatever a remote prints (the probe output is untrusted).
func FuzzParse(f *testing.F) {
	f.Add(probe)
	f.Add(withNetdev("lo: 1 0 0 0 0 0 0 0 2\neth0: 3"))
	f.Add("---NS_CPUSTAT---\ncpu 1 2 3 4\n---NS_MEMINFO---\nMemTotal: 1\n---NS_NETDEV---\neth0: 1 0 0 0 0 0 0 0 2\n---NS_PROCESSES---\nx\n---NS_NETWORK_SS---\nLISTEN 0 0 :1 :2 users:((\"a\"")
	f.Fuzz(func(t *testing.T, raw string) {
		prev, _ := Parse(probe, time.Unix(1, 0), nil)
		s, _ := Parse(raw, time.Unix(2, 0), &prev)
		if math.IsNaN(s.CPUPercent) || s.CPUPercent < 0 || s.CPUPercent > 100 {
			t.Fatalf("cpu %v", s.CPUPercent)
		}
		ParseSS(raw)
		ParseNetstat(raw)
		ParseProcesses(raw)
	})
}

// Invariant: the parsers never panic on random line soup (a seeded search beyond the fuzz corpus), and a
// CPU percentage, when there is one, is within 0..100.
func TestPropParsersNeverPanic(t *testing.T) {
	r := propRand()
	parts := []string{"---NS_CPUSTAT---", "---NS_MEMINFO---", "---NS_NETDEV---", "---NS_NETCOUNTERS---", "---NS_PROCESSES---", "---NS_NETWORK_SS---", "---NS_NETWORK_NETSTAT---", "---NS_DISK---", "---NS_PROBE_END---",
		"cpu", "1", "-1", "18446744073709551616", "NaN", "Inf", ":", "lo:", "MemTotal:", "kB", "LISTEN", "tcp", "users:((\"", "pid=", "/", "[", "]", "%", "\n", " ", "\r", "\x1b[K"}
	prev, _ := Parse(probe, time.Unix(1, 0), nil)
	for range 20000 {
		var b strings.Builder
		for range r.IntN(40) {
			b.WriteString(parts[r.IntN(len(parts))])
			if r.IntN(3) == 0 {
				b.WriteByte(' ')
			}
		}
		s, _ := Parse(b.String(), time.Unix(2, 0), &prev)
		if s.HasDelta && (math.IsNaN(s.CPUPercent) || s.CPUPercent < 0 || s.CPUPercent > 100) {
			t.Fatalf("cpu %v from %q", s.CPUPercent, b.String())
		}
		ParseSS(b.String())
		ParseNetstat(b.String())
	}
}

// Invariant (History.Append's contract): points stay strictly increasing in time, at most HistoryLimit of
// them, and no value is NaN, infinite or negative; a sample at or before the last one is refused.
func TestPropHistoryIsOrderedBoundedAndClean(t *testing.T) {
	r := propRand()
	var h History
	at := time.Unix(1700000000, 0)
	weird := []float64{0, 1, 50, 100, -1, math.NaN(), math.Inf(1), math.Inf(-1), 1e300}
	for range 5000 {
		at = at.Add(time.Duration(r.IntN(5)-1) * time.Second)
		s := Snapshot{At: at, HasDelta: r.IntN(2) == 0, CPUPercent: weird[r.IntN(len(weird))], HasNetworkDelta: r.IntN(2) == 0,
			RXPerSecond: weird[r.IntN(len(weird))], TXPerSecond: weird[r.IntN(len(weird))], MemoryTotal: r.Uint64N(3), MemoryAvailable: r.Uint64N(5),
			Disks: []Disk{{Mount: "/", TotalKB: r.Uint64N(2), UsedPercent: weird[r.IntN(len(weird))]}}}
		var last time.Time
		if n := len(h.Points); n > 0 {
			last = h.Points[n-1].At
		}
		ok := h.Append(s)
		if ok != (last.IsZero() || at.After(last)) {
			t.Fatalf("append at %v after %v answered %v", at, last, ok)
		}
		if len(h.Points) > HistoryLimit {
			t.Fatal("history over its limit")
		}
		for i, p := range h.Points {
			if i > 0 && !p.At.After(h.Points[i-1].At) {
				t.Fatal("history out of order")
			}
			for k, v := range p.Values {
				if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
					t.Fatalf("%s = %v kept", k, v)
				}
			}
		}
	}
}

// Changelog rc2 ("monitor failures": 4a976b9, the monitor side). Property: Collect calls a server
// unsupported (ErrUnsupported, after which the UI stops sampling it) exactly when the probe refused it
// (exit status 44) or ran but printed nothing Parse can read; any other failure (another exit status, a
// dropped connection) is transient. Either way the original error stays wrapped.
func TestPropCollectClassifiesFailures(t *testing.T) {
	r := propRand()
	for range 2000 {
		var run answerRunner
		var want bool
		switch r.IntN(4) {
		case 0:
			status := []int{1, 2, 44, 127, 255}[r.IntN(5)]
			run.err, want = fmt.Errorf("run: %w", exitStatus(status)), status == notLinux
		case 1:
			run.err = errors.New("connection lost") // with or without output: "remote output exceeds limit" has some
			run.out = []byte(strings.Repeat("x", r.IntN(2)))
		case 2:
			run.out, want = []byte(strings.Repeat("garbage\n", r.IntN(4))+"---NS_INFO---\nno /proc here\n---NS_PROBE_END---"), true
		default:
			run.out = []byte(probe)
		}
		_, e := Collect(context.Background(), run, nil, r.IntN(2) == 0)
		if errors.Is(e, ErrUnsupported) != want {
			t.Fatalf("%+v: %v (unsupported=%v)", run, e, want)
		}
		if run.err != nil && !errors.Is(e, run.err) {
			t.Fatalf("%v lost %v", e, run.err)
		}
	}
}
