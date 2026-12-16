package shellintegration

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var osc = regexp.MustCompile("\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)")

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// ansiC reads a $'...' word the way bash and zsh do, for the escapes lineQuote writes.
func ansiC(word string) (string, bool) {
	if !strings.HasPrefix(word, "$'") || !strings.HasSuffix(word, "'") || len(word) < 3 {
		return "", false
	}
	body := word[2 : len(word)-1]
	var out strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '\'' {
			return "", false // an unescaped quote would end the word early
		}
		if c != '\\' {
			out.WriteByte(c)
			continue
		}
		i++
		if i == len(body) {
			return "", false
		}
		switch body[i] {
		case '\\':
			out.WriteByte('\\')
		case '\'':
			out.WriteByte('\'')
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case 'e':
			out.WriteByte(0x1b)
		default:
			return "", false
		}
	}
	return out.String(), true
}

var scriptAlphabet = []string{"a", "{", "}", "$", "'", "\"", "\\", "\n", "\t", "\r", "\x1b", " ", "中", "printf '\\033]7;%s\\a'", "\\n", "'\\''", "#", ";"}

func randomScript(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(20) {
		b.WriteString(scriptAlphabet[r.IntN(len(scriptAlphabet))])
	}
	return b.String()
}

// Fix 4f697e3 (one line). Property: lineQuote turns any script into one $'...' word on one line (no raw
// newline or carriage return, so the shell never stops at a "> " continuation prompt) that reads back as
// the script without its trailing newlines.
func TestPropLineQuoteIsOneLineAndExact(t *testing.T) {
	r := propRand()
	for range 20000 {
		s := randomScript(r)
		q := lineQuote(s)
		if strings.ContainsAny(q, "\n\r") {
			t.Fatalf("lineQuote(%q) = %q spans lines", s, q)
		}
		got, ok := ansiC(q)
		if !ok || got != strings.TrimRight(s, "\n") {
			t.Fatalf("lineQuote(%q) = %q reads back as %q (%v)", s, q, got, ok)
		}
	}
}

// Fix 4f697e3 (one line), checked against the real shells: bash (every one bashes finds) and zsh read
// lineQuote's word back as the script. The shells read the command on stdin, as they read what is typed
// into a session, not as an argument: on Windows Git's bash re-parses its command line by its own quoting
// rules and would not get the bytes the test sent.
func TestPropLineQuoteReadsBackInShells(t *testing.T) {
	r := propRand()
	var scripts []string
	var cmd strings.Builder
	cmd.WriteString("printf '%s\\001'")
	for range 200 {
		s := randomScript(r)
		scripts = append(scripts, s)
		cmd.WriteString(" " + lineQuote(s))
	}
	var shells [][]string
	for _, b := range bashes(t) {
		shells = append(shells, []string{b.path, "--noprofile", "--norc", "-s"})
	}
	if zsh, e := exec.LookPath("zsh"); e == nil {
		shells = append(shells, []string{zsh, "-f", "-s"})
	}
	for _, sh := range shells {
		run := exec.Command(sh[0], sh[1:]...)
		run.Stdin = strings.NewReader(cmd.String() + "\n")
		out, e := run.Output()
		if e != nil {
			t.Fatal(sh[0], e)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x01"), "\x01")
		if len(got) != len(scripts) {
			t.Fatalf("%s: %d words back, want %d", sh[0], len(got), len(scripts))
		}
		for i, s := range scripts {
			if got[i] != strings.TrimRight(s, "\n") {
				t.Fatalf("%s: %q read back as %q", sh[0], s, got[i])
			}
		}
	}
}

// Fix 4f697e3 (typed hook). Property: what the app types into a session (the manual Command for each shell
// and SourceLine for any row count) is one line, starts with a space (out of history), holds no control
// character a line editor would act on, and SourceLine ends in exactly one carriage return.
func TestPropTypedLinesAreSingleQuietLines(t *testing.T) {
	for _, shell := range []string{"bash", "zsh"} {
		c, e := Command(shell)
		if e != nil {
			t.Fatal(e)
		}
		if !strings.HasPrefix(c, " ") {
			t.Fatalf("%s command does not start with a space", shell)
		}
		for i, b := range []byte(c) {
			if b < 0x20 || b == 0x7f {
				t.Fatalf("%s command has control byte %#x at %d", shell, b, i)
			}
		}
	}
	r := propRand()
	for range 5000 {
		rows := r.IntN(1<<20) - 100
		line := SourceLine(rows)
		if !strings.HasPrefix(line, " ") || !strings.HasSuffix(line, "\r") || strings.Count(line, "\r") != 1 || strings.ContainsAny(line, "\n\x1b") {
			t.Fatalf("SourceLine(%d) = %q", rows, line)
		}
		arg := strings.TrimPrefix(strings.TrimSuffix(line, "\r"), sourceCommand)
		if rows <= 0 && arg != "" || rows > 0 && arg != " "+strconv.Itoa(rows) {
			t.Fatalf("SourceLine(%d) = %q", rows, line)
		}
	}
}

// cellWidth is the screen width of each rune the prompt alphabet below uses, written out by hand (CJK
// ideographs and the fullwidth letter take two cells, ESC none) rather than computed the way EchoRows does.
var cellWidth = map[rune]int{'u': 1, '@': 1, 'h': 1, ':': 1, '~': 1, '/': 1, '$': 1, '#': 1, ' ': 1, '中': 2, '目': 2, '录': 2, 'ａ': 2, 'é': 1, '\x1b': 0}

func cells(s string) int {
	w := 0
	for _, r := range s {
		n, ok := cellWidth[r]
		if !ok {
			panic(fmt.Sprintf("no width for %q", r))
		}
		w += n
	}
	return w
}

// Fix 4f697e3 (erase). Property: EchoRows is the number of rows the prompt (its trailing blank included)
// and the typed line occupy on a screen cols wide: the smallest n with n*cols >= their cell width, wide
// characters counting two cells; and no rows on a screen of no width.
func TestPropEchoRowsCoversThePromptAndLine(t *testing.T) {
	r := propRand()
	alphabet := []string{"u", "@", "h", ":", "~", "/", "$", "#", " ", "中", "目", "录", "ａ", "é", "\x1b"}
	typed := len(SourceLine(9)) - 1
	for range 20000 {
		var b strings.Builder
		for range r.IntN(120) {
			b.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		cols := r.IntN(200) - 5
		got := EchoRows(b.String(), cols)
		if cols <= 0 {
			if got != 0 {
				t.Fatalf("cols %d: %d rows", cols, got)
			}
			continue
		}
		w := cells(b.String()) + 1 + typed
		if got*cols < w || (got-1)*cols >= w {
			t.Fatalf("EchoRows(%q, %d) = %d for %d cells", b.String(), cols, got, w)
		}
	}
}

// Fix 4f697e3 (erase guard). Property: sourced with an argument, the file erases rows exactly when the
// argument is a non-empty run of digits, and prints nothing for any other argument, quotes and
// semicolons included. The arguments are quoted into the script sh reads on stdin rather than passed on its
// command line, which Git's sh on Windows would re-split and glob.
func TestPropFileErasesOnlyForARowCount(t *testing.T) {
	sh, e := exec.LookPath("sh")
	if e != nil {
		t.Skip("no sh")
	}
	file := filepath.Join(t.TempDir(), "osc7.sh")
	if e = os.WriteFile(file, []byte(File()), 0o600); e != nil {
		t.Fatal(e)
	}
	r := propRand()
	alphabet := []string{"0", "1", "9", "42", "x", ";", "'", " ", "-", "$(echo 1)", "中", "\\", "*"}
	args := []string{""}
	for range 120 {
		var b strings.Builder
		for range r.IntN(4) {
			b.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		args = append(args, b.String())
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	var script strings.Builder
	script.WriteString("f=" + quote(filepath.ToSlash(file)) + "\nfor a in")
	for _, a := range args {
		script.WriteString(" " + quote(a))
	}
	script.WriteString("; do ( set -- \"$a\"; . \"$f\" ) </dev/null 2>/dev/null; printf '\\001'; done\n")
	run := exec.Command(sh, "-s")
	run.Stdin = strings.NewReader(script.String())
	out, e := run.Output()
	if e != nil {
		t.Fatal(e)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x01"), "\x01")
	if len(got) != len(args) {
		t.Fatalf("%d outputs for %d args", len(got), len(args))
	}
	for i, a := range args {
		digits := a != "" && strings.Trim(a, "0123456789") == ""
		want := ""
		if digits {
			want = fmt.Sprintf("\x1b[%sA\r\x1b[J", a)
		}
		// The hook itself reports the directory (OSC 7) when it loads; only the erase is under test.
		if g := osc.ReplaceAllString(got[i], ""); g != want {
			t.Fatalf("argument %q printed %q, want %q", a, g, want)
		}
	}
}
