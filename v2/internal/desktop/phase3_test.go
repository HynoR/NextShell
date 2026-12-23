package desktop

import (
	"context"
	"encoding/json"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"io"
	"net"
	"net/url"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/testutil"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentPlatformRealSSHExecCWDRedactionAndFocus(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	p := desktopFixture(t)
	session, root := phase2SSH(t, p)
	p.AgentHalt(false)
	prefs := p.Preferences()
	prefs.AgentExec = model.AgentExecBackground // the test server's shell only echoes: the tab cannot run it
	if e := p.SavePreferences(prefs); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(root, "space ' quote")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	cwd := (&url.URL{Scheme: "file", Host: "localhost", Path: dir}).String()
	if e := p.Send(session, "\x1b]7;"+cwd+"\x07\x1b]0;agent test title\x07"); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for p.SessionDir(session) != dir || p.TerminalTitle(session) != "agent test title" {
		if time.Now().After(deadline) {
			t.Fatal("terminal API did not report OSC7/title", p.SessionDir(session), p.TerminalTitle(session))
		}
		time.Sleep(time.Millisecond)
	}
	command := "printf 'token=PRIVATE-SSH-SECRET\\n'; pwd; printf warning >&2"
	raw, _ := json.Marshal(agent.Arguments{Target: session, Command: command})
	r := p.gateway.Call(context.Background(), "test-owner", "test-client", "exec", raw)
	if !r.OK || len(p.AgentOverview().Pending) != 1 {
		t.Fatal(r)
	}
	pending := p.AgentOverview().Pending[0]
	p.AgentRespond(pending.ID, true)
	poll, _ := json.Marshal(agent.Arguments{RequestID: pending.ID})
	r = p.gateway.Call(context.Background(), "test-owner", "test-client", "exec", poll)
	if !r.OK {
		t.Fatal(r)
	}
	result, ok := r.Data.(agent.ExecResult)
	if !ok || result.ExitCode == nil || *result.ExitCode != 0 || result.ActualCWD != dir || !strings.Contains(result.Output, dir) || strings.Contains(result.Output, "PRIVATE-SSH-SECRET") || result.Stderr != "warning" {
		t.Fatal(result)
	}
	b := agentBackend{p}
	if e := b.Focus(session); e != nil {
		t.Fatal(e)
	}
	awaitEvent(t, p, func(e appui.Event) bool { return e.FocusID == session })
	if _, e := p.ShellCommand("bash"); e != nil {
		t.Fatal(e)
	}
	if _, e := p.ShellCommand("fish"); e == nil {
		t.Fatal("unsupported shell")
	}
	if e := b.Control(session, "\x03"); e != nil {
		t.Fatal(e)
	}
}
func TestAgentDisabledByDefaultAndOfficialTerminalCallbacks(t *testing.T) {
	p := desktopFixture(t)
	overview := p.AgentOverview()
	if overview.URL != "" || !overview.Halted {
		t.Fatal("MCP not default deny", overview)
	}
	first, e := p.AgentToken(false)
	if e != nil || first == "" {
		t.Fatal(e)
	}
	rotated, e := p.AgentToken(true)
	if e != nil || rotated == first {
		t.Fatal(e)
	}
}

func TestTerminalNoticesNameTheirSession(t *testing.T) {
	p := desktopFixture(t)
	near, far := net.Pipe()
	defer far.Close()
	term, e := p.newTerminal(terminal.Options{Conn: near})
	if e != nil {
		t.Fatal(e)
	}
	got := make(chan [2]string, 8)
	p.SetTerminalNotice(func(session, text string) { got <- [2]string{session, text} })
	p.register(false, term, model.Connection{Name: "web"}, false, "")
	id := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session.ID
	last := ""
	say := func(out, want string) {
		t.Helper()
		for { // one notice at a time: said while the last is still being handed over, it is dropped
			far.Write([]byte(out))
			select {
			case n := <-got:
				if n == [2]string{id, last} { // said twice below
					continue
				}
				if n != [2]string{id, want} {
					t.Fatalf("%q, want %q", n, want)
				}
				last = want
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	say("\a", "终端响铃")
	say("\x1b]777;notify;构建;完成\x1b\\", "构建 · 完成")
	say("\x1b]9;只有正文\x1b\\", "只有正文")
	// The preference applies at once, to the terminals open too.
	var o terminal.Options
	var self atomic.Pointer[terminal.Terminal]
	self.Store(term)
	p.noticeOptions(&o, &self)
	v := p.Preferences()
	for _, on := range []bool{false, true} {
		v.Notifications = on
		if e := p.SavePreferences(v); e != nil {
			t.Fatal(e)
		}
		o.OnNotify("", map[bool]string{false: "关着", true: "开着"}[on])
	}
	for n := range got {
		if n[1] == "关着" {
			t.Fatal("told with the preference off")
		}
		if n[1] == "开着" {
			break
		}
	}
}

// A file dropped on a server's terminal has a path the server does not have; the app has ⌘K.
func TestRemoteTerminalTakesNoLocalPathNorTheClearKey(t *testing.T) {
	p := desktopFixture(t)
	near, far := net.Pipe()
	defer far.Close()
	defer near.Close()
	o := p.terminalOptions(terminal.Options{Conn: near})
	if o.OnDrop == nil || !o.OnDrop([]string{"/Users/me/app.jar"}) {
		t.Fatal("the path goes to the server")
	}
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message == "拖到 SFTP 列表即可上传" })
	if p.terminalOptions(terminal.Options{}).OnDrop != nil {
		t.Fatal("a local terminal takes paths")
	}
	for _, k := range terminal.DefaultKeybinds() {
		if k.Action == terminal.ActionClearScreen && !slices.Contains(o.Keybinds, terminal.Keybind{Mods: k.Mods, Key: k.Key, Action: terminal.ActionNone}) {
			t.Fatal("the menu shows a key that does not clear")
		}
	}
}

// Only a change of the font may undo a terminal's zoom.
func TestPreferencesKeepTheZoom(t *testing.T) {
	p := desktopFixture(t)
	near, far := net.Pipe()
	defer far.Close()
	term, e := p.newTerminal(terminal.Options{Conn: near})
	if e != nil {
		t.Fatal(e)
	}
	p.register(false, term, model.Connection{}, true, "")
	tt := ui.NewTester(func(c *ui.Context) { terminal.View(c, term).Fill().AutoFocus() }, 900, 500)
	cols := func() int { tt.Frame(); n, _ := term.Size(); return n }
	plain := cols()
	tt.Key(ui.Cmd, ui.KeyEqual)
	tt.Key(ui.Cmd, ui.KeyEqual)
	zoomed := cols()
	if zoomed >= plain {
		t.Fatal("no zoom", plain, zoomed)
	}
	v := p.Preferences()
	v.NoTabConfirm = !v.NoTabConfirm
	if e := p.SavePreferences(v); e != nil {
		t.Fatal(e)
	}
	if n := cols(); n != zoomed {
		t.Fatal("the zoom is gone", plain, zoomed, n)
	}
	v.FontSize = 24
	if e := p.SavePreferences(v); e != nil {
		t.Fatal(e)
	}
	if n := cols(); n == zoomed {
		t.Fatal("the new size is not applied", n)
	}
}

// Off, a selection copies nothing and a right click opens the menu; 选中即复制 applies to the terminals open too,
// 右键粘贴 to new ones.
func TestTerminalMousePreferences(t *testing.T) {
	p := desktopFixture(t)
	open := func() (*ui.Tester, net.Conn) {
		near, far := net.Pipe()
		t.Cleanup(func() { far.Close() })
		term, e := p.newTerminal(terminal.Options{Conn: near})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { term.Close() })
		p.register(false, term, model.Connection{}, true, "")
		tt := ui.NewTester(func(c *ui.Context) { terminal.View(c, term).Fill().AutoFocus() }, 900, 500)
		tt.Frame()
		far.Write([]byte(strings.Repeat("word ", 400)))
		far.Write([]byte("\x1b[H")) // read only once what came before it is
		tt.Frame()
		return tt, far
	}
	set := func(on bool) {
		t.Helper()
		v := p.Preferences()
		v.CopyOnSelect, v.RightClickPaste = on, on
		if e := p.SavePreferences(v); e != nil {
			t.Fatal(e)
		}
	}
	drag := func(tt *ui.Tester) string {
		tt.SetClipboard("")
		tt.Press(20, 40)
		tt.Move(200, 40)
		tt.Release(200, 40)
		tt.Frame()
		return tt.Clipboard()
	}

	old, _ := open()
	if got := drag(old); got != "" {
		t.Fatalf("copied %q by default", got)
	}
	set(true)
	if got := drag(old); !strings.Contains(got, "word") {
		t.Fatalf("copied %q", got)
	}
	old.RightClickAt(100, 40)
	if len(old.Menu()) == 0 {
		t.Fatal("no menu in a terminal opened before")
	}
	old.CloseMenu()

	tt, far := open()
	tt.SetClipboard("uptime")
	tt.RightClickAt(100, 40)
	if m := tt.Menu(); len(m) != 0 {
		t.Fatalf("%q", m)
	}
	far.SetReadDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, 6)
	if _, e := io.ReadFull(far, got); e != nil || string(got) != "uptime" {
		t.Fatalf("pasted %q: %v", got, e)
	}
	set(false)
	if got := drag(old); got != "" {
		t.Fatalf("copied %q once off", got)
	}
}

// What the editor window does answers with ForEditor, so the UI shows it there;
// opening a file from the main window's panel does not.
func TestEditorActionsAreTaggedForTheEditorWindow(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	p := desktopFixture(t)
	session, root := phase2SSH(t, p)
	text := filepath.Join(root, "text")
	os.WriteFile(text, []byte("initial"), 0600)
	message := func() appui.Event { return awaitEvent(t, p, func(e appui.Event) bool { return e.Message != "" }) }

	p.OpenRemote(session, filepath.Join(root, "missing"))
	if e := message(); e.ForEditor {
		t.Fatal("a failed open from the file panel is the main window's", e)
	}
	p.ReloadRemote(session, filepath.Join(root, "missing"))
	if e := message(); !e.ForEditor {
		t.Fatal("a failed reload is the editor's", e)
	}
	p.OpenRemote(session, text)
	doc := awaitEvent(t, p, func(e appui.Event) bool { return e.Editor != nil }).Editor.Document
	p.SaveRemote(session, doc, "edited")
	if e := message(); !e.ForEditor || e.Editor == nil || !e.Editor.Saved {
		t.Fatal("a save acknowledgement is the editor's", e)
	}
	p.SaveRemote(session, remoteedit.Document{Path: filepath.Join(root, "stale"), Hash: doc.Hash}, "x")
	if e := message(); !e.ForEditor {
		t.Fatal("a failed save is the editor's", e)
	}
}

// 始终 is kept and comes back with the service; any other choice, or an emergency stop, forgets it.
func TestAlwaysAutoApproveSurvivesARestartUntilStopped(t *testing.T) {
	p := desktopFixture(t)
	p.agentPort = "0"
	if e := p.agentEndpoint(true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { p.agentEndpoint(false) })
	if e := p.AgentAutoApprove(agent.Always); e != nil {
		t.Fatal(e)
	}
	if a := p.AgentAutoApproval(); !a.On || !a.Always || !p.AgentAutoApproveAlways() {
		t.Fatal(a)
	}
	// The settings window saves the preferences whole, from its own copy: 始终 is not in them to lose.
	if e := p.SavePreferences(p.Preferences()); e != nil || !p.AgentAutoApproval().Always {
		t.Fatal("a preferences save dropped 始终", e)
	}
	p.agentEndpoint(false) // as at exit: the gateway forgets, the choice stays
	if p.AgentAutoApproval().On || p.agentEndpoint(true) != nil || !p.AgentAutoApproval().Always {
		t.Fatal("not restored", p.AgentAutoApproval())
	}
	p.AgentHalt(true)
	if p.AgentAutoApproveAlways() {
		t.Fatal("emergency stop kept 始终")
	}
	p.AgentHalt(false)
	p.AgentAutoApprove(agent.Always)
	p.AgentAutoApprove(time.Hour)
	if a := p.AgentAutoApproval(); a.Always || p.AgentAutoApproveAlways() {
		t.Fatal("another choice kept 始终", a)
	}
}
