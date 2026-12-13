package agent

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/width"
)

// Foreground exec types the command into the session's tab, where the user can watch it, and waits for
// it to end. It runs as whoever the tab's shell is (root after `sudo -i`), in the tab's directory.
//
// How the end is seen:
//   - A shell that marks its commands (OSC 133, set up by directory tracking) reports the end and the
//     exit code: the command is typed as is.
//   - A shell that does not, or a shell started inside a marked command (sudo -i, su, ssh, docker exec):
//     the command is wrapped as `{ command<newline>}` followed by a printf of an end marker with $?. The
//     tab shows the suffix; it works in sh-compatible shells (not fish). Such a command that outlives its
//     wait keeps the tab busy for later execs until its marker shows up, or session_send_signal
//     interrupt clears it (the user ending it by hand is not seen).
//
// A tab whose screen belongs to a full-screen program, or that runs another command, is `busy`: typing
// there would feed that program, not a shell. So is a tab whose input line already holds text (typed by
// the agent without Enter, or seen after the prompt of a marked shell): the command would be appended to
// a line nobody judged. Text left on the line of an unmarked shell cannot be seen.

// foregroundLimit caps what a foreground exec returns, as the background channel caps its output.
const foregroundLimit = 512 << 10

// shellWords splits a command line into words, honouring quotes and backslashes. ok is false when the
// line holds an operator (; | & && || < > $( `): it is then more than one plain command.
func shellWords(line string) (words []string, ok bool) {
	var w strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				w.WriteByte(c)
			}
		case quote == '"':
			switch {
			case c == '"':
				quote = 0
			case c == '\\' && i+1 < len(line):
				i++
				w.WriteByte(line[i])
			case c == '`' || c == '$' && i+1 < len(line) && line[i+1] == '(':
				return nil, false
			default:
				w.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == '\\' && i+1 < len(line):
			i++
			w.WriteByte(line[i])
			in = true
		case c == ' ' || c == '\t':
			if in {
				words, in = append(words, w.String()), false
				w.Reset()
			}
		case strings.IndexByte(";|&<>()`\n", c) >= 0 || c == '$' && i+1 < len(line) && line[i+1] == '(':
			return nil, false
		case c == '#' && !in:
			i = len(line)
		default:
			w.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, w.String())
	}
	return words, quote == 0
}

var interactiveShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "ash": true, "mksh": true}

// nestedShell reports whether line, a command the tab is running, is an interactive shell (or a login to
// one): commands typed into the tab then go to that shell, which does not mark them. Anything else (a
// script, `bash -c`, `ssh host cmd`, a REPL in a container) reads the tab as its own input.
func nestedShell(line string) bool {
	f, ok := shellWords(line)
	if !ok {
		return false
	}
	return nestedWords(f)
}

func nestedWords(f []string) bool {
	for len(f) > 0 && (f[0] == "exec" || f[0] == "command" || f[0] == "env" || isAssignment(f[0])) {
		f = f[1:]
	}
	if len(f) == 0 {
		return false
	}
	base := func(s string) string { return s[strings.LastIndexByte(s, '/')+1:] }
	cmd, args := base(f[0]), f[1:]
	switch {
	case interactiveShells[cmd]:
		return shellArgsInteractive(args)
	case cmd == "su":
		return suInteractive(args)
	case cmd == "sudo" || cmd == "doas":
		return sudoInteractive(args)
	case cmd == "ssh":
		return sshInteractive(args)
	case cmd == "mosh":
		_, rest := positional(args, "p", []string{"--ssh", "--port", "--predict", "--server", "--client", "--family", "--bind-server", "--experimental-remote-ip"})
		return len(rest) == 1 // a host and no `-- command`
	case cmd == "docker" || cmd == "podman" || cmd == "nerdctl":
		return containerExecShell(args)
	case cmd == "kubectl" || cmd == "oc":
		return kubectlExecShell(args)
	case cmd == "machinectl":
		i := slices.Index(args, "shell")
		return i >= 0 && len(args)-i <= 2 // `machinectl shell [user@]machine`, no command
	}
	return false
}

func isAssignment(w string) bool {
	i := strings.IndexByte(w, '=')
	return i > 0 && !strings.HasPrefix(w, "-")
}

// positional parses options, short ones possibly clustered (-it, -p22), and returns the options seen and
// the arguments left once the first positional one is reached. withValue lists the short options that take
// a value (as one string of letters) and the long ones that do when written without `=`.
func positional(args []string, withValue string, longWithValue []string) (opts []string, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return opts, args[i+1:]
		case strings.HasPrefix(a, "--"):
			opts = append(opts, a)
			if !strings.Contains(a, "=") && slices.Contains(longWithValue, a) {
				i++
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				opts = append(opts, "-"+string(a[j]))
				if strings.IndexByte(withValue, a[j]) >= 0 {
					if j == len(a)-1 {
						i++ // the value is the next word
					}
					break
				}
			}
		default:
			return opts, args[i:]
		}
	}
	return opts, nil
}

// shellArgsInteractive: a shell started with options only (-l, -i, --login, -o vi), no script, no -c.
func shellArgsInteractive(args []string) bool {
	opts, rest := positional(args, "oO", []string{"--rcfile", "--init-file"})
	return len(rest) == 0 && !slices.Contains(opts, "-c") && !slices.Contains(opts, "--command")
}

// suInteractive: `su`, `su -`, `su - user`; not with -c or extra arguments for the shell.
func suInteractive(args []string) bool {
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-" || a == "-l" || a == "--login" || a == "-m" || a == "-p" || a == "--preserve-environment":
		case a == "-s" || a == "--shell" || a == "-g" || a == "--group" || a == "-G" || a == "--supp-group" || a == "-w" || a == "--whitelist-environment":
			i++
		case strings.HasPrefix(a, "--command") || strings.HasPrefix(a, "--session-command"):
			return false
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'c'): // -c, -lc, -c'cmd'
			return false
		case strings.HasPrefix(a, "-"):
		default:
			rest = append(rest, a)
		}
	}
	return len(rest) <= 1
}

// sudoInteractive: `sudo -i`, `sudo -s` (without a command), or sudo running an interactive shell or su.
func sudoInteractive(args []string) bool {
	opts, rest := positional(args, "ugUCDhprtTRc", []string{"--user", "--group", "--other-user", "--close-from", "--chdir", "--host", "--prompt", "--role", "--type", "--command-timeout", "--chroot"})
	if slices.Contains(opts, "-i") || slices.Contains(opts, "-s") || slices.Contains(opts, "--login") || slices.Contains(opts, "--shell") {
		return len(rest) == 0
	}
	return nestedWords(rest)
}

// sshInteractive: `ssh [options] host` with no remote command and nothing that stops it from giving a shell.
func sshInteractive(args []string) bool {
	opts, rest := positional(args, "BbcDEeFIiJLlmOopQRSWw", nil)
	for _, o := range opts {
		switch o {
		case "-N", "-W", "-O", "-f", "-G", "-V", "-Q", "-s":
			return false
		}
	}
	return len(rest) == 1
}

// containerExecShell: `docker exec -it ctr sh` (or `docker compose exec svc bash`), only when the
// program it starts is an interactive shell.
func containerExecShell(args []string) bool {
	i := slices.Index(args, "exec")
	if i < 0 {
		return false
	}
	compose := slices.Contains(args[:i], "compose") // compose gives a tty and stdin unless -T
	opts, rest := positional(args[i+1:], "euw", []string{"--env", "--env-file", "--user", "--workdir", "--detach-keys", "--index"})
	tty := slices.Contains(opts, "-t") || slices.Contains(opts, "--tty")
	stdin := slices.Contains(opts, "-i") || slices.Contains(opts, "--interactive")
	if compose {
		tty, stdin = !slices.Contains(opts, "-T") && !slices.Contains(opts, "--no-TTY"), true
	}
	if !tty || !stdin || slices.Contains(opts, "-d") || slices.Contains(opts, "--detach") || len(rest) < 2 {
		return false
	}
	return nestedWords(rest[1:])
}

// kubectlExecShell: `kubectl exec -it pod [-c ctr] -- sh`.
func kubectlExecShell(args []string) bool {
	i, dash := slices.Index(args, "exec"), slices.Index(args, "--")
	if i < 0 || dash < i {
		return false
	}
	// Options may come before or after the pod name: look at every word before `--`.
	var opts []string
	for _, a := range args[i+1 : dash] {
		if strings.HasPrefix(a, "-") {
			o, _ := positional([]string{a}, "", nil)
			opts = append(opts, o...)
		}
	}
	tty := slices.Contains(opts, "-t") || slices.Contains(opts, "--tty")
	stdin := slices.Contains(opts, "-i") || slices.Contains(opts, "--stdin")
	return tty && stdin && nestedWords(args[dash+1:])
}

// continued reports why the shell would wait for more lines after command (a trailing backslash, an open
// quote, a here-document on one line), leaving the tab at its continuation prompt: "" when it would not.
func continued(command string) string {
	trimmed := strings.TrimRight(command, " \t\n")
	if n := len(trimmed) - len(strings.TrimRight(trimmed, "\\")); n%2 == 1 {
		return "it ends with a backslash"
	}
	quote, word := byte(0), false
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case quote == '$': // $'...' takes backslash escapes
			if c == '\\' {
				i++
			} else if c == '\'' {
				quote = 0
			}
		case quote == '"':
			if c == '\\' {
				i++
			} else if c == '"' {
				quote = 0
			}
		case c == '\\':
			i++
			word = true
		case c == '$' && i+1 < len(command) && command[i+1] == '\'':
			quote, word = '$', true
			i++
		case c == '\'' || c == '"':
			quote, word = c, true
		case c == '#' && !word:
			for i < len(command) && command[i] != '\n' {
				i++
			}
			word = false
		case strings.HasPrefix(command[i:], "$((") || strings.HasPrefix(command[i:], "(("):
			// Arithmetic: `1<<2` in it is a shift, not a here-document.
			if j := strings.Index(command[i:], "))"); j >= 0 {
				i += j + 1
			}
			word = true
		case strings.HasPrefix(command[i:], "<<<"): // a here-string is one word
			i += 2
			word = false
		case strings.HasPrefix(command[i:], "<<"):
			// A here-document's body is free text: quotes in it are not the shell's.
			if !strings.Contains(command[i:], "\n") {
				return "it starts a here-document without its body"
			}
			return ""
		case c == ' ' || c == '\t' || c == '\n' || strings.IndexByte(";&|()<>", c) >= 0:
			word = false
		default:
			word = true
		}
	}
	if quote != 0 {
		return "it leaves a quote open"
	}
	return ""
}

// needsGroup reports whether `command ; printf ...` would break on one line: a # comment would swallow the
// suffix, a trailing ; or & would make `; ;` or `& ;` a syntax error, a here-document needs its own lines.
func needsGroup(command string) bool {
	t := strings.TrimRight(command, " \t")
	return strings.ContainsAny(command, "#\n") || strings.Contains(command, "<<") || strings.HasSuffix(t, ";") || strings.HasSuffix(t, "&")
}

// osc133 matches a shell integration mark; group 1 is its kind (A prompt, B input, C command, D end).
var osc133 = regexp.MustCompile("\x1b\\]133;([A-D])[^\x07\x1b]*(?:\x07|\x1b\\\\)")

// pendingInput reports whether the tab's command line already holds text, judged from raw, the tab's
// latest output, in a shell that marks its prompts: what was drawn after the last 133;B (the end of the
// prompt) left of the cursor. Text right of the cursor is not counted: a right prompt (RPROMPT) or an
// autosuggestion draws there. Without a B mark nothing is known and false is returned.
func pendingInput(raw string) bool {
	marks := osc133.FindAllStringSubmatchIndex(raw, -1)
	if len(marks) == 0 {
		return false
	}
	last := marks[len(marks)-1]
	if raw[last[2]:last[3]] != "B" {
		return false
	}
	// The column the input starts at: the width of the prompt's last line.
	before := CleanOutput(raw[:last[0]])
	before = before[strings.LastIndexByte(before, '\n')+1:]
	start := 0
	for _, r := range before {
		start += runeWidth(r)
	}
	cells := map[int]rune{}
	col := start
	s := raw[last[1]:]
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\n':
			return true // the line wrapped or holds several: text is there
		case c == '\r':
			col = 0
			i++
		case c == '\b':
			col = max(0, col-1)
			i++
		case c == '\t':
			col = (col/8 + 1) * 8
			i++
		case c == 0x1b && i+1 < len(s) && s[i+1] == '[':
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j >= len(s) {
				i = j
				break
			}
			params := s[i+2 : j]
			n, e := strconv.Atoi(params)
			if e != nil || n == 0 {
				n = 1
			}
			switch s[j] {
			case 'C':
				col += n
			case 'D':
				col = max(0, col-n)
			case 'G':
				col = n - 1
			case 'K':
				for k := range cells {
					if params == "2" || params == "1" && k <= col || params != "1" && k >= col {
						delete(cells, k)
					}
				}
			case 'P': // delete n characters: the rest of the line moves left
				next := map[int]rune{}
				for k, r := range cells {
					if k < col {
						next[k] = r
					} else if k >= col+n {
						next[k-n] = r
					}
				}
				cells = next
			case '@': // insert n blanks
				next := map[int]rune{}
				for k, r := range cells {
					if k < col {
						next[k] = r
					} else {
						next[k+n] = r
					}
				}
				cells = next
			case 'X':
				for k := col; k < col+n; k++ {
					delete(cells, k)
				}
			}
			i = j + 1
		case c == 0x1b:
			// OSC, DCS and two-byte escapes draw nothing.
			if m := escapeAt(s[i:]); m > 0 {
				i += m
			} else {
				i++
			}
		case c < 0x20 || c == 0x7f:
			i++
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			cells[col] = r
			if w := runeWidth(r); w == 2 {
				cells[col+1] = 0
				col += 2
			} else {
				col++
			}
			i += n
		}
	}
	for k, r := range cells {
		if r != 0 && r != ' ' && k >= start && k < col {
			return true
		}
	}
	// What was drawn from the input start on without a gap, blanks included, is the line too, also right
	// of the cursor (text left there and Home pressed): ` && reboot` would follow the command. A right
	// prompt is reached by moving the cursor, which leaves a gap.
	for k := start; ; k++ {
		r, drawn := cells[k]
		if !drawn {
			return false
		}
		if r != 0 && r != ' ' {
			return true
		}
	}
}

var escSeq = regexp.MustCompile("^\x1b(?:\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[P_^][^\x1b]*\x1b\\\\|[()#%][0-9A-Za-z]|.)")

func escapeAt(s string) int {
	if m := escSeq.FindStringIndex(s); m != nil {
		return m[1]
	}
	return 0
}

func runeWidth(r rune) int {
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// unendedExec is a foreground exec in a shell that does not mark its commands that was still running when
// its wait ran out: the tab is busy until its end marker shows up.
type unendedExec struct {
	end    *regexp.Regexp
	cursor int64 // the output cursor before the command was typed
	line   string
}

// stillRunning reports whether the exec waited for in u has not printed its end marker yet.
func (g *Gateway) stillRunning(target string, u unendedExec) bool {
	o, e := g.backend.Output(target, max(0, u.cursor-redactContext))
	if e != nil {
		return true
	}
	text, _ := freshText(o, u.cursor)
	return !u.end.MatchString(text)
}

// markedSlice cuts o, the raw output since cursor since, to what a marked command printed: from its 133;C
// mark (after the echo of the typed line) to its 133;D mark, or the 133;A mark of the next prompt. It
// returns the output to read, the cursor to read it from, and whether the echo and the prompt were cut by
// marks (the C mark was found, the D/A mark was found).
func markedSlice(o Output, since int64) (Output, int64, bool, bool) {
	at := int(since - (o.Cursor - int64(len(o.Data))))
	if at < 0 || at > len(o.Data) {
		return o, since, false, false
	}
	echoCut, promptCut := false, false
	from := at
	for _, m := range osc133.FindAllStringSubmatchIndex(o.Data[at:], -1) {
		kind := o.Data[at+m[2] : at+m[3]]
		switch {
		case kind == "C" && !echoCut:
			from, echoCut = at+m[1], true
			continue
		case kind == "D" || kind == "A":
			cut := at + m[0]
			o.Cursor -= int64(len(o.Data) - cut)
			o.Data = o.Data[:cut]
			promptCut = true
		default:
			continue
		}
		break
	}
	return o, since + int64(from-at), echoCut, promptCut
}

func (g *Gateway) foreground(ctx context.Context, a Arguments) Result {
	sh, known := g.backend.Shell(a.Target)
	if !known {
		return fail("unavailable", "exec needs a remote SSH session; local shells are not supported")
	}
	if sh.Alt {
		return fail("busy", "a full-screen program has this tab (vim, less, tmux, htop): exec would type into it. Use session_send_text for it, or ask the user")
	}
	marked := sh.Integrated && !sh.Running
	if sh.Integrated && sh.Running && !nestedShell(sh.Line) {
		what := "a command"
		if sh.Line != "" {
			what = "`" + Redact(sh.Line) + "`"
		}
		return fail("busy", what+" is still running in this tab: wait for it, interrupt it with session_send_signal, or ask the user")
	}
	g.mu.Lock()
	u, waiting := g.unended[a.Target]
	typed := g.typed[a.Target]
	g.mu.Unlock()
	if waiting {
		if g.stillRunning(a.Target, u) {
			return fail("busy", "`"+u.line+"`, run earlier, has not printed its end marker yet: it may still be running in this tab. Wait for it, or interrupt it with session_send_signal (which also clears this)")
		}
		g.mu.Lock()
		delete(g.unended, a.Target)
		g.mu.Unlock()
	}
	// Typed after text already on the line, the command would become part of it: a line nobody judged.
	const lineHasText = "the tab's input line already has text; ask the user, or clear it with session_send_signal interrupt (Ctrl-C) first"
	// What was typed on the alternate screen went to the full-screen program, now gone, not to this line.
	if !typed.alt && (len(typed.buf) > 0 || typed.unknown) {
		return fail("busy", lineHasText)
	}
	if why := continued(a.Command); why != "" {
		return fail("invalid_argument", "the shell would wait for more input: "+why)
	}
	before, e := g.backend.Output(a.Target, -1)
	if e != nil {
		return failErr(e)
	}
	if marked {
		tail, e := g.backend.Output(a.Target, max(0, before.Cursor-4<<10))
		if e != nil {
			return failErr(e)
		}
		if pendingInput(tail.Data) {
			return fail("busy", lineHasText)
		}
		before.Cursor = tail.Cursor
	}
	command := a.Command
	if strings.Contains(command, "\n") || !marked && needsGroup(command) {
		// One command for the shell: it ends once, with one status. The closing brace on a line of its own
		// keeps a trailing ;, &, # comment or here-document from swallowing or breaking what follows.
		// A plain one-line command keeps `command ; printf ...`, which csh-family shells also run.
		command = "{ " + command + "\n}"
	}
	id := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	var end *regexp.Regexp
	if !marked {
		// Printed as two words joined: the echo of the typed line never matches, only the output does.
		command += ` ; printf '\n%s%s %s\n' __NS_END_ ` + id + ` "$?"`
		end = regexp.MustCompile(`(?m)^__NS_END_` + id + ` (\d+)$`)
	}
	sent := time.Now()
	if e = g.backend.Control(a.Target, command+"\r"); e != nil {
		return failErr(e)
	}
	g.mu.Lock()
	g.typed[a.Target] = typedLine{alt: g.typed[a.Target].alt} // the line was entered: nothing half-typed
	if end != nil {
		if len(g.unended) > 256 {
			g.unended = map[string]unendedExec{}
		}
		// Until the marker is seen: a timeout leaves this in place and later execs are refused as busy.
		g.unended[a.Target] = unendedExec{end: end, cursor: before.Cursor, line: Redact(a.Command)}
	}
	g.mu.Unlock()
	finished := func() {
		g.mu.Lock()
		delete(g.unended, a.Target)
		g.mu.Unlock()
	}
	halt := func() Result {
		// The emergency stop interrupts the command, as it kills a background one.
		e := g.backend.Control(a.Target, controls["interrupt"])
		finished()
		if e != nil {
			return fail("forbidden", "emergency stop; Ctrl-C could not be sent to the tab: "+e.Error())
		}
		return fail("forbidden", "emergency stop: the command was interrupted (Ctrl-C)")
	}
	echoed := strings.Count(command, "\n") + 1
	result := ExecResult{SessionID: a.Target, Mode: ExecForeground, ActualCWD: Redact(sh.Cwd)}
	// trim keeps the command's output from what the tab printed: when the start was lost (more output
	// than one read holds) the first lines are output too, not the echo, and the result is truncated.
	trim := func(text string, lost, prompt bool) {
		n := echoed
		if lost {
			n = 0
			text = dropLostEcho(text, command, end != nil)
		}
		result.Output, result.Truncated = trimEcho(text, n, prompt)
		result.Truncated = result.Truncated || lost
	}
	for {
		o, e := g.backend.Output(a.Target, max(0, before.Cursor-redactContext))
		if e != nil {
			return failErr(e)
		}
		text, lost := freshText(o, before.Cursor)
		if end != nil {
			if m := end.FindStringSubmatchIndex(text); m != nil {
				finished()
				code, _ := strconv.Atoi(text[m[2]:m[3]])
				result.ExitCode = Exit(code)
				// The marker's own leading newline is not the command's.
				trim(strings.TrimSuffix(strings.ReplaceAll(text[:m[0]], "\r\n", "\n"), "\n"), lost, false)
				return ok(result)
			}
		} else if now, known := g.backend.Shell(a.Target); known && !now.Running && now.Last != nil && now.Last.End.After(sent) {
			if now.Last.HasExit {
				result.ExitCode = Exit(now.Last.Exit)
			}
			// The output up to the end may still be on its way in a later read: one more look.
			if o2, e := g.backend.Output(a.Target, max(0, before.Cursor-redactContext)); e == nil {
				o = o2
			}
			cut, from, echoCut, promptCut := markedSlice(o, before.Cursor)
			text, lost = freshText(cut, from)
			if echoCut {
				result.Output, result.Truncated = trimEcho(text, 0, !promptCut)
				result.Truncated = result.Truncated || lost
			} else {
				trim(text, lost, !promptCut)
			}
			return ok(result)
		}
		select {
		case <-ctx.Done():
			if g.Halted() {
				return halt()
			}
			// Not an error: the command goes on in the tab, where the user sees it.
			result.WaitTimedOut = true
			trim(text, lost, false)
			return ok(result)
		case <-time.After(readPoll):
		}
		if g.Halted() {
			return halt()
		}
	}
}

// dropLostEcho removes what is left of the echo of the typed command from text whose start was lost:
// the kept window can begin inside the echo. With unique, the typed text ends in a line no output
// prints (the end marker's random id), so the echo is found among the first lines wherever the window
// starts in it; otherwise only a first line that is the end of the last typed line is the echo. The
// first line is a cut-off piece of a line either way, and dropped when empty.
func dropLostEcho(text, command string, unique bool) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	typed := strings.Split(command, "\n")
	last := typed[len(typed)-1]
	if last == "" {
		return text
	}
	if unique {
		rest := text
		for range typed {
			i := strings.IndexByte(rest, '\n')
			if i < 0 {
				break
			}
			if strings.HasSuffix(rest[:i], last) {
				return rest[i+1:]
			}
			rest = rest[i+1:]
		}
	}
	first, rest, more := strings.Cut(text, "\n")
	if first == "" && more {
		return rest // the window starts at the end of a line: of the echo, or of output cut off before it
	}
	if first != "" && strings.HasSuffix(last, first) {
		if !more {
			return "" // nothing but the echo's end is kept
		}
		return rest
	}
	return text
}

// trimEcho takes what the tab printed after the command was typed and keeps the command's output: it
// drops the echo of the typed lines and, when prompt is true, the prompt line that follows the end.
func trimEcho(text string, echoed int, prompt bool) (string, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for range echoed {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			text = ""
			break
		}
		text = text[i+1:]
	}
	if prompt {
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			text = text[:i+1]
		} else {
			text = ""
		}
	}
	text = strings.TrimSuffix(text, "\n")
	if len(text) > foregroundLimit {
		return text[:foregroundLimit], true
	}
	return text, false
}
