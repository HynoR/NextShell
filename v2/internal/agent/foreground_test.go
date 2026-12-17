package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

func fgExec(t *testing.T, b *rich, args Arguments) Result {
	t.Helper()
	g := New(b, nil)
	g.SetAutoApprove(time.Hour)
	args.Target = "s1"
	raw, _ := json.Marshal(args)
	return g.Call(context.Background(), "c", "client", "exec", raw)
}

func execData(t *testing.T, r Result) ExecResult {
	t.Helper()
	if !r.OK {
		t.Fatal(r.Error)
	}
	return r.Data.(ExecResult)
}

// A shell that marks its commands: the command is typed as is, its end and exit code come from the
// marks, and the echo and the next prompt are not part of the output.
func TestForegroundMarkedShell(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true, Cwd: "/srv"}
	b.tab = func(r *rich, in string) {
		r.feed(strings.TrimSuffix(in, "\r") + "\r\nhello\r\nworld\r\nroot@h:/srv# ")
		r.setShell(func(s *ShellState) {
			s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), Exit: 3, HasExit: true}
		})
	}
	r := execData(t, fgExec(t, b, Arguments{Command: "printf 'hello\\nworld\\n'; exit 3"}))
	if r.Mode != ExecForeground || r.Output != "hello\nworld" || r.ExitCode == nil || *r.ExitCode != 3 || r.ActualCWD != "/srv" || r.WaitTimedOut {
		t.Fatalf("%+v", r)
	}
	if c := b.Calls(); len(c) != 1 || c[0] != `control:"printf 'hello\\nworld\\n'; exit 3\r"` {
		t.Fatal("typed", c)
	}
}

// After `sudo -i` the tab runs a shell that marks nothing: the command carries an end marker, whose
// echo is never taken for the end.
func TestForegroundNestedShellUsesTheMarker(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true, Running: true, Line: "sudo -i"}
	b.tab = func(r *rich, in string) {
		line := strings.TrimSuffix(in, "\r")
		id := regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(line)[1]
		r.feed(line + "\r\nroot\r\n\r\n__NS_END_" + id + " 0\r\nroot@h:~# ")
	}
	r := execData(t, fgExec(t, b, Arguments{Command: "whoami"}))
	if r.Output != "root" || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("%+v", r)
	}
}

// A shell without marks at all, and a command of several lines: one block, one status.
func TestForegroundUnmarkedMultiline(t *testing.T) {
	b := newRich()
	b.mode = ExecForeground
	b.tab = func(r *rich, in string) {
		if !strings.HasPrefix(in, "{ echo a\necho b\n}") {
			t.Errorf("not one block: %q", in)
		}
		id := regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(in)[1]
		r.feed("{ echo a\r\n> echo b\r\n> } ; printf ...\r\na\r\nb\r\n\r\n__NS_END_" + id + " 1\r\n$ ")
	}
	r := execData(t, fgExec(t, b, Arguments{Command: "echo a\necho b"}))
	if r.Output != "a\nb" || *r.ExitCode != 1 {
		t.Fatalf("%q %+v", r.Output, r)
	}
}

// Busy tabs are refused before anything is typed: a full-screen program, or a command still running.
func TestForegroundBusyTabs(t *testing.T) {
	for name, sh := range map[string]ShellState{
		"full screen": {Integrated: true, Alt: true},
		"running":     {Integrated: true, Running: true, Line: "tail -f /var/log/syslog"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRich()
			b.mode, b.shell = ExecForeground, sh
			r := fgExec(t, b, Arguments{Command: "uptime"})
			if r.OK || r.Error.Code != "busy" || len(b.Calls()) != 0 {
				t.Fatal(r, b.Calls())
			}
		})
	}
}

// A command that outlives timeoutSec: what the tab printed so far, no exit code, no error.
func TestForegroundTimeout(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
	b.tab = func(r *rich, in string) { r.feed(strings.TrimSuffix(in, "\r") + "\r\nstep 1\r\n") }
	r := execData(t, fgExec(t, b, Arguments{Command: "slow", TimeoutSec: 1}))
	if !r.WaitTimedOut || r.ExitCode != nil || r.Output != "step 1" {
		t.Fatalf("%+v", r)
	}
}

// The user typing in the tab: nothing is typed.
func TestForegroundUserTyping(t *testing.T) {
	b := newRich()
	b.mode, b.shell, b.typing = ExecForeground, ShellState{Integrated: true}, true
	if r := fgExec(t, b, Arguments{Command: "uptime"}); r.OK || r.Error.Code != "user_typing" {
		t.Fatal(r)
	}
}

func TestNestedShell(t *testing.T) {
	for line, want := range map[string]bool{
		"sudo -i": true, "sudo -s": true, "sudo su -": true, "sudo -u postgres bash": true, "su": true, "su - deploy": true,
		"bash": true, "/bin/zsh": true, "ssh db1": true, "docker exec -it web sh": true, "exec sudo -i": true,
		"sudo -u postgres psql": false, "tail -f log": false, "docker exec web ls": false, "vim x": false, "": false,
		// Only interactive shells: options are fine, a script, -c or a remote command is not.
		"bash -l": true, "zsh --login": true, "sudo su - deploy": true, "sudo bash": true, "doas -s": true,
		"ssh -p 2222 -i ~/.ssh/k -J jump -o StrictHostKeyChecking=no -l root db1": true, "ssh -tt db1": true,
		"exec bash": true, "docker exec -i -t web bash -l": true, "podman exec -it -u app web sh": true,
		"docker compose exec web sh": true, "kubectl exec -it pod -c app -- sh": true, "kubectl exec pod -it -- bash": true,
		"bash deploy.sh": false, "bash -c 'sleep 9'": false, "ssh db1 uptime": false, "ssh -p 22 db1 tail -f /var/log/x": false,
		"su -c id root": false, "su -c 'make install' root": false, "sudo sh x.sh": false, "sudo sh ./install.sh": false,
		"sudo -i whoami": false, "docker exec -it web python": false, "kubectl exec -it pod -- psql": false,
		"docker compose exec -T web sh": false, "ssh -N -L 8080:localhost:80 db1": false, "bash < script": false,
		"sh -s < x": false, "fish -c ls": false, "su -lc 'make install'": false, "su root -lc id": false,
	} {
		if nestedShell(line) != want {
			t.Errorf("%q: want %v", line, want)
		}
	}
}

// A shell that runs a script reads the tab as its own input: exec answers busy instead of typing into it
// (a `Proceed? [y/N]` would take `yarn build` for a yes).
func TestForegroundScriptShellIsBusy(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true, Running: true, Line: "bash deploy.sh"}
	b.tab = func(r *rich, in string) {}
	if r := fgExec(t, b, Arguments{Command: "yarn build", TimeoutSec: 1}); r.OK || r.Error.Code != "busy" || len(b.Calls()) != 0 {
		t.Fatalf("exec typed into a running `bash deploy.sh`: %+v %v", r, b.Calls())
	}
}

// The emergency stop during a foreground exec interrupts the command in the tab (Ctrl-C) and answers
// forbidden, as for a background exec, instead of "it goes on in the tab".
func TestForegroundHaltInterrupts(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
	b.tab = func(r *rich, in string) { r.feed(strings.TrimSuffix(in, "\r") + "\r\nworking\r\n") } // never ends
	g := New(b, nil)
	g.SetAutoApprove(time.Hour)
	raw, _ := json.Marshal(Arguments{Target: "s1", Command: "sleep 600", TimeoutSec: 60})
	done := make(chan Result, 1)
	go func() { done <- g.Call(context.Background(), "c", "client", "exec", raw) }()
	time.Sleep(300 * time.Millisecond)
	g.Halt(true)
	r := <-done
	if r.OK || r.Error.Code != "forbidden" {
		t.Errorf("halt: exec answered %+v", r)
	}
	if c := b.Calls(); len(c) != 2 || c[1] != `control:"\x03"` {
		t.Errorf("halt: no Ctrl-C sent; calls %v", c)
	}
}

// Text the agent typed without Enter is on the line: exec would be typed after it and run a line nobody
// judged (`rm -rf / ` + `--no-preserve-root`). It is refused until the line is cleared.
func TestForegroundRefusesAfterHalfTypedText(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
	b.tab = func(r *rich, in string) {
		if strings.HasSuffix(in, "\r") {
			r.feed(in[:len(in)-1] + "\r\n")
			r.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
		}
	}
	g := New(b, nil)
	g.SetAutoApprove(time.Hour)
	if r := call(g, "c", "session_send_text", Arguments{Target: "s1", Text: "rm -rf / "}); !r.OK {
		t.Fatalf("send_text: %+v", r)
	}
	if r := call(g, "c", "exec", Arguments{Target: "s1", Command: "--no-preserve-root"}); r.OK || r.Error.Code != "busy" {
		t.Fatalf("exec typed after a half-typed `rm -rf / `: %+v %v", r, b.Calls())
	}
	if c := b.Calls(); len(c) != 1 {
		t.Fatal("typed", c)
	}
	// Ctrl-C clears the line; exec runs again.
	if r := call(g, "c", "session_send_signal", Arguments{Target: "s1", Signal: "interrupt"}); !r.OK {
		t.Fatal(r)
	}
	if r := call(g, "c", "exec", Arguments{Target: "s1", Command: "uptime"}); !r.OK {
		t.Fatal(r)
	}
}

// The user left `sudo rm -rf /srv/app` on the prompt of a marked shell without Enter (longer ago than the
// user_typing guard looks). An auto-approved `ls` must not be typed onto it.
func TestForegroundRefusesUserTextOnPrompt(t *testing.T) {
	const prompt = "\x1b]133;D;0\x07\x1b]133;A\x07root@web-1:/srv# \x1b]133;B\x07"
	for name, tc := range map[string]struct {
		screen string
		refuse bool
	}{
		"typed":                            {prompt + "sudo rm -rf /srv/app", true},
		"typed, cursor moved to the start": {prompt + "sudo rm\x1b[7D", true},
		"empty":                            {prompt, false},
		"erased":                           {prompt + "abc\b\b\b\x1b[K", false},
		"erased by redraw":                 {prompt + "abc\r\x1b[K" + prompt, false},
		"right prompt":                     {prompt + "\x1b[50C\x1b[1;32m12:00\x1b[0m\r\x1b[17C", false},
		"wide prompt":                      {"\x1b]133;A\x07服务器:/srv# \x1b]133;B\x07", false},
		"bracketed paste on":               {prompt + "\x1b[?2004h", false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRich()
			b.mode, b.shell = ExecForeground, ShellState{Integrated: true, Cwd: "/srv"}
			b.feed(tc.screen)
			b.tab = func(r *rich, in string) {
				r.feed(strings.TrimSuffix(in, "\r") + "\r\nroot@web-1:/srv# ")
				r.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
			}
			g := New(b, nil)
			if e := g.SetAutoApprove(UntilExit); e != nil {
				t.Fatal(e)
			}
			r := call(g, "c", "exec", Arguments{Target: "s1", Command: "ls"})
			if tc.refuse && (r.OK || r.Error.Code != "busy" || len(b.Calls()) != 0) {
				t.Fatalf("typed onto the user's line: %+v %v", r, b.Calls())
			}
			if !tc.refuse && !r.OK {
				t.Fatalf("refused an empty line: %+v", r)
			}
		})
	}
}

// In a shell that does not mark its commands, the end marker follows a closing brace on its own line: a
// command ending in `;`, `&`, a comment or a here-document still runs and still prints the marker with
// its status. Checked with a real bash.
func TestForegroundUnmarkedMarkerSurvivesTrailingSyntax(t *testing.T) {
	if _, e := exec.LookPath("bash"); e != nil {
		t.Skip("no bash")
	}
	for cmd, want := range map[string]string{
		"echo hi;":                 "hi\n",
		"sleep 0 &":                "",
		"echo hi # it's a comment": "hi\n",
		"cat <<EOF\nx\nEOF":        "x\n",
		"false":                    "",
	} {
		b := newRich()
		b.mode = ExecForeground
		var typed string
		b.tab = ended(&typed)
		fgExec(t, b, Arguments{Command: cmd, TimeoutSec: 1})
		out, err := exec.Command("bash", "-c", strings.TrimSuffix(typed, "\r")).CombinedOutput()
		m := regexp.MustCompile(`\n__NS_END_\w+ (\d+)\n$`).FindSubmatchIndex(out)
		if err != nil || m == nil || string(out[:m[0]]) != want {
			t.Errorf("%q typed as %q: bash says %v %q", cmd, typed, err, out)
			continue
		}
		if status := string(out[m[2]:m[3]]); (cmd == "false") != (status == "1") {
			t.Errorf("%q: status %s", cmd, status)
		}
	}
}

// A command the shell would not take as complete (it would sit at its continuation prompt and swallow the
// next exec) is refused before anything is typed.
func TestForegroundRefusesUnfinishedCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		"echo a \\": true, "echo 'a": true, `echo "a`: true, "cat <<EOF": true, "echo $'it\\'s": true,
		"echo a\\\\": false, `echo it\'s`: false, `echo "a'b"`: false, "echo a # it's": false, "echo $'it\\'s'": false,
		"cat <<EOF\nit's\nEOF": false, "cat <<< 'x'": false, "echo a\necho 'b": true,
		"echo $((1<<4))": false, "(( x = 1 << 2 )); echo $x": false,
	} {
		b := newRich()
		b.mode = ExecForeground
		b.tab = func(r *rich, in string) {
			r.feed("\r\n__NS_END_" + regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(in)[1] + " 0\r\n")
		}
		r := fgExec(t, b, Arguments{Command: cmd, TimeoutSec: 1})
		refused := !r.OK && r.Error.Code == "invalid_argument"
		if refused != want || refused && len(b.Calls()) != 0 {
			t.Errorf("%q: refused %v, want %v (%+v)", cmd, refused, want, r)
		}
	}
}

// In a shell that does not mark its commands, an exec that timed out still runs in the tab: the next one
// is refused as busy until its end marker shows up (or session_send_signal interrupts it).
func TestForegroundUnmarkedTimeoutKeepsTabBusy(t *testing.T) {
	b := newRich()
	b.mode = ExecForeground
	var first string
	b.tab = func(r *rich, in string) {
		if first == "" {
			first = in
		}
		r.feed("Do you want to continue? [Y/n] ")
	}
	g := New(b, nil)
	g.SetAutoApprove(time.Hour)
	r1 := call(g, "c", "exec", Arguments{Target: "s1", Command: "./install.sh", TimeoutSec: 1})
	if !r1.OK || !r1.Data.(ExecResult).WaitTimedOut {
		t.Fatalf("first: %+v", r1)
	}
	r2 := call(g, "c", "exec", Arguments{Target: "s1", Command: "ls", TimeoutSec: 1})
	if r2.OK || r2.Error.Code != "busy" || len(b.Calls()) != 1 {
		t.Fatalf("second exec typed into the still-running first one: %+v %v", r2, b.Calls())
	}
	// The first one ends: its marker frees the tab.
	id := regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(first)[1]
	b.feed("Y\r\n\r\n__NS_END_" + id + " 0\r\n$ ")
	b.tab = func(r *rich, in string) {
		id := regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(in)[1]
		r.feed("ls ; printf ...\r\nfile\r\n\r\n__NS_END_" + id + " 0\r\n$ ")
	}
	if r := execData(t, call(g, "c", "exec", Arguments{Target: "s1", Command: "ls", TimeoutSec: 1})); r.Output != "file" {
		t.Fatalf("%+v", r)
	}
	// Timed out again, then interrupted by the agent: free as well.
	b.tab = func(r *rich, in string) {}
	if r := execData(t, call(g, "c", "exec", Arguments{Target: "s1", Command: "sleep 600", TimeoutSec: 1})); !r.WaitTimedOut {
		t.Fatalf("%+v", r)
	}
	if r := call(g, "c", "session_send_signal", Arguments{Target: "s1", Signal: "interrupt"}); !r.OK {
		t.Fatal(r)
	}
	if r := call(g, "c", "exec", Arguments{Target: "s1", Command: "ls", TimeoutSec: 1}); !r.OK {
		t.Fatalf("still busy after Ctrl-C: %+v", r)
	}
}

// A marked shell: the output is cut at the command's marks, so a last line without a newline (curl's JSON)
// is kept and a prompt of several lines is not taken for output.
func TestForegroundMarkedOutputCutAtMarks(t *testing.T) {
	for name, tc := range map[string]struct{ out, want string }{
		"no trailing newline":         {"\r\n{\"ok\":true}\x1b]133;D;0\x07user@h:~$ ", `{"ok":true}`},
		"no trailing newline, C mark": {"\r\n\x1b]133;C\x07{\"ok\":true}\x1b]133;D;0\x07\x1b]133;A\x07user@h:~$ \x1b]133;B\x07", `{"ok":true}`},
		"two-line prompt":             {"\r\n\x1b]133;C\x07hello\r\n\x1b]133;D;0\x07\x1b]133;A\x07╭─ user@h ~\r\n╰─➜ \x1b]133;B\x07", "hello"},
		"two-line prompt, no D":       {"\r\nhello\r\n\x1b]133;A\x07╭─ user@h ~\r\n╰─➜ \x1b]133;B\x07", "hello"},
		"zsh PROMPT_SP":               {"\r\n\x1b]133;C\x07partial\x1b]133;D;0\x07%                    \r \r\x1b]133;A\x07$ \x1b]133;B\x07", "partial"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRich()
			b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
			b.tab = func(r *rich, in string) {
				r.feed(strings.TrimSuffix(in, "\r") + tc.out)
				r.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
			}
			if r := execData(t, fgExec(t, b, Arguments{Command: "curl -s http://x"})); r.Output != tc.want {
				t.Errorf("output %q, want %q", r.Output, tc.want)
			}
		})
	}
}

// capped behaves like the desktop recorder: a read returns at most the last 512 KiB.
type capped struct{ *rich }

func (c capped) Output(id string, since int64) (Output, error) {
	o, e := c.rich.Output(id, since)
	if len(o.Data) > 512<<10 {
		o.Data = o.Data[len(o.Data)-512<<10:]
	}
	return o, e
}

// More output than one read holds: the start is gone. The result says it is truncated and keeps every
// line it got (none is taken for the echo of the typed line).
func TestForegroundLostStartIsTruncated(t *testing.T) {
	b := newRich()
	b.mode = ExecForeground
	var raw string
	b.tab = func(r *rich, in string) {
		line := strings.TrimSuffix(in, "\r")
		id := regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(line)[1]
		var sb strings.Builder
		sb.WriteString(line + "\r\n")
		for i := 1; i <= 200000; i++ {
			fmt.Fprintf(&sb, "%d\r\n", i)
		}
		sb.WriteString("\r\n__NS_END_" + id + " 0\r\n$ ")
		raw = sb.String()
		r.feed(raw)
	}
	g := New(capped{b}, nil)
	g.SetAutoApprove(time.Hour)
	r := execData(t, call(g, "c", "exec", Arguments{Target: "s1", Command: "seq 1 200000"}))
	tail := strings.ReplaceAll(raw[len(raw)-512<<10:], "\r\n", "\n")
	want := tail[:strings.Index(tail, "\n\n__NS_END_")]
	if !r.Truncated || r.Output != want || !strings.HasSuffix(r.Output, "\n200000") {
		t.Errorf("truncated=%v, output starts %q, want it to start %q", r.Truncated, r.Output[:20], want[:20])
	}
}

// A plain one-line command in a shell without marks keeps the one-line suffix (csh-family shells run it
// too); only the syntax that would break it gets the `{ ...\n}` block.
// ended is a tab where what is typed ends at once, so that exec does not wait for its timeout.
func ended(typed *string) func(*rich, string) {
	return func(r *rich, in string) {
		*typed = in
		r.feed("\r\n__NS_END_" + regexp.MustCompile(`__NS_END_ (\w+)`).FindStringSubmatch(in)[1] + " 0\r\n$ ")
	}
}

func TestForegroundUnmarkedPlainCommandOneLine(t *testing.T) {
	for cmd, group := range map[string]bool{"uptime": false, "a | b && c": false, "echo hi;": true, "sleep 1 &": true, "ls # x": true, "cat <<EOF\nx\nEOF": true} {
		b := newRich()
		b.mode = ExecForeground
		var typed string
		b.tab = ended(&typed)
		fgExec(t, b, Arguments{Command: cmd, TimeoutSec: 1})
		if strings.HasPrefix(typed, "{ ") != group || !group && !strings.HasPrefix(typed, cmd+" ; printf ") {
			t.Errorf("%q typed as %q", cmd, typed)
		}
	}
}

// Text the agent typed into a full-screen program that has since ended is not on the shell's line.
func TestForegroundIgnoresTextTypedOnAltScreen(t *testing.T) {
	b := newRich()
	b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
	b.tab = func(r *rich, in string) {
		r.feed(strings.TrimSuffix(in, "\r") + "\r\n")
		r.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
	}
	g := New(b, nil)
	g.SetAutoApprove(time.Hour)
	g.mu.Lock()
	g.typed["s1"] = typedLine{buf: []rune("ihello"), alt: true}
	g.mu.Unlock()
	if r := call(g, "c", "exec", Arguments{Target: "s1", Command: "uptime"}); !r.OK {
		t.Fatalf("exec refused after text typed into vim: %+v", r)
	}
}
