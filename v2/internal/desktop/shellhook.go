package desktop

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/plugins/terminal"
	"golang.org/x/text/width"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/shellintegration"
	"nextshell.dev/v2/internal/sshclient"
)

// hookBudget is the wall-clock time a new session has to get its server ready and show a prompt.
var hookBudget = 10 * time.Second

const (
	promptRest = 200 * time.Millisecond // a prompt has to stand still this long: half of a banner may look like one
	inputRest  = 500 * time.Millisecond // and the user's last key to be this old
)

// integrateShell is Shell 集成 "自动": it prepares the directory hook on the server and, once the shell
// shows a prompt, types the one short line that sources it. It runs in the platform from the moment the
// session exists, on its own clock: a window that is hidden or behind others draws no frames, and
// nothing here waits for one. A session that cannot get there in hookBudget is left alone.
func (p *Platform) integrateShell(session string, t *terminal.Terminal, s *sshclient.Session) {
	p.agentIO.mu.Lock()
	rec := p.agentIO.recorders[s]
	p.agentIO.mu.Unlock()
	if rec == nil { // closed already
		return
	}
	p.launch(func() {
		ctx, cancel := context.WithTimeout(p.ctx, hookBudget)
		defer cancel()
		// The screen is watched while the file is written: the prompt seen before the user's first key is what
		// a later one is compared with.
		installed := make(chan error, 1)
		p.launch(func() { installed <- shellintegration.Install(ctx, s) })
		e := typeAtPrompt(ctx, t, rec, installed)
		if errors.Is(e, context.DeadlineExceeded) {
			e = errors.New("等待终端提示符超时，已跳过")
			if rec.typedInput().any {
				e = errors.New("终端里已有输入，已跳过")
			}
		}
		p.emit(appui.Event{ShellHook: &appui.ShellHookResult{Session: session, Err: e}})
	})
}

// typeAtPrompt types the source line once ready has given nil and the terminal rests at a clean prompt. It
// polls the terminal's screen, which its own goroutine keeps current, drawn or not.
func typeAtPrompt(ctx context.Context, t *terminal.Terminal, rec *recorder, ready <-chan error) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	w := promptWatch{rec: rec}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.Done():
			return errors.New("会话已退出")
		case e := <-ready:
			if e != nil {
				return e
			}
			ready = nil
		case <-tick.C:
			if at, ok := w.look(t); ok && ready == nil {
				cols, _ := t.Size()
				t.Send([]byte(shellintegration.SourceLine(shellintegration.EchoRows(at.cells, cols))))
				return nil
			}
		}
	}
}

// promptWatch finds a clean prompt over successive looks at a terminal.
type promptWatch struct {
	rec   *recorder
	at    promptAt // what the last look saw, and since when
	since time.Time
	total int64
	known string // the prompt as it stood before the user typed anything
}

// look reports the prompt the terminal rests at, when nothing is typed after it. Before the user's first key
// what stands left of the cursor is the shell's, so its looks decide. After it, "➜  ~ ls" cannot be told from
// a prompt: only the prompt known from before counts, drawn anew after an Enter or Ctrl-C.
func (w *promptWatch) look(t *terminal.Terminal) (promptAt, bool) {
	now, in := time.Now(), w.rec.typedInput()
	if in.total != w.total { // output is coming: the screen, maybe a long one, is not worth reading
		w.total, w.at, w.since = in.total, promptAt{}, now
		return promptAt{}, false
	}
	cols, rows := t.Size()
	at := readPrompt(t.Snapshot(), t.Text(), cols, rows)
	if at != w.at {
		w.at, w.since = at, now
	}
	if now.Sub(w.since) < promptRest || !looksLikePrompt(at.text) {
		return at, false
	}
	if in.any {
		return at, at.text == w.known && in.submitted && in.answered && now.Sub(in.last) >= inputRest
	}
	w.known = at.text
	return at, true
}

// promptAt is the line the cursor stands on: its text up to the cursor, blanks included, and the cells that takes.
type promptAt struct {
	text  string
	cells int
}

var (
	cursorPlace = regexp.MustCompile("\x1b\\[(\\d+);(\\d+)H")
	escapes     = regexp.MustCompile("\x1b(?:\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\\[[0-?]*[ -/]*[@-~]|[ -/]+[0-~]|[0-~])")
	altScreens  = regexp.MustCompile("\x1b\\[\\?(?:47|1047|1049)h")
)

// readPrompt reads the cursor's line from a terminal's Snapshot (rows with styles, then the cursor's place) and
// Text (which joins wrapped rows). It is empty when a full-screen program has the screen, when the cursor
// is not on the last line with text (a command runs), and when text follows the cursor closely; a right
// prompt, some blanks away, is left out.
func readPrompt(snapshot []byte, text string, cols, height int) promptAt {
	places := cursorPlace.FindAllSubmatchIndex(snapshot, -1)
	if len(places) == 0 || altScreens.Match(snapshot) {
		return promptAt{}
	}
	m := places[len(places)-1]
	y, _ := strconv.Atoi(string(snapshot[m[2]:m[3]]))
	x, _ := strconv.Atoi(string(snapshot[m[4]:m[5]]))
	body := snapshot[:m[0]]
	if home := bytes.Index(body, []byte("\x1b[H")); home >= 0 {
		body = body[home:] // after the modes and tab stops
	}
	rows := strings.Split(escapes.ReplaceAllString(string(body), ""), "\r\n")
	row := max(0, len(rows)-height) + y - 1 // the rows above the screen are scrollback
	if row >= len(rows) || strings.TrimSpace(strings.Join(rows[row+1:], "")) != "" {
		return promptAt{}
	}
	left, right := splitCells(rows[row], x-1)
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) != "" && !strings.HasPrefix(right, "  ") {
		return promptAt{}
	}
	// The rows above that wrap into this one, by the joined line they make.
	line := strings.TrimRight(text, " \n")
	line = line[strings.LastIndexByte(line, '\n')+1:]
	above := row
	for joined := rows[row]; strings.TrimRight(joined, " ") != line; joined = rows[above] + joined {
		if above--; above < 0 || len(joined) > len(line) {
			return promptAt{}
		}
	}
	return promptAt{strings.Join(rows[above:row], "") + left, (row-above)*cols + x - 1}
}

// splitCells splits a row of the screen at column x, filling a row that ends before it with blanks.
func splitCells(row string, x int) (left, right string) {
	w := 0
	for i, r := range row {
		n := 1
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
			n = 0
		default:
			if k := width.LookupRune(r).Kind(); k == width.EastAsianWide || k == width.EastAsianFullwidth {
				n = 2
			}
		}
		if w >= x && n > 0 {
			return row[:i], row[i:]
		}
		w += n
	}
	return row + strings.Repeat(" ", max(0, x-w)), ""
}

var (
	percentage = regexp.MustCompile(`(^|[\s(\[])[\d.]+%$`)
	// asking is what menus and questions say; a word of a path or user@host does not count.
	asking = regexp.MustCompile(`(?i)(^|\s)(password|passphrase|passcode|otp|select|choice|choose|option|enter|press|continue)([\s:?]|$)|请|选择|密码|^\?\s`)
	// place is a word a prompt that ends with > has and "mysql>", "Opt>" and ">>>" have not.
	place = regexp.MustCompile(`(^|[\s:(\[])[~/]|\w@\w`)
)

const (
	promptEnds   = "❯➜➤❱»›⟩▶λ\ue0b0\ue0b1\ue0b4\ue0b5" // the last four are powerline's right edges
	promptStarts = "❯➜➤λ"
)

// looksLikePrompt is whether text, which ends at the cursor and which the user typed nothing of, is a shell's
// prompt. It would rather miss one (tracking is then off, as the follow button tells) than type into something else.
func looksLikePrompt(text string) bool {
	p := []rune(strings.TrimRight(text, " "))
	if len(p) == 0 || asking.MatchString(string(p)) {
		return false
	}
	last, blank := p[len(p)-1], len(text) > len(string(p))
	doubled := len(p) > 1 && p[len(p)-2] == last // a progress bar's ####
	switch {
	case last == '$' || last == '#':
		return !doubled
	case !blank: // the other signs end ordinary output too; a prompt puts a blank after them
		return false
	case last == '%':
		return !doubled && !percentage.MatchString(string(p))
	case last == '>':
		return !doubled && place.MatchString(string(p))
	case strings.ContainsRune(promptEnds, last):
		return true
	case string(p) == "╰─": // powerlevel10k's second row
		return true
	}
	return len(p) > 2 && strings.ContainsRune(promptStarts, p[0]) && p[1] == ' ' // robbyrussell: ➜  ~
}

// inputState is what was sent to a session's shell, by the user, an agent or a snippet.
type inputState struct {
	any       bool
	last      time.Time
	submitted bool  // the last of it was Enter or Ctrl-C
	answered  bool  // a new line came after it
	total     int64 // bytes received so far
}

// replies are what a terminal answers a program by itself: attributes, cursor and mode reports, colors, focus.
var replies = regexp.MustCompile("^\x1b(?:\\[[?>=]?[\\d;]*[cRnt]|\\[\\?[\\d;]*(?:u|\\$y)|\\[[IO]|[P\\]_][^\x07\x1b]*(?:\x07|\x1b\\\\))")

// Write passes on what is sent to the shell and notes it, unless it is only the terminal's own replies.
func (r *recorder) Write(b []byte) (int, error) {
	r.noteInput(b)
	return r.Session.Write(b)
}

func (r *recorder) noteInput(b []byte) {
	for m := replies.Find(b); m != nil; m = replies.Find(b) {
		b = b[len(m):]
	}
	if len(b) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.input = inputState{any: true, last: time.Now(), submitted: slices.Contains([]byte("\r\n\x03"), b[len(b)-1]), total: r.total}
}

func (r *recorder) typedInput() inputState {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.input
	since := min(r.total-in.total, int64(len(r.buf)))
	in.answered = bytes.IndexByte(r.buf[int64(len(r.buf))-since:], '\n') >= 0
	in.total = r.total
	return in
}
