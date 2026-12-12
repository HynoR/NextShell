package oscscan

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func scanAll(chunks ...string) []Event {
	var s Scanner
	var got []Event
	for _, c := range chunks {
		s.Write([]byte(c), func(e Event) { got = append(got, e) })
	}
	return got
}

// Every way of splitting a stream gives the same events: the scanner keeps its place across writes.
func TestScannerFindsSequencesSplitAnywhere(t *testing.T) {
	stream := "user@host:~$ \x1b]133;B\x07ls\r\n" +
		"\x1b]133;C;cmdline_url=ls%20-l%3B%20echo%20%E4%B8%AD\x1b\\" +
		"total 0\r\n" +
		"\x1b]133;D;2;aid=7\x07\x1b]133;A;cl=line\x07\x1b]7;file://box/home/u/%E4%B8%AD%20dir\x07" +
		"\x1b[?1049h\x1b[?1049;2004l"
	want := []Event{
		{Kind: InputStart},
		{Kind: CommandStart, Text: "ls -l; echo 中"},
		{Kind: CommandEnd, Exit: 2, HasExit: true},
		{Kind: PromptStart},
		{Kind: Cwd, Text: "/home/u/中 dir"},
		{Kind: AltScreen, On: true},
		{Kind: AltScreen, On: false},
	}
	if got := scanAll(stream); !reflect.DeepEqual(got, want) {
		t.Fatalf("whole: %#v", got)
	}
	for cut := 1; cut < len(stream); cut++ {
		if got := scanAll(stream[:cut], stream[cut:]); !reflect.DeepEqual(got, want) {
			t.Fatalf("cut at %d (%q|%q): %#v", cut, stream[:cut], stream[cut:], got)
		}
	}
	bytes := make([]string, len(stream))
	for i := range stream {
		bytes[i] = stream[i : i+1]
	}
	if got := scanAll(bytes...); !reflect.DeepEqual(got, want) {
		t.Fatalf("byte by byte: %#v", got)
	}
}

func TestScannerMarks(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []Event
	}{
		{"\x1b]133;D\x07", []Event{{Kind: CommandEnd}}}, // bare D: exit unknown
		{"\x1b]133;D;-1\x07", []Event{{Kind: CommandEnd, Exit: -1, HasExit: true}}},
		{"\x1b]133;D;x\x07", []Event{{Kind: CommandEnd}}},
		{"\x1b]133;C\x07", []Event{{Kind: CommandStart}}},
		{"\x1b]133;C;aid=1;cmdline=echo a;b\x07", []Event{{Kind: CommandStart, Text: "echo a;b"}}},
		{"\x1b]133;C;cmdline_url=a%1Bb%0Ac\x07", []Event{{Kind: CommandStart, Text: "ab\nc"}}}, // controls dropped
		{"\x1b]133;C;cmdline_url=%zz\x07", []Event{{Kind: CommandStart}}},
		{"\x1b]133;P;k=s\x07\x1b]133;Z\x07\x1b]133;AB\x07\x1b]133\x07\x1b]133;\x07", nil}, // unknown or malformed
		{"\x1b]1337;CurrentDir=/x\x07\x1b]2;title\x07\x1b]52;c;aGk=\x07", nil},            // OSCs not read
		{"\x1b]7;file://h\x07\x1b]7;http://h/x\x07\x1b]7;relative\x07", nil},
		{"\x1b]7;kitty-shell-cwd://h/tmp\x07", []Event{{Kind: Cwd, Text: "/tmp"}}},
		{"\x1b]7;file:///a%2\x07", []Event{{Kind: Cwd, Text: "/a%2"}}}, // bad escape: taken as it is
		{"\x1b[?25l\x1b[?47h\x1b[?1047l\x1b[1049h\x1b[?2004h", []Event{{Kind: AltScreen, On: true}, {Kind: AltScreen, On: false}}},
	} {
		if got := scanAll(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

// What is not a complete sequence never makes one: aborted OSCs, control strings, oversized payloads.
func TestScannerIgnoresBrokenAndForeignSequences(t *testing.T) {
	for _, in := range []string{
		"\x1b]133;A",                       // never terminated
		"\x1b]133;A\x18",                   // CAN aborts
		"\x1b]133;A\x1a",                   // SUB aborts
		"\x1b]133;A\x1b[0m",                // ESC that is not ST aborts
		"\x1bPq\x1b]133;A\x07\x1b\\",       // inside a DCS
		"\x1b_Gf=100;\x1b]133;A\x07\x1b\\", // inside an APC (Kitty graphics)
		"\x1b]133;C;cmdline=" + strings.Repeat("x", MaxOSC) + "\x07",
		"\x1b[" + strings.Repeat("1;", maxCSI) + "?1049h", // runaway CSI: dropped, the rest is text
		"\x9d133;A\x07", // 8-bit C1 is UTF-8 text here
	} {
		if got := scanAll(in); len(got) != 0 {
			t.Errorf("%q: %#v", in, got)
		}
	}
	// After an aborted or oversized sequence the next one is found.
	got := scanAll("\x1b]133;C;cmdline="+strings.Repeat("x", MaxOSC+10)+"\x07", "\x1b]133;A\x1b", "]133;B\x07")
	if !reflect.DeepEqual(got, []Event{{Kind: InputStart}}) {
		t.Fatalf("%#v", got)
	}
	got = scanAll("\x1b]52;c;" + strings.Repeat("A", 4<<20) + "\x07\x1b]133;A\x07")
	if !reflect.DeepEqual(got, []Event{{Kind: PromptStart}}) {
		t.Fatalf("%#v", got)
	}
}

// The alternate-screen cases the recorder's own tracking used to cover.
func TestTrackerAltScreen(t *testing.T) {
	var tr Tracker
	for _, step := range []struct {
		chunk string
		want  bool
	}{
		{"user@host:~$ vim x\r\n", false},
		{"\x1b[?1049h\x1b[22;0;0t\x1b[1;24r", true},
		{"-- INSERT --", true},
		{"\x1b[?1049l", false},
		{"\x1b[?47h", true}, {"\x1b[?47l", false},
		{"\x1b[?1047h", true}, {"\x1b[?1047l", false},
		{"\x1b[?25l\x1b[?1049;2004h", true},
		{"\x1b[?1049", true}, {"l", false},
		{"abc\x1b", false}, {"[?10", false}, {"49h", true},
		{"\x1b[?2004h\x1b[?1h", true},
		{"\x1b[?1049l\x1b[?1049h", true},
	} {
		tr.Write([]byte(step.chunk))
		if tr.Alt() != step.want {
			t.Fatalf("after %q: alt=%v, want %v", step.chunk, tr.Alt(), step.want)
		}
	}
}

func TestTrackerCommands(t *testing.T) {
	clock := time.Unix(1000, 0)
	tr := Tracker{Now: func() time.Time { clock = clock.Add(time.Second); return clock }}
	write := func(s string) { tr.Write([]byte(s)) }

	write("plain output, no shell integration\r\n")
	if s := tr.State(); s.Integrated || s.Running != nil || s.Version != 0 {
		t.Fatalf("%+v", s)
	}
	write("\x1b]133;D;0\x07\x1b]133;A\x07$ \x1b]133;B\x07") // first prompt after sourcing: a D for nothing
	if s := tr.State(); !s.Integrated || s.Running != nil || len(s.History) != 0 {
		t.Fatalf("%+v", s)
	}
	write("\x1b]133;C;cmdline_url=make\x07building…")
	s := tr.State()
	if s.Running == nil || s.Running.Line != "make" {
		t.Fatalf("%+v", s)
	}
	s.Running.Line = "changed" // State is a copy
	write("\x1b]133;D;2\x07\x1b]133;A\x07")
	s = tr.State()
	if s.Running != nil || len(s.History) != 1 {
		t.Fatalf("%+v", s)
	}
	if c := s.History[0]; c.Line != "make" || c.Exit != 2 || !c.HasExit || c.End.Sub(c.Start) != time.Second {
		t.Fatalf("%+v", c)
	}
	write("\x1b]133;D;130\x07\x1b]133;A\x07") // Ctrl+C at the prompt: no command
	write("\x1b]133;C\x07\x1b]133;A\x07")     // a shell that sends no D: ended, exit unknown
	s = tr.State()
	if len(s.History) != 2 || s.History[1].HasExit || s.History[1].Line != "" {
		t.Fatalf("%+v", s.History)
	}
	for range HistoryKeep + 5 {
		write("\x1b]133;C;cmdline=x\x07\x1b]133;D;0\x07")
	}
	if s = tr.State(); len(s.History) != HistoryKeep || s.History[0].Line != "x" {
		t.Fatalf("history kept %d", len(s.History))
	}
	v := s.Version
	write("\x1b]7;file://h/srv\x07")
	write("\x1b]7;file://h/srv\x07")
	if s = tr.State(); s.Cwd != "/srv" || s.Version != v+1 {
		t.Fatalf("%+v", s)
	}
}
