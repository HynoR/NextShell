package desktop

import (
	"context"
	"encoding/json"
	"github.com/egoist/mygo/plugins/terminal"
	"net/url"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/testutil"
	"os"
	"path/filepath"
	"strings"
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
	callbacks := p.terminalOptions(terminal.Options{})
	callbacks.OnNotify("hello\x1b\n", "world")
	event := awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "终端通知：") })
	if strings.ContainsAny(event.Message, "\x1b\n") {
		t.Fatal("notification controls not stripped")
	}
	callbacks.OnBell()
	awaitEvent(t, p, func(e appui.Event) bool { return strings.Contains(e.Message, "响铃") })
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
