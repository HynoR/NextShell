package oscscan

import (
	"slices"
	"time"
)

// HistoryKeep is how many finished commands a Tracker keeps.
const HistoryKeep = 100

// Command is a command the shell marked: its line (empty when the shell sent none, as for one left out of
// its history), when it ran and how it ended.
type Command struct {
	Line       string
	Start, End time.Time
	Exit       int
	HasExit    bool // the shell reported the exit code
}

// State is what a Tracker knows of a session's shell.
type State struct {
	Integrated bool     // the shell has marked a prompt (OSC 133): command events are to be had
	Cwd        string   // the last directory the shell reported (OSC 7), "" before any
	Alt        bool     // a full-screen program has the screen
	Running    *Command // the command running now, nil at the prompt
	History    []Command
	Version    uint64 // changes whenever anything above does
}

// Tracker follows a session's shell from its output. It is not safe for concurrent use.
type Tracker struct {
	scan  Scanner
	state State
	Now   func() time.Time // time.Now when nil
}

// Write scans output the terminal received and updates the state.
func (t *Tracker) Write(p []byte) { t.scan.Write(p, t.apply) }

// Alt reports whether a full-screen program has the screen.
func (t *Tracker) Alt() bool { return t.state.Alt }

// State returns a copy of the state.
func (t *Tracker) State() State {
	s := t.state
	s.History = slices.Clone(s.History)
	if s.Running != nil {
		r := *s.Running
		s.Running = &r
	}
	return s
}

func (t *Tracker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tracker) apply(e Event) {
	s := &t.state
	switch e.Kind {
	case AltScreen:
		if s.Alt == e.On {
			return
		}
		s.Alt = e.On
	case Cwd:
		if s.Cwd == e.Text {
			return
		}
		s.Cwd = e.Text
	case PromptStart:
		s.Integrated = true
		t.finish(0, false) // a prompt after C with no D: the command ended, how is not known
	case InputStart:
		if s.Integrated {
			return
		}
		s.Integrated = true
	case CommandStart:
		s.Integrated = true
		t.finish(0, false)
		s.Running = &Command{Line: e.Text, Start: t.now()}
	case CommandEnd:
		if s.Running == nil { // an empty line or Ctrl+C at the prompt: no command ran
			return
		}
		t.finish(e.Exit, e.HasExit)
	}
	s.Version++
}

// finish moves the running command, if any, to the history.
func (t *Tracker) finish(exit int, hasExit bool) {
	s := &t.state
	if s.Running == nil {
		return
	}
	c := *s.Running
	c.End, c.Exit, c.HasExit = t.now(), exit, hasExit
	s.Running = nil
	if len(s.History) >= HistoryKeep {
		s.History = slices.Delete(s.History, 0, len(s.History)-HistoryKeep+1)
	}
	s.History = append(s.History, c)
}
