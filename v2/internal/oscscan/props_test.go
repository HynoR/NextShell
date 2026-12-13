package oscscan

import (
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// pieces are the fragments random streams are built of: whole sequences the scanner reads, sequences it
// skips, broken ones and plain output.
var pieces = []string{
	"ls -l\r\n", "中文 output\r\n", "$ ", "\x1b]133;A\x07", "\x1b]133;B\x1b\\", "\x1b]133;C\x07", "\x1b]133;C;cmdline_url=ls%20-l\x07",
	"\x1b]133;C;cmdline=echo hi\x07", "\x1b]133;D\x07", "\x1b]133;D;0\x07", "\x1b]133;D;130;aid=1\x1b\\", "\x1b]7;file://h/home/u\x07",
	"\x1b]7;file://h/tmp/%E4%B8%AD%20d\x1b\\", "\x1b]7;kitty-shell-cwd://h/srv\x07", "\x1b]7;file://h/a%00b\x07", "\x1b[?1049h", "\x1b[?1049l",
	"\x1b[?47;1h", "\x1b[31m", "\x1b[2J", "\x1b]0;title\x07", "\x1b]1337;x\x07", "\x1bP+q\x1b\\", "\x1b_apc\x1b\\", "\x1b]133;", "\x1b]7;fi",
	"\x1b", "\x18", "\x1a", "\x07", "\x1b[", "\x1b]", "\x1b\x1b]133;A\x07", "\x1b]133;Z\x07", "\x1b]133;AB\x07", strings.Repeat("x", 100),
}

func randomStream(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(30) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func eventsOf(stream string, cuts []int) []Event {
	var s Scanner
	var got []Event
	emit := func(e Event) { got = append(got, e) }
	prev := 0
	for _, c := range cuts {
		s.Write([]byte(stream[prev:c]), emit)
		prev = c
	}
	s.Write([]byte(stream[prev:]), emit)
	return got
}

// Invariant (Scanner's contract): the events do not depend on how the stream is split into writes, down to
// one byte at a time; a sequence split anywhere, in the middle of a UTF-8 character too, is still found.
func TestPropEventsIndependentOfSplits(t *testing.T) {
	r := propRand()
	for range 3000 {
		stream := randomStream(r)
		whole := eventsOf(stream, nil)
		var cuts []int
		for i := 1; i < len(stream); i++ {
			if r.IntN(4) == 0 {
				cuts = append(cuts, i)
			}
		}
		if got := eventsOf(stream, cuts); !reflect.DeepEqual(got, whole) {
			t.Fatalf("%q split at %v: %v, whole: %v", stream, cuts, got, whole)
		}
		bytewise := make([]int, 0, len(stream))
		for i := 1; i < len(stream); i++ {
			bytewise = append(bytewise, i)
		}
		if got := eventsOf(stream, bytewise); !reflect.DeepEqual(got, whole) {
			t.Fatalf("%q byte by byte: %v, whole: %v", stream, got, whole)
		}
	}
}

// Invariant: what an event carries from the remote is clean: a command line has no control characters
// but newline and tab, a directory is absolute and has no NUL, and an exit code is only claimed with one.
func TestPropEventTextIsClean(t *testing.T) {
	r := propRand()
	for range 3000 {
		stream := randomStream(r)
		// Splice in raw random bytes, controls included, as a command line and a directory.
		raw := make([]byte, r.IntN(20))
		for i := range raw {
			raw[i] = byte(r.IntN(256))
		}
		stream += "\x1b]133;C;cmdline=" + string(raw) + "\x07\x1b]7;file://h/" + string(raw) + "\x07"
		for _, e := range eventsOf(stream, nil) {
			switch e.Kind {
			case CommandStart:
				for _, c := range e.Text {
					if c < 0x20 && c != '\n' && c != '\t' || c == 0x7f || c >= 0x80 && c < 0xa0 {
						t.Fatalf("control %q in command line %q", c, e.Text)
					}
				}
			case Cwd:
				if !strings.HasPrefix(e.Text, "/") || strings.ContainsRune(e.Text, 0) {
					t.Fatalf("cwd %q", e.Text)
				}
			case CommandEnd:
				if !e.HasExit && e.Exit != 0 {
					t.Fatalf("exit %d without HasExit", e.Exit)
				}
			}
		}
	}
}

// Invariant: an OSC payload is bounded: a sequence longer than MaxOSC is skipped whole and the scanner's
// buffer never grows past it, so a remote cannot make it hold unbounded memory.
func TestPropOSCBufferIsBounded(t *testing.T) {
	r := propRand()
	for range 50 {
		var s Scanner
		n := MaxOSC + r.IntN(3*MaxOSC)
		var got []Event
		emit := func(e Event) { got = append(got, e) }
		s.Write([]byte("\x1b]7;file://h/"), emit)
		chunk := []byte(strings.Repeat("a", 1+r.IntN(4000)))
		for written := 0; written < n; written += len(chunk) {
			s.Write(chunk, emit)
			if len(s.body) > MaxOSC {
				t.Fatalf("buffer %d > MaxOSC", len(s.body))
			}
		}
		s.Write([]byte("\x07\x1b]133;A\x07"), emit)
		if len(got) != 1 || got[0].Kind != PromptStart {
			t.Fatalf("an over-long OSC was not skipped whole: %v", got)
		}
	}
}

// sameHistory compares two histories by length and their ends: a Tracker only appends at the end and
// drops from the front, so that tells whether one changed (a full comparison per event is too slow).
func sameHistory(a, b []Command) bool {
	return len(a) == len(b) && (len(a) == 0 || a[0] == b[0] && a[len(a)-1] == b[len(b)-1])
}

// sameState reports whether two states agree on everything but Version.
func sameState(a, b State) bool {
	return a.Integrated == b.Integrated && a.Cwd == b.Cwd && a.Alt == b.Alt && sameHistory(a.History, b.History) &&
		(a.Running == nil) == (b.Running == nil) && (a.Running == nil || *a.Running == *b.Running)
}

// Invariant: a Tracker fed any stream meets each event's postcondition, stated per event rather than by a
// copy of apply: a directory or alternate-screen event sets that field; A, B and C mark the shell
// integrated; a prompt (A) leaves no command running; C starts the command it names, first moving one still
// running to the history unreported; D ends the running command with its exit (and changes nothing at the
// prompt). The history holds at most HistoryKeep commands in the order they ended, each ending after it
// started. Version never goes back, moves by at most one per event, and moves whenever the state does (it
// also moves on every prompt, changed or not: State's comment promises only the first direction). State()
// is a copy the caller cannot alter.
func TestPropTrackerPostconditions(t *testing.T) {
	r := propRand()
	for range 25 {
		clock := time.Unix(0, 0)
		tr := &Tracker{Now: func() time.Time { clock = clock.Add(time.Second); return clock }}
		for range 150 + r.IntN(250) { // a hundred commands or more: the history fills
			var events []Event
			var s Scanner
			s.Write([]byte(randomStream(r)), func(e Event) { events = append(events, e) })
			for _, e := range events {
				before := tr.State()
				tr.apply(e)
				after := tr.State()
				fail := func(what string) { t.Fatalf("event %+v: %s\nbefore %+v\nafter  %+v", e, what, before, after) }
				if after.Version < before.Version || after.Version > before.Version+1 {
					fail("version moved by more than one or backwards")
				}
				if !sameState(before, after) && after.Version == before.Version {
					fail("state changed without a new version")
				}
				if len(after.History) > HistoryKeep {
					fail("history over HistoryKeep")
				}
				for i, c := range after.History {
					if c.End.Before(c.Start) || i > 0 && c.End.Before(after.History[i-1].End) {
						fail("history out of end order")
					}
				}
				// What the event leaves unchanged.
				if e.Kind != Cwd && after.Cwd != before.Cwd || e.Kind != AltScreen && after.Alt != before.Alt {
					fail("a field the event does not name changed")
				}
				ended := func(exit int, has bool) {
					if before.Running == nil {
						if !sameHistory(after.History, before.History) {
							fail("history changed with no command running")
						}
						return
					}
					last := after.History[len(after.History)-1]
					if last.Line != before.Running.Line || !last.Start.Equal(before.Running.Start) || last.Exit != exit || last.HasExit != has {
						fail("the running command did not end in the history as reported")
					}
					if len(before.History) < HistoryKeep && len(after.History) != len(before.History)+1 {
						fail("history did not grow by one")
					}
				}
				switch e.Kind {
				case Cwd:
					if after.Cwd != e.Text {
						fail("cwd not set")
					}
				case AltScreen:
					if after.Alt != e.On {
						fail("alt not set")
					}
				case PromptStart:
					if !after.Integrated || after.Running != nil {
						fail("prompt left a command running or the shell unmarked")
					}
					ended(0, false)
				case InputStart:
					if !after.Integrated || !reflect.DeepEqual(after.Running, before.Running) {
						fail("input start changed the running command")
					}
				case CommandStart:
					if !after.Integrated || after.Running == nil || after.Running.Line != e.Text {
						fail("command start did not start the command it names")
					}
					ended(0, false)
				case CommandEnd:
					if after.Running != nil {
						fail("command end left a command running")
					}
					ended(e.Exit, e.HasExit)
					if before.Running == nil && !sameState(before, after) {
						fail("command end at the prompt changed the state")
					}
				}
			}
			// The copy is the caller's.
			st := tr.State()
			if len(st.History) > 0 {
				st.History[0].Line = "changed"
				if tr.State().History[0].Line == "changed" {
					t.Fatal("State shares its history")
				}
			}
			if st.Running != nil {
				st.Running.Line = "changed"
				if tr.State().Running.Line == "changed" {
					t.Fatal("State shares its running command")
				}
			}
		}
	}
}

func FuzzScanner(f *testing.F) {
	for _, p := range pieces {
		f.Add(p, 1)
	}
	f.Fuzz(func(t *testing.T, stream string, cut int) {
		whole := eventsOf(stream, nil)
		if len(stream) > 0 {
			c := (cut%len(stream) + len(stream)) % len(stream)
			if got := eventsOf(stream, []int{c}); !reflect.DeepEqual(got, whole) {
				t.Fatalf("%q cut at %d", stream, c)
			}
		}
		var tr Tracker
		tr.Write([]byte(stream))
	})
}
