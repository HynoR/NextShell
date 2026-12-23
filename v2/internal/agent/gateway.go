// Package agent is the UI-independent policy boundary for local MCP clients.
package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Host struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Username string   `json:"username"`
	Tags     []string `json:"tags"`
}
type Session struct {
	ID           string `json:"id"`
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`     // the connection's name; empty for a local terminal
	Host         string `json:"host"`     // empty for a local terminal
	Encoding     string `json:"encoding"` // the host's text encoding; empty for a local terminal
	Title        string `json:"title"`
	Local        bool   `json:"local"`
	CWD          string `json:"cwd"`
	Cols         int    `json:"cols"`
	Rows         int    `json:"rows"`
	Connected    bool   `json:"connected"`
}
type Command struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Command     string `json:"command"`
	Group       string `json:"group,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	AppendCR    *bool  `json:"appendCr,omitempty"`
}
type ExecResult struct {
	SessionID string `json:"sessionId"`
	Mode      string `json:"mode"` // "foreground" (typed into the tab) or "background" (a separate channel)
	Output    string `json:"output"`
	Stderr    string `json:"stderr"` // background only: the foreground tab mixes both streams into output
	ExitCode  *int   `json:"exitCode"`
	ActualCWD string `json:"actualCwd"`
	Truncated bool   `json:"truncated"` // output or stderr passed the size cap; the first part is kept
	// WaitTimedOut: a foreground command did not end within timeoutSec. It may still be running in the
	// tab; exitCode is null and output is what the tab printed so far.
	WaitTimedOut bool `json:"waitTimedOut,omitempty"`
}

// Exit is an exit code as ExecResult carries it.
func Exit(code int) *int { return &code }

// Exec modes, the user's choice in NextShell (Backend.ExecMode).
const (
	ExecForeground = "foreground"
	ExecBackground = "background"
)

// ShellState is what a session's output told of its shell (OSC 133 marks, OSC 7 directory).
type ShellState struct {
	Integrated bool   // the shell marks its prompts and commands
	Alt        bool   // a full-screen program has the screen
	Running    bool   // a marked command has started and not ended
	Line       string // the running command's line, when the shell sent it
	Cwd        string
	// Last is the most recently finished command.
	Last *FinishedCommand
}
type FinishedCommand struct {
	End     time.Time
	Exit    int
	HasExit bool
}

// Output is what a session received after a cursor (the total number of bytes received so far).
type Output struct {
	Data      string // raw terminal output after the cursor
	Cursor    int64  // total bytes received
	Lost      bool   // the cursor was older than what is kept
	Supported bool   // false for local shells, which have no output stream
	Alt       bool   // the program in the session is using the alternate screen (vim, tmux, htop)
}

// UserAction is the callback Open uses when the connection needs a decision from the user
// (one of the Reason constants): call it before showing the dialog and the returned function once the
// user answered.
type UserAction func(reason string) (done func())

// Why the user has to act. ReasonPasswordRejected is a password prompt that follows the server
// rejecting the password saved for the host; agents see it as "password" plus savedPasswordRejected.
const (
	ReasonHostKey          = "host_key"
	ReasonHostKeyChanged   = "host_key_changed"
	ReasonPassword         = "password"
	ReasonPasswordRejected = "password_rejected"
	ReasonOTP              = "otp"
)

type Backend interface {
	Hosts() ([]Host, error)
	Sessions() []Session
	// Closed reports whether id belonged to a session that was closed recently.
	Closed(id string) bool
	Commands() ([]Command, error)
	// Workspaces lists the cloud workspace ids a command may be saved into.
	Workspaces() ([]string, error)
	SaveCommand(Command) (Command, error)
	Read(string) (string, error)
	// Output returns what the session received after cursor since; since < 0 only reports the cursor.
	Output(id string, since int64) (Output, error)
	Exec(context.Context, string, string) (ExecResult, error)
	// ExecMode is how exec runs, as the user chose: ExecForeground or ExecBackground.
	ExecMode() string
	// Shell reports what the session's output told of its shell; ok is false for a local shell.
	Shell(id string) (state ShellState, ok bool)
	// Control types data into the session as if the user did; ErrUserTyping while the user is typing there.
	Control(string, string) error
	Focus(string) error
	Close(string) error
	// Open connects to a saved host and returns the session id. The gateway gives it a context that
	// outlives the MCP request, so a dialog the user answers later still completes the connection.
	Open(ctx context.Context, host string, userAction UserAction) (string, error)
}
type WaitFor struct {
	Pattern    string `json:"pattern"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
	On         string `json:"on,omitempty"` // "stream" (default) or "screen"
}
type Arguments struct {
	Target         string      `json:"target,omitempty"`
	Query          string      `json:"query,omitempty"`
	Command        string      `json:"command,omitempty"`
	Name           string      `json:"name,omitempty"`
	Group          *string     `json:"group,omitempty"`
	ID             string      `json:"id,omitempty"`
	WorkspaceID    string      `json:"workspaceId,omitempty"`
	AppendCR       *bool       `json:"appendCr,omitempty"`
	Signal         string      `json:"signal,omitempty"`
	RequestID      string      `json:"requestId,omitempty"`
	Reason         string      `json:"reason,omitempty"`
	AllowSensitive bool        `json:"allowSensitive,omitempty"`
	TimeoutSec     int         `json:"timeoutSec,omitempty"`
	Limit          int         `json:"limit,omitempty"`
	Offset         int         `json:"offset,omitempty"`
	Mode           string      `json:"mode,omitempty"`
	Lines          int         `json:"lines,omitempty"`
	StripANSI      *bool       `json:"stripAnsi,omitempty"`
	Text           string      `json:"text,omitempty"`
	Keys           []string    `json:"keys,omitempty"`
	Input          []InputItem `json:"input,omitempty"`
	WaitFor        *WaitFor    `json:"waitFor,omitempty"`
	SinceCursor    string      `json:"sinceCursor,omitempty"`
	Path           string      `json:"path,omitempty"`
	Direction      string      `json:"direction,omitempty"`
	LocalName      string      `json:"localName,omitempty"`
	Overwrite      bool        `json:"overwrite,omitempty"`
}
type ToolError struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	RetryAfterMs int    `json:"retryAfterMs,omitempty"` // rate_limited only
}
type Result struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *ToolError `json:"error,omitempty"`
}

var messages = map[string]string{
	"invalid_argument":     "Invalid tool arguments",
	"not_found":            "No such session, host or request",
	"forbidden":            "Agent access halted or command blocked",
	"consent_required":     "Sensitive file or environment access requires explicit user consent",
	"denied":               "The user declined this request; do not retry",
	"unavailable":          "Capability unavailable",
	"timeout":              "Operation timed out",
	"internal":             "The operation failed",
	"busy":                 "This session is busy",
	"disconnected":         "The session is disconnected or was closed",
	"cwd_missing":          "The session's working directory is gone; nothing was run",
	"auth_failed":          "Authentication failed",
	"host_key":             "The host key was not trusted or has changed",
	"refused":              "The connection was refused",
	"unreachable":          "The host is unreachable",
	"user_action_required": "The user has to act in NextShell",
	"rate_limited":         "Too many calls from this client; nothing was done, wait retryAfterMs before the next one",
	"user_typing":          "The user is typing in this tab; try again shortly",
}

// CodedError carries a stable tool error code from the backend.
type CodedError struct {
	C   string
	Err error
}

func (e *CodedError) Error() string { return e.Err.Error() }
func (e *CodedError) Unwrap() error { return e.Err }

// Coded tags err with an error code from the tool error model.
func Coded(code string, err error) error { return &CodedError{C: code, Err: err} }

// ErrUserTyping is returned by Backend.Control while the user is typing in the session.
var ErrUserTyping = Coded("user_typing", errors.New("the user pressed a key in this tab within the last 3 seconds"))

// fail answers with an error code and a short, redacted cause.
func fail(code string, cause ...string) Result {
	msg := messages[code]
	if len(cause) > 0 && cause[0] != "" {
		c := Redact(strings.Join(strings.Fields(cause[0]), " "))
		if r := []rune(c); len(r) > 200 {
			c = string(r[:200]) + "…"
		}
		msg += ": " + c
	}
	return Result{Error: &ToolError{Code: code, Message: msg}}
}

// failErr maps a backend error to its code; the cause rides along.
func failErr(e error) Result {
	var coded *CodedError
	switch {
	case errors.As(e, &coded):
		return fail(coded.C, e.Error())
	case errors.Is(e, context.DeadlineExceeded), errors.Is(e, context.Canceled):
		return fail("timeout")
	}
	return fail("internal", e.Error())
}
func ok(data any) Result { return Result{OK: true, Data: data} }

// blocked answers a command the policy never lets run; unlike a halt, it says why.
func blocked(v Verdict) Result {
	r := fail("forbidden", strings.Join(v.Why, "; "))
	r.Error.Message = strings.Replace(r.Error.Message, messages["forbidden"], "Blocked by the command policy", 1)
	return r
}

type Pending struct {
	ID, Client, Tool, Target string
	TargetName               string // what Target is called in the UI: a tab title or host name
	Summary                  string // what would run, in full and redacted
	Reason                   string // the agent's stated reason, redacted
	Tier                     string // "risky", "sensitive" or "" (see Verdict)
	Why                      string // why the policy wants a manual decision
	CreatedAt, ExpiresAt     time.Time
	args                     Arguments
	owner                    string
	decision                 int           // undecided is 0, denied and later ones are below it
	denialTold               bool          // the client got its denied answer: repeats of it are not logged
	waiter                   chan struct{} // the repeated call waiting for the decision; closed to wake it
}

// Pending.decision.
const (
	approvedByUser = 1
	deniedByUser   = -1
	deniedByHalt   = -2
	gone           = -3 // withdrawn or expired
)

// comparePending is the order of the lists of requests: oldest first, so a new one never moves the others.
func comparePending(a, b Pending) int {
	return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
}

// Activity is one entry of the agent's log: a tool call (Target names the session or host it acted on,
// Summary what it did, both redacted) or a change of the whole gateway (Tool "global").
type Activity struct{ Tool, State, At, Target, Summary string }

// Notice tells the app that an agent call is changing something (Pending: it is waiting for a
// decision), so it can show its one-time takeover notice and the "agent active" indicator.
type Notice struct {
	Tool    string
	Pending bool
}

// UntilExit passed to SetAutoApprove keeps auto-approval on until the app exits or is halted.
const UntilExit time.Duration = -1

// Always is UntilExit that the app also turns on again at every start: the gateway itself treats it as
// UntilExit, the host keeps the choice.
const Always time.Duration = -2

// AutoApproval is the observable state of the opt-in approval bypass.
type AutoApproval struct {
	On        bool
	UntilExit bool      // On without an expiry
	Always    bool      // UntilExit, kept across restarts (set by the host)
	Expires   time.Time // zero unless On with a deadline
}

// openOp is one connection attempt for a host; callers that ask for the same host while it runs share it.
type openOp struct {
	changed  chan struct{} // closed and replaced whenever waiting or finished changes
	waiting  string        // reason while the user has a dialog to answer
	finished bool
	id       string
	err      error
}

func (op *openOp) bump() { close(op.changed); op.changed = make(chan struct{}) }

type Gateway struct {
	backend   Backend
	mu        sync.Mutex
	halted    bool
	auto      AutoApproval
	autoTimer *time.Timer
	pending   map[string]*Pending
	created   time.Time // CreatedAt of the newest request
	activity  []Activity
	blacklist []string
	running   map[string]context.CancelFunc
	busy      map[string]bool // exec only: one at a time per session
	opens     map[string]*openOp
	typed     map[string]typedLine
	unended   map[string]unendedExec // foreground execs in unmarked shells that timed out before their end marker
	changed   func()
	notify    func(Notice)
	now       func() time.Time
	// repeated calls: how long one waits, how many do, and what each client has left of its rate limit
	repeatWait time.Duration
	waiters    int
	buckets    map[string]bucket
	// file_transfer: local directory override and size cap (zero values mean the defaults)
	downloadDir string
	maxDownload int64
}

func New(b Backend, changed func()) *Gateway {
	if changed == nil {
		changed = func() {}
	}
	return &Gateway{backend: b, pending: map[string]*Pending{}, running: map[string]context.CancelFunc{}, busy: map[string]bool{}, opens: map[string]*openOp{}, typed: map[string]typedLine{}, unended: map[string]unendedExec{}, buckets: map[string]bucket{}, repeatWait: 20 * time.Second, changed: changed, now: time.Now}
}

// SetNotify registers the observer of mutating calls (see Notice).
func (g *Gateway) SetNotify(f func(Notice)) { g.mu.Lock(); g.notify = f; g.mu.Unlock() }
func (g *Gateway) tell(n Notice) {
	g.mu.Lock()
	f := g.notify
	g.mu.Unlock()
	if f != nil {
		f(n)
	}
}
func (g *Gateway) record(tool, state string, about ...string) {
	ev := Activity{Tool: tool, State: state, At: g.now().Local().Format("15:04:05")}
	if len(about) == 2 {
		ev.Target, ev.Summary = about[0], about[1]
	}
	g.mu.Lock()
	g.activity = append(g.activity, ev)
	if len(g.activity) > 100 {
		g.activity = g.activity[len(g.activity)-100:]
	}
	g.mu.Unlock()
	g.changed()
}
func (g *Gateway) Activity() []Activity {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Activity{}, g.activity...)
}

// ErrHalted is SetAutoApprove's refusal while access is halted (emergency stop, MCP off, token rotated).
var ErrHalted = errors.New("agent access is halted")

func (g *Gateway) Halted() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.halted }
func (g *Gateway) Halt(h bool) {
	g.mu.Lock()
	g.halted = h
	if h {
		g.setAutoLocked(AutoApproval{}) // emergency stop: never resumes with auto-approval still on
		for _, cancel := range g.running {
			cancel()
		}
		for _, p := range g.pending {
			g.settleLocked(p, deniedByHalt)
		}
	}
	g.mu.Unlock()
	g.record("global", map[bool]string{true: "halted", false: "resumed"}[h])
}
func (g *Gateway) setAutoLocked(a AutoApproval) {
	if g.autoTimer != nil {
		g.autoTimer.Stop()
		g.autoTimer = nil
	}
	g.auto = a
}

// SetAutoApprove skips the in-app approval prompt for mutating calls. d>0 expires after d,
// UntilExit lasts until the app exits, 0 turns it off. State is memory-only, never persisted.
// Calls that are risky (tier 2, sensitive files) or forbidden (tier 1) are never covered.
func (g *Gateway) SetAutoApprove(d time.Duration) error {
	if d == Always {
		d = UntilExit
	}
	if d < 0 && d != UntilExit {
		return errors.New("invalid auto-approve duration")
	}
	g.mu.Lock()
	if d != 0 && g.halted {
		g.mu.Unlock()
		return ErrHalted
	}
	switch {
	case d == 0:
		g.setAutoLocked(AutoApproval{})
	case d == UntilExit:
		g.setAutoLocked(AutoApproval{On: true, UntilExit: true})
	default:
		until := g.now().Add(d)
		g.setAutoLocked(AutoApproval{On: true, Expires: until})
		// The deadline is enforced by AutoApproval(); the timer only tells the UI to repaint.
		g.autoTimer = time.AfterFunc(d, func() {
			if !g.AutoApproval().On {
				g.record("global", "auto-approve expired")
			}
		})
	}
	g.mu.Unlock()
	g.record("global", map[bool]string{true: "auto-approve on", false: "auto-approve off"}[d != 0])
	return nil
}

// AutoApproval reports whether auto-approval is active, expiring it first if its deadline passed.
func (g *Gateway) AutoApproval() AutoApproval {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.auto.On && !g.auto.UntilExit && !g.now().Before(g.auto.Expires) {
		g.setAutoLocked(AutoApproval{})
	}
	return g.auto
}
func (g *Gateway) SetBlacklist(lines []string) error {
	for _, line := range lines {
		p := strings.TrimSpace(line)
		if strings.HasPrefix(p, "re:") {
			if _, e := regexp.Compile(strings.TrimPrefix(p, "re:")); e != nil {
				return errors.New("invalid blacklist regular expression")
			}
		}
	}
	g.mu.Lock()
	g.blacklist = append([]string{}, lines...)
	g.mu.Unlock()
	return nil
}

// Blacklist is the rules in force, as SetBlacklist took them.
func (g *Gateway) Blacklist() []string { return g.blacklistCopy() }

// Pending lists the requests waiting for a decision, oldest first.
func (g *Gateway) Pending() []Pending {
	g.dropExpired()
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []Pending
	for _, p := range g.pending {
		if p.decision == 0 {
			out = append(out, *p)
		}
	}
	slices.SortFunc(out, comparePending)
	return out
}

// dropExpired forgets the requests whose time is up.
func (g *Gateway) dropExpired() {
	g.mu.Lock()
	before := len(g.pending)
	for id, p := range g.pending {
		if !p.ExpiresAt.After(g.now()) {
			g.settleLocked(p, gone)
			delete(g.pending, id)
		}
	}
	dropped := len(g.pending) < before
	g.mu.Unlock()
	if dropped {
		g.changed()
	}
}

// HasPending reports whether owner (an MCP session) has requests waiting for a decision.
func (g *Gateway) HasPending(owner string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.pending {
		if p.owner == owner && p.decision == 0 && p.ExpiresAt.After(g.now()) {
			return true
		}
	}
	return false
}
func (g *Gateway) Respond(id string, approve bool) bool {
	g.mu.Lock()
	p := g.pending[id]
	if p == nil || p.decision != 0 || !p.ExpiresAt.After(g.now()) || g.halted {
		g.mu.Unlock()
		return false
	}
	if approve {
		g.settleLocked(p, approvedByUser)
		// The client runs it with its next call, which must not come too late.
		if until := g.now().Add(approvedFor); until.After(p.ExpiresAt) {
			p.ExpiresAt = until
		}
	} else {
		g.settleLocked(p, deniedByUser)
	}
	g.mu.Unlock()
	g.changed()
	return true
}

// settleLocked decides p and wakes the call waiting for it. g.mu is held.
func (g *Gateway) settleLocked(p *Pending, decision int) {
	p.decision = decision
	if p.waiter != nil {
		close(p.waiter)
		p.waiter = nil
		g.waiters--
	}
}

// resolve finds the session target names. live is set for a connected one; code is the error
// to answer otherwise ("disconnected" for a dead or recently closed session, "not_found" for an unknown id).
func (g *Gateway) resolve(target string) (live, listed *Session, code string) {
	for _, s := range g.backend.Sessions() {
		if s.ID == target {
			c := s
			if s.Connected {
				return &c, &c, ""
			}
			return nil, &c, "disconnected"
		}
	}
	if g.backend.Closed(target) {
		return nil, nil, "disconnected"
	}
	return nil, nil, "not_found"
}

func clamp(v, lo, hi, def int) int {
	if v <= 0 {
		return def
	}
	return min(max(v, lo), hi)
}
func tail(text string, lines int) (string, bool) {
	if len(text) > 512<<10 {
		text = text[len(text)-(512<<10):]
	}
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		return strings.Join(parts[len(parts)-lines:], "\n"), true
	}
	return text, false
}

// targeted tools name a session in `target`.
var targeted = map[string]bool{"session_read": true, "session_history": true, "exec": true, "session_send_text": true, "session_send_signal": true, "session_focus": true, "session_close": true,
	"file_transfer": true}

func (g *Gateway) Call(ctx context.Context, clientID, clientName, tool string, raw json.RawMessage) (result Result) {
	if wait := g.take(clientID); wait > 0 {
		r := fail("rate_limited")
		r.Error.RetryAfterMs = int((wait + time.Millisecond - 1) / time.Millisecond)
		return r
	}
	var a Arguments
	var data string // bytes for session_send_text
	quiet := false  // a repeat that changed nothing: not logged, or a client asking in a loop would flush the log
	defer func() {
		if quiet {
			return
		}
		state := "failed"
		if result.OK {
			state = "completed"
			if p, ok := result.Data.(map[string]any); ok && (p["status"] == "pending" || p["status"] == "user_action_required") {
				state = p["status"].(string)
			}
		}
		var target, summary string
		if a.Target != "" || a.Command != "" {
			target, summary = g.describe(tool, a, data)
		}
		g.record(tool, state, target, summary)
	}()
	sp := spec(tool)
	if g.Halted() && tool != "agent_status" {
		return fail("forbidden")
	}
	if sp == nil || len(raw) > 32<<10 {
		return fail("invalid_argument")
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if e := validateArguments(sp.Schema, raw, sp.Gated); e != nil {
		return fail("invalid_argument", e.Error())
	}
	// The validator already refused unknown keys; Unmarshal still refuses trailing data such as a stray "}" and, say, 5.0 for an int.
	if json.Unmarshal(raw, &a) != nil {
		return fail("invalid_argument")
	}
	switch tool {
	case "agent_status":
		return g.status(clientID)
	case "request_cancel":
		return g.cancel(clientID, a.RequestID)
	}
	approved := false
	if a.RequestID != "" {
		g.mu.Lock()
		p := g.pending[a.RequestID]
		if p == nil || p.owner != clientID || p.Tool != tool || !p.ExpiresAt.After(g.now()) {
			g.mu.Unlock()
			return fail("not_found", "no pending request of yours with that id")
		}
		if p.decision <= 0 {
			result, quiet = g.repeated(ctx, p)
			return result
		}
		a = p.args
		delete(g.pending, p.ID)
		approved = true
		g.mu.Unlock()
	}
	var live, listed *Session
	if targeted[tool] || tool == "session_open" {
		if a.Target == "" {
			return fail("invalid_argument", "target is required")
		}
	}
	if targeted[tool] {
		var code string
		live, listed, code = g.resolve(a.Target)
		if live == nil && tool != "session_close" {
			return fail(code)
		}
		if tool == "session_close" && listed == nil {
			if code == "disconnected" {
				return ok(map[string]any{"sessionId": a.Target, "alreadyClosed": true})
			}
			return fail("not_found")
		}
	}
	var verdict Verdict
	switch tool {
	case "session_list":
		sessions := append([]Session{}, g.backend.Sessions()...) // [] not null for clients
		if len(sessions) > 500 {
			sessions = sessions[:500]
		}
		for i := range sessions {
			sessions[i].Title = Redact(sessions[i].Title)
			sessions[i].CWD = Redact(sessions[i].CWD)
		}
		return ok(map[string]any{"sessions": sessions})
	case "host_list":
		hosts, e := g.backend.Hosts()
		if e != nil {
			return failErr(e)
		}
		query := strings.ToLower(a.Query)
		out := []Host{}
		total, limit := 0, clamp(a.Limit, 1, 200, 50)
		// Match what the agent may see: redacted text only, so a query cannot probe a secret.
		hosts = slices.Clone(hosts)
		for i, h := range hosts {
			h.Name, h.Username = Redact(h.Name), Redact(h.Username)
			tags := make([]string, len(h.Tags))
			for j, t := range h.Tags {
				tags[j] = Redact(t)
			}
			hosts[i].Name, hosts[i].Username, hosts[i].Tags = h.Name, h.Username, tags
		}
		// By name, so that paging is stable and a host is easy to find in a long list.
		slices.SortStableFunc(hosts, func(a, b Host) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
		for _, h := range hosts {
			if query != "" && !strings.Contains(strings.ToLower(h.Name+" "+h.Host+" "+strings.Join(h.Tags, " ")), query) {
				continue
			}
			total++
			if total > a.Offset && len(out) < limit {
				out = append(out, h)
			}
		}
		return ok(map[string]any{"hosts": out, "total": total, "offset": a.Offset, "limit": limit})
	case "command_search":
		commands, e := g.backend.Commands()
		if e != nil {
			return failErr(e)
		}
		query := strings.ToLower(a.Query)
		out := []Command{}
		total, limit := 0, clamp(a.Limit, 1, 200, 50)
		for _, c := range commands {
			c.Command, c.Name, c.Group = Redact(c.Command), Redact(c.Name), Redact(c.Group)
			if query != "" && !strings.Contains(strings.ToLower(c.Name+" "+c.Command), query) {
				continue
			}
			total++
			if total > a.Offset && len(out) < limit {
				out = append(out, c)
			}
		}
		return ok(map[string]any{"matches": out, "total": total, "offset": a.Offset, "limit": limit})
	case "session_history":
		return ok(map[string]any{"sessionId": a.Target, "integrationAvailable": false, "entries": []any{}})
	case "session_read":
		return g.read(ctx, a)
	case "exec":
		if live.Local {
			return fail("unavailable", "exec needs a remote SSH session; local shells are not supported")
		}
		if strings.TrimSpace(a.Command) == "" {
			return fail("invalid_argument", "command is empty")
		}
		verdict = Classify(a.Command, g.blacklistCopy())
	case "session_send_text":
		var e error
		if len(a.Input) > 0 {
			if a.Text != "" || len(a.Keys) > 0 {
				return fail("invalid_argument", "pass either input, or text and keys")
			}
			data, e = TypeInput(a.Input)
		} else {
			data, e = Keystrokes(a.Text, a.Keys)
		}
		if e != nil {
			return fail("invalid_argument", e.Error())
		}
		g.mu.Lock()
		state := g.typed[a.Target]
		g.mu.Unlock()
		verdict, _ = scanTyping(state, data, g.blacklistCopy(), g.altScreen(a.Target))
	case "session_open":
		hosts, e := g.backend.Hosts()
		if e != nil {
			return failErr(e)
		}
		if !slices.ContainsFunc(hosts, func(h Host) bool { return h.ID == a.Target }) {
			return fail("not_found", "no saved host with that id")
		}
		for _, s := range g.backend.Sessions() {
			if s.ConnectionID == a.Target && s.Connected {
				return ok(map[string]any{"status": "opened", "sessionId": s.ID, "reused": true})
			}
		}
	case "command_save":
		if a.ID == "" && (strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.Command) == "") {
			return fail("invalid_argument", "name and command are required for a new command")
		}
		if a.ID != "" && a.Name == "" && a.Command == "" && a.Group == nil && a.AppendCR == nil {
			return fail("invalid_argument", "nothing to change")
		}
		if _, e := g.mergeCommand(a); e != nil {
			return failErr(e)
		}
		// A saved command is typed into a terminal later, possibly by the user without a second look: judge
		// its text like exec does. Only the tiers matter here; a credential path in it is not a read.
		if a.Command != "" {
			v := Classify(a.Command, g.blacklistCopy())
			if v.Forbidden {
				return blocked(v)
			}
			verdict = Verdict{Risky: v.Risky, Why: v.Why}
		}
	case "session_send_signal":
		if _, ok := controls[a.Signal]; !ok {
			return fail("invalid_argument", "signal must be interrupt, eof, suspend or quit")
		}
	case "session_focus", "session_close":
	case "file_transfer":
		if live.Local {
			return fail("unavailable", "file_transfer needs a remote SSH session; local shells are not supported")
		}
		if a.Direction != "download" && a.Direction != "upload" {
			return fail("invalid_argument", "direction must be download or upload")
		}
		if _, e := checkLocalName(a.LocalName); e != nil {
			return fail("invalid_argument", e.Error())
		}
		vctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		judge := g.fileVerdict
		if a.Direction == "upload" {
			judge = g.uploadVerdict
		}
		v, e := judge(vctx, a)
		cancel()
		if e != nil {
			return fileErr(e)
		}
		verdict = v
	default:
		return fail("invalid_argument")
	}
	// Only exec, session_send_text and file_transfer judge here (command_save refuses its own forbidden text).
	if verdict.Forbidden {
		return blocked(verdict)
	}
	if verdict.Sensitive && !a.AllowSensitive {
		return fail("consent_required", strings.Join(verdict.Why, "; "))
	}
	auto := sp.Gated && !approved && !verdict.Manual() && g.AutoApproval().On
	if auto {
		target, summary := g.describe(tool, a, data)
		g.record(tool, "auto-approved", target, summary)
	}
	if sp.Gated && !approved && !auto {
		g.dropExpired()
		g.mu.Lock()
		if g.halted { // since the check above: a request made now would outlive the stop
			g.mu.Unlock()
			return fail("forbidden")
		}
		if len(g.pending) >= 100 {
			g.mu.Unlock()
			return fail("busy", "too many pending approvals")
		}
		for _, p := range g.pending {
			if p.owner == clientID && p.Tool == tool && reflect.DeepEqual(p.args, a) && p.ExpiresAt.After(g.now()) {
				if p.decision <= 0 {
					result, quiet = g.repeated(ctx, p)
					return result
				}
				delete(g.pending, p.ID) // approved earlier: repeating the same call runs it
				approved = true
				break
			}
		}
		if !approved {
			id := uuid.NewString()
			targetName, summary := g.describe(tool, a, data)
			now := g.now()
			if !now.After(g.created) { // the clock may not have moved since the last request
				now = g.created.Add(1)
			}
			g.created = now
			p := &Pending{ID: id, Client: Redact(clientName), Tool: tool, Target: a.Target, TargetName: targetName, Summary: summary, Reason: Redact(a.Reason), Tier: verdict.Tier(), Why: strings.Join(verdict.Why, "; "), CreatedAt: now, ExpiresAt: g.now().Add(pendingFor), args: a, owner: clientID}
			g.pending[id] = p
			time.AfterFunc(pendingFor, g.dropExpired) // the app's count goes too when it does not look
			res := ok(g.pendingData(p))
			g.mu.Unlock()
			g.changed()
			g.tell(Notice{Tool: tool, Pending: true})
			return res
		}
		g.mu.Unlock()
	}
	if sp.Gated {
		g.tell(Notice{Tool: tool})
	}
	return g.run(ctx, tool, a, data)
}

// The rate limit of one client (an MCP session): far above what an agent does, waitFor and parallel calls
// included, and far below what a loop without a pause does.
const (
	callBurst     = 60
	callsPerSec   = 10
	callsRefilled = callBurst * time.Second / callsPerSec // from empty to full
)

type bucket struct {
	left float64 // calls
	at   time.Time
}

// take counts a call of client and returns 0, or how long until it may make one.
func (g *Gateway) take(client string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	// A bucket idle for that long is full, the same as none: clients that left are forgotten.
	maps.DeleteFunc(g.buckets, func(_ string, b bucket) bool { return now.Sub(b.at) >= callsRefilled })
	b, known := g.buckets[client]
	if !known {
		b = bucket{left: callBurst, at: now}
	}
	b.left = min(callBurst, b.left+max(0, now.Sub(b.at).Seconds())*callsPerSec)
	b.at = now
	var wait time.Duration
	if b.left < 1 {
		wait = max(1, time.Duration((1-b.left)/callsPerSec*float64(time.Second)))
	} else {
		b.left--
	}
	g.buckets[client] = b
	return wait
}

// altScreen reports whether the session shows a full-screen program.
func (g *Gateway) altScreen(id string) bool {
	o, _ := g.backend.Output(id, -1)
	return o.Alt
}

func (g *Gateway) blacklistCopy() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.blacklist...)
}

const (
	pendingFor  = 2 * time.Minute  // how long a request waits for the user
	approvedFor = 30 * time.Second // and at least for the client, once approved
	maxWaiters  = 8                // calls waiting at once: each holds one of the endpoint's request slots
)

// repeated answers a call for the request p, which is not approved: a denied one at once, an undecided one
// when the user decides or after repeatWait. It never runs the command: nothing tells a handler that its
// client hung up, so the result could be lost and the client's next try would run the command again.
// Approved, the request is left for the next call. quiet is an answer that is no news for the log.
// g.mu is held, and released.
func (g *Gateway) repeated(ctx context.Context, p *Pending) (res Result, quiet bool) {
	waited := false
	if p.decision == 0 && (p.waiter != nil || g.waiters < maxWaiters) {
		if p.waiter != nil {
			close(p.waiter) // the newer call takes over; the older one, perhaps of a client that left, answers now
		} else {
			g.waiters++
		}
		wake := make(chan struct{})
		p.waiter = wake
		timer := time.NewTimer(min(g.repeatWait, p.ExpiresAt.Sub(g.now())))
		g.mu.Unlock()
		select {
		case <-wake:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
		waited = true
		g.dropExpired()
		g.mu.Lock()
		if p.waiter == wake {
			p.waiter = nil
			g.waiters--
		}
	}
	defer g.mu.Unlock()
	switch {
	case p.decision == 0:
		return ok(g.pendingData(p)), true
	case p.decision == approvedByUser && g.pending[p.ID] == p:
		return ok(map[string]any{"status": "pending", "requestId": p.ID, "approved": true, "expiresInSec": g.expiresIn(p),
			"message": "The user approved this and nothing has run yet: call again now, with the same arguments or only the requestId, to run it."}), true
	case p.decision == approvedByUser:
		return fail("not_found", "another call of yours already ran this request"), true
	case p.decision == gone && !p.ExpiresAt.After(g.now()):
		return fail("not_found", "the request expired before the user decided; nothing ran"), false
	case p.decision == gone:
		return fail("not_found", "the request was withdrawn; nothing ran"), false
	case p.decision == deniedByHalt && waited:
		return fail("forbidden"), false
	}
	quiet, p.denialTold = p.denialTold, true
	return fail("denied"), quiet
}

func (g *Gateway) expiresIn(p *Pending) int {
	return max(0, int(p.ExpiresAt.Sub(g.now()).Seconds()))
}

// pendingData is the reply that tells an agent a request waits for the user. g.mu is held.
func (g *Gateway) pendingData(p *Pending) map[string]any {
	d := map[string]any{"status": "pending", "requestId": p.ID, "expiresInSec": g.expiresIn(p)}
	if p.Tier != "" {
		d["tier"] = p.Tier
		d["why"] = p.Why
		d["message"] = "This needs a manual approval in NextShell, even when auto-approve is on."
	}
	return d
}

// describe returns the human name of a call's target and a full, redacted summary for the approval prompt.
func (g *Gateway) describe(tool string, a Arguments, typed string) (targetName, summary string) {
	if tool == "session_open" {
		hosts, _ := g.backend.Hosts()
		for _, h := range hosts {
			if h.ID == a.Target {
				targetName = Redact(h.Name)
			}
		}
	} else {
		for _, s := range g.backend.Sessions() {
			if s.ID == a.Target {
				targetName = Redact(s.Title)
			}
		}
	}
	if targetName == "" {
		targetName = a.Target
	}
	switch tool {
	case "exec":
		summary = a.Command
	case "session_send_text":
		summary = strconv.QuoteToGraphic(typed)
	case "command_save":
		summary = a.Name + ": " + a.Command
		if a.ID != "" {
			summary = "更新 " + a.ID + " " + summary
		}
	case "session_send_signal":
		summary = "发送 " + a.Signal
	case "file_transfer":
		summary = "下载 " + a.Path + " → " + a.LocalName
		if a.Direction == "upload" {
			summary = "上传 " + a.LocalName + " → " + a.Path
		}
		if a.Overwrite {
			summary += "（覆盖）"
		}
	default:
		summary = tool + " " + targetName
	}
	return targetName, Redact(summary)
}

// mergeCommand validates a command_save and, for an update, fills the fields the caller left out
// from the stored command.
func (g *Gateway) mergeCommand(a Arguments) (Command, error) {
	c := Command{ID: a.ID, Name: a.Name, Command: a.Command, WorkspaceID: a.WorkspaceID, AppendCR: a.AppendCR}
	if a.Group != nil {
		c.Group = *a.Group
	}
	if a.WorkspaceID != "" {
		known, e := g.backend.Workspaces()
		if e != nil {
			return c, e
		}
		if !slices.Contains(known, a.WorkspaceID) {
			return c, Coded("not_found", errors.New("unknown workspaceId"))
		}
	}
	if a.ID == "" {
		return c, nil
	}
	existing, e := g.backend.Commands()
	if e != nil {
		return c, e
	}
	for _, old := range existing {
		if old.ID != a.ID {
			continue
		}
		if a.WorkspaceID != "" && a.WorkspaceID != old.WorkspaceID {
			return c, Coded("invalid_argument", errors.New("a command cannot move to another workspace"))
		}
		if a.Name == "" {
			c.Name = old.Name
		}
		if a.Command == "" {
			c.Command = old.Command
		}
		if a.Group == nil {
			c.Group = old.Group
		}
		if a.AppendCR == nil {
			c.AppendCR = old.AppendCR
		}
		c.WorkspaceID = old.WorkspaceID
		return c, nil
	}
	return c, Coded("not_found", errors.New("no command with that id"))
}

func (g *Gateway) status(owner string) Result {
	auto := g.AutoApproval()
	state := map[string]any{"on": auto.On, "untilExit": auto.UntilExit}
	if !auto.Expires.IsZero() {
		state["expiresAt"] = auto.Expires.UTC().Format(time.RFC3339)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pending := []map[string]any{}
	for _, p := range slices.SortedFunc(maps.Values(g.pending), func(a, b *Pending) int { return comparePending(*a, *b) }) {
		if p.owner == owner && p.ExpiresAt.After(g.now()) && p.decision == 0 {
			summary := []rune(p.Summary)
			if len(summary) > 200 {
				summary = append(summary[:200], '…')
			}
			e := map[string]any{"requestId": p.ID, "tool": p.Tool, "summary": string(summary), "ageSec": int(g.now().Sub(p.CreatedAt).Seconds())}
			if p.Tier != "" {
				e["tier"] = p.Tier
			}
			pending = append(pending, e)
		}
	}
	return ok(map[string]any{"enabled": true, "halted": g.halted, "autoApprove": state, "pending": pending})
}
func (g *Gateway) cancel(owner, id string) Result {
	g.mu.Lock()
	p := g.pending[id]
	if p == nil || p.owner != owner {
		g.mu.Unlock()
		return fail("not_found", "no pending request of yours with that id")
	}
	g.settleLocked(p, gone)
	delete(g.pending, id)
	g.mu.Unlock()
	g.changed()
	return ok(map[string]any{"requestId": id, "cancelled": true})
}

const readPoll = 100 * time.Millisecond

// redactContext is how much output before a cursor is judged together with what comes after it.
const redactContext = 8 << 10 // more than any private key

// freshText returns what o.Data holds after the cursor since, cleaned and redacted as part of the whole
// text so that a secret split across two reads is still masked. The redacted text before the cursor
// is taken away again; lost reports that the output the cursor points at is no longer kept.
func freshText(o Output, since int64) (text string, lost bool) {
	cut := since - (o.Cursor - int64(len(o.Data))) // where the cursor falls in o.Data
	if lost = cut < 0; lost {
		cut = 0
	}
	cut = min(cut, int64(len(o.Data)))
	whole, _ := redactOpenEnd(CleanOutput(o.Data), false)
	if cut == 0 {
		return whole, lost
	}
	head, open := redactOpenEnd(CleanOutput(o.Data[:cut]), false)
	n := 0
	for n < len(head) && n < len(whole) && head[n] == whole[n] {
		n++
	}
	if open >= 0 {
		n = min(n, open) // the token the last read masked unfinished is shown again, now whole (masked)
	}
	for n > 0 && n < len(whole) && !utf8.RuneStart(whole[n]) {
		n--
	}
	return whole[n:], lost
}

func (g *Gateway) read(ctx context.Context, a Arguments) Result {
	lines := clamp(a.Lines, 1, 2000, 200)
	if a.Mode != "" && a.Mode != "screen" {
		return fail("unavailable", "only mode screen exists")
	}
	var re *regexp.Regexp
	var plain string
	timeout := 30 * time.Second
	wait := a.WaitFor != nil
	if wait {
		p := a.WaitFor.Pattern
		if expr, isRe := strings.CutPrefix(p, "re:"); isRe {
			var e error
			if re, e = regexp.Compile("(?m)" + expr); e != nil {
				return fail("invalid_argument", e.Error())
			}
		} else {
			plain = p
		}
		if t := a.WaitFor.TimeoutSec; t != 0 {
			timeout = time.Duration(t) * time.Second
		}
	}
	matches := func(text string) bool {
		if re != nil {
			return re.MatchString(text)
		}
		return strings.Contains(text, plain)
	}
	since := int64(-1)
	if a.SinceCursor != "" {
		n, e := strconv.ParseInt(a.SinceCursor, 10, 64)
		if e != nil || n < 0 {
			return fail("invalid_argument", "sinceCursor must be a cursor returned by an earlier read")
		}
		since = n
	}
	probe, e := g.backend.Output(a.Target, -1)
	if e != nil {
		return failErr(e)
	}
	deadline := time.Now().Add(timeout)
	pause := func() *Result {
		select {
		case <-ctx.Done():
			r := fail("timeout")
			return &r
		case <-time.After(readPoll):
		}
		if g.Halted() {
			r := fail("forbidden")
			return &r
		}
		return nil
	}
	onScreen := wait && a.WaitFor.On == "screen"
	if (since < 0 && !wait) || !probe.Supported || onScreen {
		if since >= 0 && !probe.Supported {
			return fail("unavailable", "local shells have no output stream; omit sinceCursor")
		}
		for {
			text, e := g.backend.Read(a.Target)
			if e != nil {
				return failErr(e)
			}
			text, _ = redactOpenEnd(text, true) // the screen may show a token still being printed
			matched := wait && matches(text)
			timedOut := wait && !matched && !time.Now().Before(deadline)
			if !wait || matched || timedOut {
				content, truncated := tail(text, lines)
				if now, e := g.backend.Output(a.Target, -1); e == nil {
					probe = now // the cursor of what the screen shows now
				}
				data := map[string]any{"sessionId": a.Target, "content": content, "mode": "screen", "truncated": truncated, "cursor": strconv.FormatInt(probe.Cursor, 10)}
				if wait {
					data["matched"], data["timedOut"] = matched, timedOut
				}
				return ok(data)
			}
			if r := pause(); r != nil {
				return *r
			}
		}
	}
	if since < 0 {
		since = probe.Cursor // wait for output that arrives from now on
	}
	var clean string
	var lost bool
	total := int64(-1)
	for {
		// Fetch some output from before the cursor too: a key or token that began in an earlier read is
		// masked only when its start is in view.
		o, e := g.backend.Output(a.Target, max(0, since-redactContext))
		if e != nil {
			return failErr(e)
		}
		if o.Cursor != total { // redacting is not free: only when something arrived
			clean, lost = freshText(o, since)
			total = o.Cursor
		}
		matched := wait && matches(clean)
		timedOut := wait && !matched && !time.Now().Before(deadline)
		if !wait || matched || timedOut {
			content, truncated := tail(clean, lines)
			data := map[string]any{"sessionId": a.Target, "content": content, "mode": "output", "truncated": truncated, "lost": lost, "cursor": strconv.FormatInt(o.Cursor, 10)}
			if wait {
				data["matched"], data["timedOut"] = matched, timedOut
			}
			return ok(data)
		}
		if r := pause(); r != nil {
			return *r
		}
	}
}

// start registers a run for the emergency stop to cancel, until done; it answers false once access is
// halted. One lock for both: a stop between a check and the registration would miss the run.
func (g *Gateway) start(cancel context.CancelFunc) (done func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.halted {
		return nil, false
	}
	id := uuid.NewString()
	g.running[id] = cancel
	return func() { g.mu.Lock(); delete(g.running, id); g.mu.Unlock() }, true
}

// run executes an approved (or auto-approved) call.
func (g *Gateway) run(ctx context.Context, tool string, a Arguments, data string) Result {
	if tool == "file_transfer" {
		ctx, cancel := context.WithTimeout(ctx, fileTransferTime)
		defer cancel()
		done, ok := g.start(cancel)
		if !ok {
			return fail("forbidden")
		}
		defer done()
		return g.runFile(ctx, a)
	}
	seconds := a.TimeoutSec
	if seconds <= 0 || seconds > 120 {
		seconds = 30
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	if g.Halted() {
		return fail("forbidden")
	}
	switch tool {
	case "session_open":
		return g.open(ctx, a.Target)
	case "exec":
		g.mu.Lock()
		if g.busy[a.Target] {
			g.mu.Unlock()
			return fail("busy", "another exec is running on this session")
		}
		g.busy[a.Target] = true
		g.mu.Unlock()
		defer func() { g.mu.Lock(); delete(g.busy, a.Target); g.mu.Unlock() }()
		done, ran := g.start(cancel)
		if !ran {
			return fail("forbidden")
		}
		defer done()
		if g.backend.ExecMode() != ExecBackground {
			return g.foreground(ctx, a)
		}
		r, e := g.backend.Exec(ctx, a.Target, a.Command)
		if e != nil {
			return failErr(e)
		}
		r.Output, r.Stderr, r.ActualCWD = Redact(r.Output), Redact(r.Stderr), Redact(r.ActualCWD)
		return ok(r)
	case "command_save":
		merged, e := g.mergeCommand(a)
		if e != nil {
			return failErr(e)
		}
		c, e := g.backend.SaveCommand(merged)
		if e != nil {
			return failErr(e)
		}
		c.Command, c.Name, c.Group = Redact(c.Command), Redact(c.Name), Redact(c.Group)
		return ok(c)
	case "session_send_signal":
		if e := g.backend.Control(a.Target, controls[a.Signal]); e != nil {
			return failErr(e)
		}
		// Ctrl-C throws away the half-typed line the tracker still holds, and ends (or was sent after the
		// end of) a foreground exec still waited for: its end marker will not come.
		if a.Signal == "interrupt" {
			g.mu.Lock()
			g.typed[a.Target] = typedLine{alt: g.typed[a.Target].alt}
			delete(g.unended, a.Target)
			g.mu.Unlock()
		}
		return ok(map[string]any{"sessionId": a.Target, "signal": a.Signal})
	case "session_send_text":
		g.mu.Lock()
		state := g.typed[a.Target]
		g.mu.Unlock()
		// The line may have changed since the request was made: judge it again before typing.
		before, _ := g.backend.Output(a.Target, -1)
		v, next := scanTyping(state, data, g.blacklistCopy(), before.Alt)
		if v.Forbidden {
			return blocked(v)
		}
		if e := g.backend.Control(a.Target, data); e != nil {
			return failErr(e)
		}
		g.mu.Lock()
		if len(g.typed) > 256 {
			g.typed = map[string]typedLine{}
		}
		g.typed[a.Target] = next
		g.mu.Unlock()
		return ok(map[string]any{"sessionId": a.Target, "sent": len(data), "cursor": strconv.FormatInt(before.Cursor, 10)})
	case "session_focus":
		if e := g.backend.Focus(a.Target); e != nil {
			return failErr(e)
		}
		return ok(map[string]any{"sessionId": a.Target})
	case "session_close":
		if e := g.backend.Close(a.Target); e != nil {
			return failErr(e)
		}
		g.mu.Lock()
		delete(g.typed, a.Target)
		delete(g.unended, a.Target)
		g.mu.Unlock()
		return ok(map[string]any{"sessionId": a.Target, "closed": true})
	}
	return fail("invalid_argument")
}

// open joins the connection attempt for host, starting it if none runs. The attempt belongs to the
// gateway, not to the caller: it goes on while the user answers a dialog, and a later call for the
// same host picks it up. A caller that would have to wait for the user is answered at once.
func (g *Gateway) open(ctx context.Context, host string) Result {
	g.mu.Lock()
	op := g.opens[host]
	if g.halted { // since run looked: nothing would end an attempt started now
		g.mu.Unlock()
		return fail("forbidden")
	}
	if op == nil {
		op = &openOp{changed: make(chan struct{})}
		g.opens[host] = op
		opCtx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		runID := uuid.NewString()
		g.running[runID] = cancel
		go func() {
			id, e := g.backend.Open(opCtx, host, func(reason string) func() {
				g.mu.Lock()
				op.waiting = reason
				op.bump()
				g.mu.Unlock()
				g.changed()
				return func() {
					g.mu.Lock()
					if op.waiting == reason {
						op.waiting = ""
						op.bump()
					}
					g.mu.Unlock()
				}
			})
			cancel()
			g.mu.Lock()
			op.id, op.err, op.finished, op.waiting = id, e, true, ""
			op.bump()
			delete(g.running, runID)
			g.mu.Unlock()
			// Nobody may be waiting any more: forget the outcome after a while.
			time.AfterFunc(2*time.Minute, func() {
				g.mu.Lock()
				if g.opens[host] == op {
					delete(g.opens, host)
				}
				g.mu.Unlock()
			})
		}()
	}
	g.mu.Unlock()
	for {
		g.mu.Lock()
		waiting, finished, changed := op.waiting, op.finished, op.changed
		id, err := op.id, op.err
		if finished && g.opens[host] == op {
			delete(g.opens, host) // the first caller to see the outcome consumes it
		}
		g.mu.Unlock()
		switch {
		case finished && err != nil:
			return failErr(err)
		case finished:
			return ok(map[string]any{"status": "opened", "sessionId": id})
		case waiting != "":
			return ok(userAction(waiting))
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return fail("timeout", "still connecting; call session_open again with the same target to keep waiting")
		}
	}
}

// userAction is the answer of session_open while the user has a dialog to answer.
func userAction(reason string) map[string]any {
	d := map[string]any{"status": "user_action_required", "reason": reason}
	what := ""
	switch reason {
	case ReasonHostKey:
		what = "confirm the server's host key"
	case ReasonHostKeyChanged:
		what = "decide about a CHANGED host key: the server presents a different key than the one trusted before (compare the fingerprints; it may be a reinstall or an attack)"
	case ReasonPasswordRejected:
		d["reason"], d["savedPasswordRejected"] = ReasonPassword, true
		what = "enter the password again: the server rejected the one saved for this host"
	case ReasonPassword:
		what = "enter the password"
	case ReasonOTP:
		what = "enter the one-time code"
	default:
		what = "answer a prompt"
	}
	d["message"] = "The user has to " + what + " in the NextShell window. Tell them, then call session_open again with the same target; it joins the connection in progress."
	return d
}

var controls = map[string]string{"interrupt": "\x03", "eof": "\x04", "suspend": "\x1a", "quit": "\x1c"}
