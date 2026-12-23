package desktop

import (
	"context"
	"errors"
	"fmt"
	"github.com/egoist/mygo/plugins/terminal"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	neturl "net/url"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/mcpendpoint"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/shellintegration"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nextshell.dev/v2/internal/appui/kit"
)

func (p *Platform) AgentOverview() appui.AgentOverview {
	p.featureMu.Lock()
	url := p.endpointURL
	p.featureMu.Unlock()
	return appui.AgentOverview{URL: url, Halted: p.gateway.Halted(), Pending: p.gateway.Pending(), Activity: p.gateway.Activity(), Blacklist: strings.Join(p.gateway.Blacklist(), "\n")}
}

// mcpEnabledKey is the UI state that remembers the user turned MCP on, so the next start turns it on again.
// It lives outside the preferences: the settings window saves those whole, from its own copy.
const mcpEnabledKey = "mcp.enabled"

// AgentEndpoint turns the MCP endpoint on or off and remembers the choice for the next start (see
// RestoreAgentEndpoint). Auto-approval is never remembered.
func (p *Platform) AgentEndpoint(on bool) error {
	e := p.agentEndpoint(on)
	if e == nil {
		v := ""
		if on {
			v = "1"
		}
		e = p.store.SaveUIState(mcpEnabledKey, v)
	}
	return e
}

// RestoreAgentEndpoint turns MCP on at start when it was on when the user last left it; a failure (the port
// taken by another program, say) is told once and the choice is kept for the next start.
func (p *Platform) RestoreAgentEndpoint() {
	if v, _ := p.store.UIState(mcpEnabledKey); v != "1" {
		return
	}
	if e := p.agentEndpoint(true); e != nil {
		p.emit(appui.Event{Message: "MCP 服务未能启动：" + e.Error()})
	}
}

func (p *Platform) agentEndpoint(on bool) error {
	p.featureMu.Lock()
	defer p.featureMu.Unlock()
	if !on {
		p.stopEndpointLocked()
		return nil
	}
	if p.endpoint != nil {
		return nil
	}
	token, e := p.store.MCPToken(false)
	if e != nil {
		return e
	}
	endpoint, e := mcpendpoint.New(token, p.gateway)
	if e != nil {
		return e
	}
	url, e := endpoint.Start(p.agentPort)
	if e != nil {
		return e
	}
	port, e := portOf(url)
	if e == nil {
		e = p.publishTokenLocked(port, token)
	}
	if e != nil {
		endpoint.Close()
		return e
	}
	p.endpoint = endpoint
	p.endpointURL = url
	p.endpointPort = port
	p.gateway.Halt(false)
	if p.AgentAutoApproveAlways() {
		p.gateway.SetAutoApprove(agent.Always) // the user chose it to last: on whenever the service runs
	}
	return nil
}
func portOf(endpointURL string) (int, error) {
	u, e := neturl.Parse(endpointURL)
	if e != nil {
		return 0, e
	}
	return strconv.Atoi(u.Port())
}

// stopEndpointLocked closes the endpoint and removes the discovery file that carries its token.
func (p *Platform) stopEndpointLocked() {
	if p.endpoint != nil {
		p.endpoint.Close()
		if path, e := p.discoveryPathLocked(); e == nil {
			mcpendpoint.RemoveDiscovery(path)
		}
	}
	p.endpoint = nil
	p.endpointURL = ""
}
func (p *Platform) publishTokenLocked(port int, token string) error {
	path, e := p.discoveryPathLocked()
	if e != nil {
		return e
	}
	return mcpendpoint.WriteDiscovery(path, port, token)
}

// MCPConfigPath is where the {port, token} discovery file is written while MCP is enabled.
func (p *Platform) MCPConfigPath() (string, error) {
	p.featureMu.Lock()
	defer p.featureMu.Unlock()
	return p.discoveryPathLocked()
}

// SetAgentPort changes the MCP listen port for the next enable; "0" picks a free one (tests).
func (p *Platform) SetAgentPort(port string) {
	p.featureMu.Lock()
	p.agentPort = port
	p.featureMu.Unlock()
}

// discoveryPathLocked puts mcp.json next to the profile database, so the default profile uses
// <user config dir>/NextShell-v2/mcp.json and a test profile never touches the real one.
// An in-memory profile gets a private temp directory, announced on stderr.
func (p *Platform) discoveryPathLocked() (string, error) {
	if p.mcpPath != "" {
		return p.mcpPath, nil
	}
	if p.dbPath == ":memory:" {
		dir, e := os.MkdirTemp("", "nextshell-mcp-")
		if e != nil {
			return "", e
		}
		p.mcpTemp = dir
		p.mcpPath = filepath.Join(dir, mcpendpoint.DiscoveryFile)
		fmt.Fprintln(os.Stderr, "NextShell MCP discovery file:", p.mcpPath)
		return p.mcpPath, nil
	}
	abs, e := filepath.Abs(p.dbPath)
	if e != nil {
		return "", e
	}
	p.mcpPath = filepath.Join(filepath.Dir(abs), mcpendpoint.DiscoveryFile)
	return p.mcpPath, nil
}
func (p *Platform) AgentToken(rotate bool) (string, error) {
	p.featureMu.Lock()
	defer p.featureMu.Unlock()
	token, e := p.store.MCPToken(rotate)
	if e != nil {
		return "", e
	}
	if rotate && p.endpoint != nil {
		if e = p.endpoint.Rotate(token); e == nil {
			e = p.publishTokenLocked(p.endpointPort, token)
		}
		// Rotate halts the agent like an emergency stop, and like it forgets 始终: otherwise 恢复 Agent shows
		// auto-approval off while the saved choice turns it back on with the service.
		if ke := p.keepAutoApprove(false); ke != nil {
			e = errors.Join(e, fmt.Errorf("未能关闭「始终自动批准」：%w", ke))
		}
	}
	return token, e
}

// AgentAutoApprove skips the approval prompt for mutating agent calls: d>0 for that long,
// agent.UntilExit until the app exits, agent.Always also at every later start, 0 off. Only Always is
// kept; any other choice clears it. It fails while halted or while the MCP service is off.
func (p *Platform) AgentAutoApprove(d time.Duration) error {
	if d != 0 {
		p.featureMu.Lock()
		running := p.endpoint != nil
		p.featureMu.Unlock()
		if !running { // nothing to approve for: a pill saying it is on would be wrong
			return errors.New("MCP 服务未启用，先打开「启用 MCP 服务」再设置自动批准")
		}
	}
	if d != agent.Always {
		// Forget 始终 before the gateway changes: if the write fails, the UI still shows what comes back.
		if e := p.keepAutoApprove(false); e != nil {
			return e
		}
	}
	if e := p.gateway.SetAutoApprove(d); e != nil {
		if errors.Is(e, agent.ErrHalted) {
			return errors.New("Agent 已紧急停止，先点击「恢复 Agent」再设置自动批准")
		}
		return e
	}
	if d == agent.Always {
		return p.keepAutoApprove(true)
	}
	return nil
}

// autoApproveAlwaysKey holds 始终: auto-approval on whenever the MCP service runs, across restarts. It is
// kept apart from the preferences, which the settings window saves whole from its own copy.
const autoApproveAlwaysKey = "agent.autoApproveAlways"

// AgentAutoApproveAlways is whether 始终 is saved; a failed read counts as not saved (fails closed).
func (p *Platform) AgentAutoApproveAlways() bool {
	v, _ := p.store.UIState(autoApproveAlwaysKey)
	return v == "1"
}

// keepAutoApprove saves whether auto-approval comes back at the next start. It writes unconditionally:
// a read-compare-write would skip clearing the key when the read fails.
func (p *Platform) keepAutoApprove(always bool) error {
	return p.store.SaveUIState(autoApproveAlwaysKey, map[bool]string{true: "1"}[always])
}

// AgentAutoApproval is the state for a status indicator (on/off, expiry, kept across restarts).
func (p *Platform) AgentAutoApproval() agent.AutoApproval {
	a := p.gateway.AutoApproval()
	a.Always = a.UntilExit && p.AgentAutoApproveAlways()
	return a
}

// AgentHalt is the emergency stop: it also forgets an always-on auto-approval, so the next start asks again.
func (p *Platform) AgentHalt(h bool) {
	p.gateway.Halt(h)
	if h {
		if e := p.keepAutoApprove(false); e != nil {
			p.emit(appui.Event{Message: "未能关闭「始终自动批准」：" + e.Error()})
		}
	}
}
func (p *Platform) AgentRespond(id string, approve bool) {
	p.gateway.Respond(id, approve)
	p.Invalidate()
}

// agentBlacklistKey holds the blacklist in force, so a restriction outlives a restart. Like 始终 it is kept
// apart from the preferences, which the settings window saves whole from its own copy.
const agentBlacklistKey = "agent.blacklist"

// AgentBlacklist puts the rules in force and keeps them for the next start. Rules the gateway refuses
// change nothing: the previous ones stay, in force and saved.
func (p *Platform) AgentBlacklist(text string) error {
	lines := strings.Split(text, "\n")
	if len(lines) > 100 {
		lines = lines[:100]
	}
	for i := range lines {
		if len(lines[i]) > 512 {
			lines[i] = lines[i][:512]
		}
	}
	if e := p.gateway.SetBlacklist(lines); e != nil {
		return errors.New("黑名单正则无效，已保留原规则")
	}
	if e := p.store.SaveUIState(agentBlacklistKey, strings.Join(lines, "\n")); e != nil {
		return fmt.Errorf("黑名单已生效，但未能保存：%w", e)
	}
	return nil
}

// restoreAgentBlacklist puts the saved blacklist in force at start, before any agent call. A failed read is
// told, not taken for no rules.
func (p *Platform) restoreAgentBlacklist() {
	v, e := p.store.UIState(agentBlacklistKey)
	if e == nil && v != "" {
		e = p.gateway.SetBlacklist(strings.Split(v, "\n"))
	}
	if e != nil {
		p.emit(appui.Event{Message: "未能读取命令黑名单：" + e.Error()})
	}
}
func (p *Platform) closeFeatures() {
	p.featureMu.Lock()
	p.stopEndpointLocked()
	temp := p.mcpTemp
	p.featureMu.Unlock()
	p.stopSync()
	if temp != "" {
		os.Remove(temp) // empty once the discovery file is gone
	}
	p.gateway.Halt(true)
	p.edits.Close()
}
func cleanTerminalText(s string, limit int) string {
	s = agent.Redact(s)
	var out strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if out.Len()+4 > limit {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}
func (p *Platform) TerminalTitle(id string) string {
	t := p.terminal(id)
	if t == nil {
		return ""
	}
	return cleanTerminalText(t.Title(), 120)
}
func (p *Platform) ShellCommand(shell string) (string, error) { return shellintegration.Command(shell) }
func (p *Platform) terminalOptions(o terminal.Options) terminal.Options {
	prefs := p.Preferences()
	o.Font = terminalFont(prefs)
	o.Scrollback = prefs.ScrollbackMiB << 20
	o.NoBlink = !prefs.CursorBlink
	switch prefs.Cursor {
	case "bar":
		o.Cursor = terminal.CursorBar
	case "underline":
		o.Cursor = terminal.CursorUnderline
	default:
		o.Cursor = terminal.CursorBlock
	}
	// The terminal leaves its background to the view under it (appui's terminalGround), which paints the
	// theme's own color unless the main window shows a picture: that can change with sessions open.
	o.Transparent = true
	if o.Padding == (terminal.Padding{}) { // the first column lines up with the tab bar's and command bar's text
		o.Padding = kit.TerminalPadding
	}
	o.NoClipboardWrite = !prefs.ClipboardWrite
	o.ClipboardRead = terminal.ClipboardDeny
	if prefs.ClipboardReadAsk {
		o.ClipboardRead = terminal.ClipboardAsk
	}
	o.CopyOnSelect = copyOnSelect(prefs)
	if prefs.RightClickPaste {
		o.RightClick = terminal.RightClickPaste
	}
	if o.Conn == nil && prefs.LocalShell != "" {
		o.Command = []string{prefs.LocalShell}
	}
	o.OpenLink = func(link string) bool {
		if err := model.ValidateTerminalURL(link); err != nil {
			p.emit(appui.Event{Message: err.Error()})
		} else {
			p.emit(appui.Event{Link: link})
		}
		return true
	}
	o.OnTitle = func(string) { p.Invalidate() }
	for _, k := range terminal.DefaultKeybinds() { // the app has this key; bound, the menu's clear would show it
		if k.Action == terminal.ActionClearScreen {
			o.Keybinds = append(o.Keybinds, terminal.Keybind{Mods: k.Mods, Key: k.Key})
		}
	}
	if o.Conn != nil { // a local path means nothing to the server
		o.OnDrop = func([]string) bool {
			p.emit(appui.Event{Message: "拖到 SFTP 列表即可上传"})
			return true
		}
	}
	return o
}

type agentBackend struct{ p *Platform }

func (b agentBackend) Hosts() ([]agent.Host, error) {
	connections, e := b.p.store.Connections()
	if e != nil {
		return nil, e
	}
	credentials, e := b.p.store.Credentials()
	if e != nil {
		return nil, e
	}
	users := map[string]string{}
	for _, cr := range credentials {
		users[cr.ID] = cr.User
	}
	var out []agent.Host
	for _, c := range connections {
		if c.CredentialID != "" {
			c.User = users[c.CredentialID]
		}
		if !c.Deleted {
			out = append(out, agent.Host{ID: c.ID, Name: c.Name, Host: c.Host, Port: c.Port, Username: c.User, Tags: append([]string{}, c.Tags...)})
		}
	}
	return out, nil
}

// Sessions lists the open sessions in creation order (a reconnect keeps its predecessor's place), so the
// order is stable between calls; the window's drag-reordered tab order is not known to the platform.
func (b agentBackend) Sessions() []agent.Session {
	b.p.mu.Lock()
	type item struct {
		id     string
		t      *terminal.Terminal
		c      model.Connection
		remote bool
	}
	var items []item
	for _, id := range b.p.order {
		if t := b.p.sessions[id]; t != nil {
			items = append(items, item{id, t, b.p.credentials[id], b.p.sshSessions[id] != nil})
		}
	}
	b.p.mu.Unlock()
	var out []agent.Session
	for _, i := range items {
		connected := !closed(i.t.Done())
		title := cleanTerminalText(i.t.Title(), 120)
		if title == "" {
			title = i.c.Name
		}
		s := agent.Session{ID: i.id, ConnectionID: i.c.ID, Title: title, Local: !i.remote, CWD: i.t.Dir(), Connected: connected}
		s.Cols, s.Rows = i.t.Size()
		if i.remote {
			s.Name, s.Host, s.Encoding = i.c.Name, i.c.Host, strings.ToLower(i.c.Encoding)
			if s.Encoding == "" {
				s.Encoding = "utf-8"
			}
		}
		out = append(out, s)
	}
	return out
}
func (b agentBackend) Commands() ([]agent.Command, error) {
	commands, e := b.p.store.Commands()
	if e != nil {
		return nil, e
	}
	var out []agent.Command
	for _, c := range commands {
		ws := ""
		if c.ScopeID() != model.LocalScope {
			ws = c.ScopeID()
		}
		out = append(out, agent.Command{ID: c.ID, Name: c.Name, Command: c.Text, Group: c.Group, WorkspaceID: ws, AppendCR: c.AppendCR})
	}
	return out, nil
}
func (b agentBackend) SaveCommand(c agent.Command) (agent.Command, error) {
	scope := c.WorkspaceID
	if scope == "" {
		scope = model.LocalScope
	}
	if c.ID == "" {
		c.ID = b.p.NewID()
	}
	e := b.p.store.SaveCommand(model.Command{Meta: model.Meta{Scope: scope}, ID: c.ID, Name: c.Name, Group: c.Group, Text: c.Command, AppendCR: c.AppendCR})
	return c, e
}
func (b agentBackend) Read(id string) (string, error) {
	if b.p.Exited(id) {
		return "", agent.Coded("disconnected", errors.New("session closed"))
	}
	return b.p.ScreenText(id), nil
}
func (b agentBackend) Exec(ctx context.Context, id, command string) (agent.ExecResult, error) {
	result := agent.ExecResult{SessionID: id, Mode: agent.ExecBackground}
	session, e := b.p.ssh(id)
	if e != nil {
		return result, agent.Coded("disconnected", e)
	}
	// The command starts in the tab's directory when the shell reports it (directory tracking); otherwise
	// in the login directory and actualCwd stays empty. If the directory is gone, nothing runs.
	cwd := b.p.SessionDir(id)
	gone := ""
	if cwd != "" {
		if !strings.HasPrefix(cwd, "/") || strings.ContainsRune(cwd, 0) {
			return result, errors.New("invalid cwd")
		}
		gone = "nextshell-cwd-missing-" + b.p.NewID()
		command = "cd -- " + shellQuote(cwd) + " 2>/dev/null || { echo " + gone + " >&2; exit 1; }\n{ " + command + "\n}"
	}
	result.ActualCWD = cwd
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer b.p.agentIO.startExec(id, cancel)()
	out, stderr := &boundedOutput{limit: 512 << 10}, &boundedOutput{limit: 512 << 10}
	e = session.RunText(ctx, command, out, stderr)
	result.Output = out.String()
	result.Stderr = stderr.String()
	result.Truncated = out.truncated || stderr.truncated
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case gone != "" && strings.HasPrefix(result.Stderr, gone):
		result.ActualCWD, result.Stderr = "", ""
		return result, agent.Coded("cwd_missing", errors.New(cwd+" no longer exists or cannot be entered"))
	case e == nil:
		result.ExitCode = agent.Exit(0)
		return result, nil
	case errors.As(e, &exit):
		result.ExitCode = agent.Exit(exit.ExitStatus())
		return result, nil
	case errors.Is(context.Cause(ctx), errSessionClosed):
		return result, agent.Coded("disconnected", errSessionClosed)
	case errors.As(e, &missing) || errors.Is(e, io.EOF) || errors.Is(e, net.ErrClosed) || closed(session.Done()):
		// The channel ended without an exit status: the connection dropped, the command may have run.
		return result, agent.Coded("disconnected", errors.New("the connection was lost while the command ran; it may or may not have finished"))
	}
	return result, e
}

// ExecMode is how exec runs, as the user chose in 设置 → Agent: in the tab (the default) or on a separate channel.
func (b agentBackend) ExecMode() string {
	if b.p.Preferences().AgentExec == model.AgentExecBackground {
		return agent.ExecBackground
	}
	return agent.ExecForeground
}

// Shell reports what the session's output told of its shell, for a foreground exec.
func (b agentBackend) Shell(id string) (agent.ShellState, bool) {
	st, ok := b.p.SessionShell(id)
	if !ok {
		return agent.ShellState{}, false
	}
	out := agent.ShellState{Integrated: st.Integrated, Alt: st.Alt, Running: st.Running != nil, Cwd: st.Cwd}
	if st.Running != nil {
		out.Line = st.Running.Line
	}
	if n := len(st.History); n > 0 {
		c := st.History[n-1]
		out.Last = &agent.FinishedCommand{End: c.End, Exit: c.Exit, HasExit: c.HasExit}
	}
	return out, true
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// boundedOutput keeps the first limit bytes (cut at a character boundary) and swallows the rest, so a
// chatty command still runs to its end instead of failing at the limit.
type boundedOutput struct {
	limit     int
	data      []byte
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if b.truncated {
		return n, nil
	}
	if room := b.limit - len(b.data); n > room {
		b.truncated = true
		b.data = append(b.data, p[:room]...)
		// Drop a trailing partial character: the cut, or an earlier write that ended exactly at the
		// limit, can fall inside one.
		for i := len(b.data) - 1; i >= 0 && i >= len(b.data)-utf8.UTFMax; i-- {
			if utf8.RuneStart(b.data[i]) {
				if !utf8.FullRune(b.data[i:]) {
					b.data = b.data[:i]
				}
				break
			}
		}
		return n, nil
	}
	b.data = append(b.data, p...)
	return n, nil
}
func (b *boundedOutput) String() string { return string(b.data) }
func (b agentBackend) Focus(id string) error {
	if b.p.Exited(id) {
		return errors.New("session closed")
	}
	b.p.emit(appui.Event{FocusID: id, Handover: true})
	return nil
}
func (b agentBackend) Open(ctx context.Context, id string, ua agent.UserAction) (string, error) {
	id = b.p.current(id)
	connection, e := b.p.store.Connection(id)
	if e != nil || connection.Deleted {
		return "", agent.Coded("not_found", errors.New("saved host not available"))
	}
	if ua == nil {
		ua = func(string) func() { return func() {} }
	}
	if e = b.p.connectContext(context.WithValue(ctx, agentOrigin{}, ua), connection, ""); e != nil {
		if b.p.ctx.Err() == nil {
			// The agent's call may be long gone; the user is the one who can see this.
			b.p.emit(appui.Event{Message: fmt.Sprintf("Agent 发起的连接「%s」失败：%v", connection.Name, e)})
		}
		return "", openError(e)
	}
	for _, s := range b.Sessions() {
		if s.ConnectionID == id && s.Connected {
			return s.ID, nil
		}
	}
	return "", errors.New("connection did not open")
}
