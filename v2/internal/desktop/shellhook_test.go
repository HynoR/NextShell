package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/shellintegration"
	"nextshell.dev/v2/internal/testutil"
)

// inbox is awaitEvent that keeps the events a Poll returned beyond the one asked for: on a fast machine the
// session and the hook's verdict arrive in the same batch.
type inbox struct {
	t    *testing.T
	p    *Platform
	held []appui.Event
}

func (b *inbox) await(pick func(appui.Event) bool) appui.Event {
	b.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		b.held = append(b.held, b.p.Poll()...)
		for i, e := range b.held {
			if pick(e) {
				b.held = append(b.held[:i], b.held[i+1:]...)
				return e
			}
		}
	}
	b.t.Fatal("event timeout")
	return appui.Event{}
}

func autoIntegration(t *testing.T, mode string) *Platform {
	t.Helper()
	p := desktopFixture(t)
	prefs := p.Preferences()
	prefs.ShellIntegration = mode
	if e := p.SavePreferences(prefs); e != nil {
		t.Fatal(e)
	}
	return p
}

// The hook is installed and typed by the platform alone: this test has no window, so no frame ever runs.
// (The old code did it from the window's frame loop, which a hidden window does not run.)
func TestAutoShellIntegrationTypesTheLineAtThePromptWithoutAWindow(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	t.Setenv("SHELL", "/bin/bash")
	p := autoIntegration(t, "") // the default
	server := testServer(t)
	p.Connect(server.Options().Connection)
	s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
	t.Cleanup(func() { p.CloseSession(s.ID) })
	file := filepath.Join(server.Root, ".cache/nextshell/osc7.sh")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, e := os.Stat(file); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server never got the hook file")
		}
	}
	time.Sleep(300 * time.Millisecond) // the file is there, the prompt is not: nothing may be typed
	if strings.Contains(s.Terminal.Text(), "osc7.sh") {
		t.Fatal("typed before the prompt:", s.Terminal.Text())
	}
	s.Terminal.Feed([]byte("tester@host:~$ "))
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.Terminal.Text(), ". ~/.cache/nextshell/osc7.sh"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the line was not typed at the prompt:", s.Terminal.Text())
		}
	}
	// It says how many rows to erase: the prompt and the line fit one row of a wide terminal.
	if !strings.Contains(s.Terminal.Text(), " . ~/.cache/nextshell/osc7.sh 1") {
		t.Fatal("no row count:", s.Terminal.Text())
	}
	if r := awaitEvent(t, p, func(e appui.Event) bool { return e.ShellHook != nil }).ShellHook; r.Session != s.ID || r.Err != nil {
		t.Fatal("hook result", r)
	}
	// once only
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(s.Terminal.Text(), ". ~/.cache/nextshell/osc7.sh"); n != 1 {
		t.Fatal("typed", n, "times")
	}
}

// A reconnect starts a new shell, so it gets the line again; the file is on the server already and is not rewritten.
func TestAutoShellIntegrationRunsForReconnectedSessionsToo(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	t.Setenv("SHELL", "/bin/bash")
	p := autoIntegration(t, "auto")
	server := testServer(t)
	events := &inbox{t: t, p: p}
	p.Connect(server.Options().Connection)
	first := events.await(func(e appui.Event) bool { return e.Session != nil }).Session
	t.Cleanup(func() { p.CloseSession(first.ID) })
	line := ". ~/.cache/nextshell/osc7.sh"
	first.Terminal.Feed([]byte("tester@host:~$ "))
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(first.Terminal.Text(), line); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first session did not get the line:", first.Terminal.Text())
		}
	}
	file := filepath.Join(server.Root, ".cache/nextshell/osc7.sh")
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if e := os.Chtimes(file, old, old); e != nil {
		t.Fatal(e)
	}

	p.Reconnect(first)
	next := events.await(func(e appui.Event) bool { return e.Session != nil && e.Session.Replaces == first.ID }).Session
	t.Cleanup(func() { p.CloseSession(next.ID) })
	time.Sleep(300 * time.Millisecond) // no prompt yet: nothing typed
	if strings.Contains(next.Terminal.Text(), "osc7.sh") {
		t.Fatal("typed before the prompt:", next.Terminal.Text())
	}
	next.Terminal.Feed([]byte("tester@host:~$ "))
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(next.Terminal.Text(), line); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the reconnected session did not get the line:", next.Terminal.Text())
		}
	}
	if fi, e := os.Stat(file); e != nil || !fi.ModTime().Equal(old) {
		t.Fatal("the hook file was rewritten although its content is the same", e)
	}
}

func TestAutoShellIntegrationReportsAndTypesNothingWhenTheServerCannotOrNoPromptShows(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	for name, tc := range map[string]struct {
		shell, want string
		prompt      bool
	}{
		"fish":      {"/usr/bin/fish", "not bash or zsh", true},
		"no prompt": {"/bin/bash", "等待终端提示符超时", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("SHELL", tc.shell)
			defer func(d time.Duration) { hookBudget = d }(hookBudget)
			hookBudget = 400 * time.Millisecond
			p := autoIntegration(t, "auto")
			events := &inbox{t: t, p: p}
			p.Connect(testServer(t).Options().Connection)
			s := events.await(func(e appui.Event) bool { return e.Session != nil }).Session
			t.Cleanup(func() { p.CloseSession(s.ID) })
			if tc.prompt {
				s.Terminal.Feed([]byte("tester@host:~$ "))
			}
			r := events.await(func(e appui.Event) bool { return e.ShellHook != nil }).ShellHook
			if r.Session != s.ID || r.Err == nil || !strings.Contains(r.Err.Error(), tc.want) {
				t.Fatalf("%+v", r)
			}
			time.Sleep(100 * time.Millisecond)
			if strings.Contains(s.Terminal.Text(), "osc7.sh") {
				t.Fatal("typed into the session:", s.Terminal.Text())
			}
		})
	}
}

func TestShellIntegrationManualOffAndLocalLeaveTheSessionAlone(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	for _, mode := range []string{"manual", "off"} {
		p := autoIntegration(t, mode)
		server := testServer(t)
		p.Connect(server.Options().Connection)
		s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
		s.Terminal.Feed([]byte("tester@host:~$ "))
		time.Sleep(300 * time.Millisecond)
		if server.Execs.Load() != 0 || strings.Contains(s.Terminal.Text(), "osc7.sh") {
			t.Fatalf("mode %q touched the server or the terminal", mode)
		}
		p.CloseSession(s.ID)
	}
	p := autoIntegration(t, "auto")
	p.Local()
	l := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(l.Terminal.Text(), "osc7.sh") {
		t.Fatal("a local shell got the hook")
	}
}

func TestLooksLikePrompt(t *testing.T) {
	for _, s := range []string{
		"tester@host:~$ ", "tester@host:~$", "[root@panel ~]# ", "# ", "$ ", "bash-5.1$ ", "web1% ", "user@host ~/dir> ", "/srv> ",
		"➜  ~ ", "➜  repo git:(main) ✗ ", "❯ ", "~/repo main ❯ ", "❯❯❯ ", "λ ", "λ ~/x ", "~ » ", "user@host ~/dir ➜ ", "└─$ ", "╰─➤ ", "╰─ ", " ~ \ue0b0 ",
	} {
		if !looksLikePrompt(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{
		"", "   ", "Password: ", "password for root: ", "login: ", "Continue? [Y/n] ", "Overwrite (y/n)? ", "Press any key to continue ", "Enter choice # ", "请选择 > ", "请输入编号 $ ",
		"Opt> ", "[Host]> ", "Select [1/3] > ", "? Username › ", "mysql> ", "MariaDB [(none)]> ", ">>> ", "> ", "Downloading 45% ", "45%", "Preparing... ####", "==>", "Last login: Mon",
		"  ➜  Local: http://localhost:5173/ ", "➜", "❯", "➜  ~", "Welcome to Ubuntu 24.04 ", "*** WARNING *** ", "(gdb) ", "└──── ",
	} {
		if looksLikePrompt(s) {
			t.Errorf("took %q for a prompt", s)
		}
	}
}

// screen is a terminal of 80 by 6 that shows out.
func screen(t *testing.T, out string) *terminal.Terminal {
	t.Helper()
	tm, e := terminal.New(terminal.Options{Command: []string{"/bin/sleep", "60"}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { tm.Close() })
	tm.Resize(80, 6)
	tm.Feed([]byte(out))
	return tm
}

// The cursor decides: what stands left of it on the last line, the cells that takes as the terminal drew it.
func TestReadPromptFollowsTheCursor(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	long := "中文 repo " + strings.Repeat("a", 90) + " ❯ "
	for name, tc := range map[string]struct {
		out  string
		want promptAt
	}{
		"glyph":             {"motd\r\n\x1b[1;32m➜  \x1b[36m~\x1b[0m ", promptAt{"➜  ~ ", 5}},
		"link, directory":   {"\x1b]7;file://h/a\x07\x1b]8;;http://x\x07~\x1b]8;;\x07 $ ", promptAt{"~ $ ", 4}},
		"emoji, combining":  {"⚡ e\u0301 $ ", promptAt{"⚡ e\u0301 $ ", 7}},
		"scrollback":        {strings.Repeat("line\r\n", 40) + "❯ ", promptAt{"❯ ", 2}},
		"cleared":           {strings.Repeat("line\r\n", 40) + "\x1b[H\x1b[2J❯ ", promptAt{"❯ ", 2}},
		"wrapped":           {"out\r\n" + long, promptAt{long, 103}},
		"right prompt":      {"❯ \x1b7\x1b[60C12:30\x1b8", promptAt{"❯ ", 2}},
		"two lines":         {"~/repo main\r\n❯ ", promptAt{"❯ ", 2}},
		"command runs":      {"❯ sleep 9\r\n", promptAt{}},
		"text at cursor":    {"❯ option one\x1b[10D", promptAt{}},
		"menu under cursor": {"❯ \r\n  two\x1b[1;3H", promptAt{}},
		"full screen":       {"\x1b[?1049h\x1b[Hroot@x:~# ", promptAt{}},
	} {
		tm := screen(t, tc.out)
		cols, rows := tm.Size()
		if got := readPrompt(tm.Snapshot(), tm.Text(), cols, rows); got != tc.want {
			t.Errorf("%s: %+v, want %+v\n%q", name, got, tc.want, tm.Snapshot())
		}
	}
}

func TestOnlyWhatIsTypedCountsAsInput(t *testing.T) {
	r := &recorder{}
	for _, reply := range []string{"\x1b[?62;22c", "\x1b[>1;10;0c", "\x1b[3;1R", "\x1b[?2026;2$y", "\x1b]11;rgb:00/00/00\x1b\\", "\x1bP1$r0m\x1b\\", "\x1b[I", "\x1b[?0u\x1b[?62c"} {
		if r.noteInput([]byte(reply)); r.typedInput().any {
			t.Fatalf("%q is the terminal's own reply", reply)
		}
	}
	for _, in := range []string{"l", "\r", "\x1b[A", "\x1b[200~ls\x1b[201~", "\x1b[?62cl", "\x1b[97u"} {
		r := &recorder{}
		if r.noteInput([]byte(in)); !r.typedInput().any {
			t.Fatalf("%q was typed", in)
		}
	}
}

func hookSession(t *testing.T) (*Platform, *appui.Session) {
	t.Helper()
	testutil.RequirePOSIXRemote(t)
	t.Setenv("SHELL", "/bin/zsh")
	p := autoIntegration(t, "")
	p.Connect(testServer(t).Options().Connection)
	s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
	t.Cleanup(func() { p.CloseSession(s.ID) })
	return p, s
}

func TestAutoShellIntegrationTypesAtAGlyphPrompt(t *testing.T) {
	p, s := hookSession(t)
	s.Terminal.Feed([]byte("Last login: today\r\n➜  ~ "))
	if r := awaitEvent(t, p, func(e appui.Event) bool { return e.ShellHook != nil }).ShellHook; r.Err != nil {
		t.Fatal(r.Err)
	}
	waitUntil(t, "the line", func() bool { return strings.Contains(s.Terminal.Text(), "➜  ~  . ~/.cache/nextshell/osc7.sh 1") })
}

// Text the user has begun gets nothing appended, and the session is given up without a word in the terminal.
func TestAutoShellIntegrationLeavesTheUsersTextAlone(t *testing.T) {
	defer func(d time.Duration) { hookBudget = d }(hookBudget)
	hookBudget = 1500 * time.Millisecond
	p, s := hookSession(t)
	s.Terminal.Send([]byte("l")) // before any prompt was seen
	waitUntil(t, "the echo", func() bool { return strings.Contains(s.Terminal.Text(), "l") })
	s.Terminal.Feed([]byte("\r\n➜  ~ l"))
	r := awaitEvent(t, p, func(e appui.Event) bool { return e.ShellHook != nil }).ShellHook
	if r.Err == nil || !strings.Contains(r.Err.Error(), "已有输入") || strings.Contains(s.Terminal.Text(), "osc7") {
		t.Fatal(r.Err, s.Terminal.Text())
	}
}

// The prompt known from before the user typed, drawn anew after their Enter, gets the line; nothing sooner does.
func TestTypeAtPromptWaitsForTheNextCleanPrompt(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	rec, tm := &recorder{}, screen(t, "➜  ~ ")
	ready, done := make(chan error, 1), make(chan error, 1)
	go func() { done <- typeAtPrompt(t.Context(), tm, rec, ready) }()
	time.Sleep(3 * promptRest)
	rec.noteInput([]byte("ls"))
	ready <- nil // the echo is still on its way: the prompt looks clean
	time.Sleep(inputRest + 2*promptRest)
	tm.Feed([]byte("ls"))
	rec.noteInput([]byte("\r"))
	time.Sleep(inputRest + 2*promptRest)
	select {
	case <-done:
		t.Fatal("typed after the user's text")
	default:
	}
	out := []byte("\r\na.txt\r\n➜  ~ ")
	rec.record(out)
	tm.Feed(out)
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not typed at the next clean prompt")
	}
}

// A real zsh with such prompts: the hook goes in, the line that did it leaves no trace, and the output above stays.
func TestZshGlyphPromptsTakeTheLineAndKeepTheOutput(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	zsh, e := exec.LookPath("zsh")
	if e != nil {
		t.Skip("UNVERIFIED: zsh is not installed")
	}
	for name, tc := range map[string]struct{ rc, last string }{
		"robbyrussell": {"PROMPT='%F{green}➜  %F{cyan}%~%f '", "➜  ~"},
		"right prompt": {"PROMPT='❯ '\nRPROMPT='[right]'", "❯"},
		"emoji":        {"PROMPT='⚡ ❤️ %~ ❯ '", "⚡ ❤️ ~ ❯"},
		"wrapped":      {"PROMPT='${(r:70::x:)} %~ ❯ '\nsetopt promptsubst", " ~ ❯"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if dir, e = filepath.EvalSymlinks(dir); e != nil {
				t.Fatal(e)
			}
			os.MkdirAll(filepath.Join(dir, ".cache/nextshell"), 0o700)
			os.WriteFile(filepath.Join(dir, ".cache/nextshell/osc7.sh"), []byte(shellintegration.File()), 0o600)
			os.WriteFile(filepath.Join(dir, ".zshrc"), []byte("print 'motd one'\nprint 'motd two'\n"+tc.rc+"\n"), 0o600)
			tm, e := terminal.New(terminal.Options{Command: []string{zsh, "-d", "-i"}, Dir: dir, Env: []string{"HOME=" + dir, "ZDOTDIR=" + dir, "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8"}})
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { tm.Close() })
			tm.Resize(80, 12)
			ready := make(chan error, 1)
			ready <- nil
			if e := typeAtPrompt(t.Context(), tm, &recorder{}, ready); e != nil {
				t.Fatal(e)
			}
			waitUntil(t, "the hook", func() bool { return tm.Dir() != "" })
			time.Sleep(200 * time.Millisecond)
			text := strings.TrimSpace(tm.Text())
			prompt := text[strings.LastIndexByte(text, '\n')+1:]
			if !strings.HasPrefix(text, "motd one\nmotd two\n") || strings.Count(text, "\n") != 2 || !strings.Contains(prompt, tc.last) || strings.Contains(text, "osc7") {
				t.Fatalf("the screen:\n%s", text)
			}
		})
	}
}
