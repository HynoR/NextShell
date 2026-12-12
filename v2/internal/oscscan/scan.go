// Package oscscan watches a remote shell's output for the few control sequences the app acts on: OSC 133
// (prompt and command marks), OSC 7 (working directory) and the alternate screen. It only reads: the bytes
// still go to the terminal, which draws them and consumes the sequences. The terminal plugin does not report
// these as events, so the app follows them in the stream itself.
package oscscan

import (
	"net/url"
	"strconv"
	"strings"
)

// Kind is what an Event reports.
type Kind uint8

const (
	PromptStart  Kind = iota + 1 // OSC 133;A: a prompt starts
	InputStart                   // OSC 133;B: the prompt ends, the command line starts
	CommandStart                 // OSC 133;C: a command runs; Text is its line when the shell sent one
	CommandEnd                   // OSC 133;D: the command ended; Exit when HasExit
	Cwd                          // OSC 7: Text is the absolute path
	AltScreen                    // CSI ? 47/1047/1049 h or l: On is whether a full-screen program has the screen
)

// Event is one sequence the scanner found.
type Event struct {
	Kind    Kind
	Text    string
	Exit    int
	HasExit bool
	On      bool
}

const (
	// MaxOSC bounds the payload of an OSC the scanner keeps; a longer one is skipped whole. A command line
	// the shell scripts send is at most 2048 characters, percent-encoded.
	MaxOSC = 8 << 10
	maxCSI = 64
)

const (
	ground = iota
	escape
	osc
	oscEscape
	csi
	str // DCS, APC, PM, SOS: skipped up to ST
	strEscape
)

// Scanner finds events in a stream written to it in pieces of any size: a sequence split over writes is
// still found. The zero value is ready.
type Scanner struct {
	state    uint8
	num      int  // the OSC's number so far
	numDone  bool // past the number's ';'
	keep     bool // the OSC is one the scanner reads
	overflow bool
	body     []byte
	csi      []byte
}

// Write scans p and calls emit for each event, in order.
func (s *Scanner) Write(p []byte, emit func(Event)) {
	for _, b := range p {
		if b == 0x18 || b == 0x1a { // CAN, SUB abort any sequence
			s.state = ground
			continue
		}
		switch s.state {
		case ground:
			if b == 0x1b {
				s.state = escape
			}
		case escape:
			s.escape(b)
		case osc:
			switch b {
			case 0x07:
				s.finishOSC(emit)
				s.state = ground
			case 0x1b:
				s.state = oscEscape
			default:
				s.oscByte(b)
			}
		case oscEscape:
			if b == '\\' {
				s.finishOSC(emit)
				s.state = ground
			} else {
				s.escape(b) // ESC aborted the OSC and starts a new sequence
			}
		case csi:
			switch {
			case b == 0x1b:
				s.state = escape
			case b >= 0x40 && b <= 0x7e:
				s.finishCSI(b, emit)
				s.state = ground
			case b >= 0x20:
				if len(s.csi) >= maxCSI {
					s.state = ground
				} else {
					s.csi = append(s.csi, b)
				}
			} // other C0 controls run inside a CSI without ending it
		case str:
			if b == 0x1b {
				s.state = strEscape
			}
		case strEscape:
			switch b {
			case '\\':
				s.state = ground
			case 0x1b:
			default:
				s.state = str
			}
		}
	}
}

func (s *Scanner) escape(b byte) {
	s.state = ground
	switch b {
	case ']':
		s.state, s.num, s.numDone, s.keep, s.overflow, s.body = osc, 0, false, false, false, s.body[:0]
	case '[':
		s.state, s.csi = csi, s.csi[:0]
	case 'P', '_', '^', 'X':
		s.state = str
	case 0x1b:
		s.state = escape
	}
}

func (s *Scanner) oscByte(b byte) {
	if !s.numDone {
		switch {
		case b >= '0' && b <= '9' && s.num < 1e6:
			s.num = s.num*10 + int(b-'0')
		case b == ';':
			s.numDone, s.keep = true, s.num == 7 || s.num == 133
		default:
			s.numDone = true // not a number we read: skip the rest
		}
		return
	}
	if !s.keep || s.overflow {
		return
	}
	if len(s.body) >= MaxOSC {
		s.overflow, s.body = true, s.body[:0]
		return
	}
	s.body = append(s.body, b)
}

func (s *Scanner) finishOSC(emit func(Event)) {
	if !s.keep || s.overflow {
		return
	}
	body := string(s.body)
	switch s.num {
	case 7:
		if path, ok := cwdOf(body); ok {
			emit(Event{Kind: Cwd, Text: path})
		}
	case 133:
		if e, ok := mark(body); ok {
			emit(e)
		}
	}
}

func (s *Scanner) finishCSI(final byte, emit func(Event)) {
	if final != 'h' && final != 'l' || len(s.csi) == 0 || s.csi[0] != '?' {
		return
	}
	for _, mode := range strings.Split(string(s.csi[1:]), ";") {
		switch mode {
		case "47", "1047", "1049":
			emit(Event{Kind: AltScreen, On: final == 'h'})
		}
	}
}

// mark reads an OSC 133 payload: a letter, then options after ';' that other shells' scripts add
// (aid=, cl=, k=…), which are ignored except the command line of C and the exit code of D.
func mark(body string) (Event, bool) {
	if body == "" || len(body) > 1 && body[1] != ';' {
		return Event{}, false
	}
	var rest string
	if len(body) > 2 {
		rest = body[2:]
	}
	switch body[0] {
	case 'A':
		return Event{Kind: PromptStart}, true
	case 'B':
		return Event{Kind: InputStart}, true
	case 'C':
		return Event{Kind: CommandStart, Text: commandLine(rest)}, true
	case 'D':
		e := Event{Kind: CommandEnd}
		first, _, _ := strings.Cut(rest, ";")
		if n, err := strconv.Atoi(first); err == nil {
			e.Exit, e.HasExit = n, true
		}
		return e, true
	}
	return Event{}, false
}

// commandLine finds the command line in C's options, as kitty's scripts send it: cmdline_url= percent-encoded,
// or cmdline= raw to the end of the payload. The text keeps no control characters.
func commandLine(options string) string {
	for options != "" {
		if raw, ok := strings.CutPrefix(options, "cmdline="); ok {
			return clean(raw)
		}
		var option string
		option, options, _ = strings.Cut(options, ";")
		if enc, ok := strings.CutPrefix(option, "cmdline_url="); ok {
			if line, err := url.PathUnescape(enc); err == nil {
				return clean(line)
			}
			return ""
		}
	}
	return ""
}

// clean drops control characters other than newlines and tabs from text a remote shell sent.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, strings.TrimRight(s, "\n"))
}

// cwdOf reads OSC 7's file://host/path (or kitty's kitty-shell-cwd://) into the absolute path.
func cwdOf(body string) (string, bool) {
	rest, ok := strings.CutPrefix(body, "file://")
	if !ok {
		if rest, ok = strings.CutPrefix(body, "kitty-shell-cwd://"); !ok {
			return "", false
		}
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", false
	}
	path := rest[slash:]
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
	if strings.ContainsAny(path, "\x00") {
		return "", false
	}
	return path, true
}
