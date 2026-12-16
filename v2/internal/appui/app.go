package appui

import (
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

// App is the window shell: sessions, layout and the feature states. Each
// feature keeps its own state struct and lives in its own file.
type App struct {
	P     Platform
	Data  Snapshot
	Prefs model.Preferences

	Tabs   []*Session
	Active int

	// ConfirmExit asks before quitting; the host sets it from the window's OnClose.
	ConfirmExit, ExitConfirmed bool
	// ShowSettings opens the settings window. The host sets it; SettingsView builds it.
	// ShowManager opens (or raises) the connection manager window, which ManagerView builds.
	ShowSettings, ShowManager func()
	// HideManager closes the connection manager window once its unsaved edits are discarded; the host
	// asks ManagerMayClose when the window is about to close.
	HideManager func()
	// PickFiles shows a native open/save panel and calls done on the UI
	// thread with the chosen paths (none when cancelled). Nil means no panels.
	PickFiles func(o FilePick, done func([]string))
	// RaiseWindow brings the main window forward: focus=false shows it without taking the keyboard (the
	// host also bounces the Dock icon), for an agent; focus=true, for session_focus and for a connection
	// started in the connection manager. Optional.
	RaiseWindow func(focus bool)
	// Clock is the time source for agent activity and rate limits; nil means time.Now.
	Clock func() time.Time
	// Cloud shows the cloud sync UI: the 同步 settings page, its palette action, the title bar's indicator and
	// the host menu's copy action. The host sets it for development builds only: no sync server exists yet.
	Cloud     bool
	pickScope string // see inPickScope
	// KeyLocation is where the profile's device key is kept: "keychain" or "database" (shown in 关于).
	KeyLocation string
	// UseKeychain turns 用系统钥匙串保护 on or off and says where the key is then; nil where the system
	// has no keychain. BackupDeviceKey writes a backup of the device key to a file (关于 → 备份…).
	UseKeychain     func(on bool) (string, error)
	BackupDeviceKey func(file string) error
	// Version is the packaged app's version for the About page; empty for a build run from source.
	// ProfilePath is the profile database the About page shows.
	Version, ProfilePath string
	// TrayAvailable says the system can show a tray icon; without it the tray options are left out of the
	// settings. TrayQuit, TrayLocal and TrayConnect are what the tray's menu does (see tray.go).
	TrayAvailable bool
	// PreferencesChanged runs after the preferences were saved, for the host to follow the ones it acts on.
	PreferencesChanged func()
	// ShowEditor opens (or raises) the remote editor window, which EditorView builds, for a document
	// popped out of its tab; HideEditor closes it. Without ShowEditor documents stay in tabs.
	ShowEditor, HideEditor func()

	layout layoutState
	// activityOpen is which sections of the activity column are expanded. It lasts for this run only.
	activityOpen struct {
		agent, transfers, edits bool
	}
	tabs     tabsState
	hosts    hostsState
	welcome  welcomeState
	palette  paletteState
	files    filesState
	cmdbar   cmdbarState
	monitor  monitorState
	snippets snippetsState
	editor   editorState
	settings settingsState
	backdrop backdropState
	dialogs  dialogState
	agent    agentUI
	// transfers tells which transfers finished since the last frame, for their toasts.
	transfers transferWatch
	grid      gridState // 监视网格 (grid.go)

	actions []func()
	// toasts waits per window until that window's view builds and shows them;
	// view is the window being built, so a toast raised in a view belongs to it.
	toasts [windows][]ui.Toast
	view   window
	logs   []logEntry
	sync   struct {
		label string
		at    time.Time
	}
	wakeMain, wakeSettings  func()
	wakeEditor, wakeManager func()
	// woken is set when the platform asked for a redraw: what changed (a sync's state, the agent's)
	// may show in any window, and only the main window hears the platform.
	woken atomic.Bool
}

// window is one of the app's windows. The remote editor's toasts show in it,
// and so do the settings' and the connection manager's, and everything else
// shows in the main window.
type window int

const (
	mainWindow window = iota
	editorWindow
	settingsWindow
	managerWindow
	windows
)

// inWindow runs fn as if w's view were building: what it toasts belongs to w.
func (a *App) inWindow(w window, fn func()) {
	before := a.view
	a.view = w
	fn()
	a.view = before
}

// appMod is the modifier of app shortcuts that would otherwise take a
// Ctrl+letter from the shell: Command on macOS, Ctrl+Shift on Windows and Linux.
var appMod = func() ui.Modifiers {
	if runtime.GOOS == "darwin" {
		return ui.Cmd
	}
	return ui.Ctrl | ui.Shift
}()

func New(p Platform) *App {
	a := &App{P: p, Active: -1}
	a.layout.load(p.UIState("layout"))
	a.activityOpen.agent, a.activityOpen.transfers, a.activityOpen.edits = true, true, true
	a.Prefs = p.Preferences()
	a.layout.leftHidden = a.layout.leftHidden || a.Prefs.FoldLeft
	a.layout.benchHidden = a.layout.benchHidden || a.Prefs.FoldBench
	a.settings.load(a.Prefs)
	a.tabs.started = map[string]time.Time{}
	a.hosts.init()
	a.hosts.recent = strings.Fields(p.UIState("recent"))
	a.files.init()
	a.files.treeHidden = p.UIState("sftp-tree") == "true"
	a.files.hidden = p.UIState("sftp-hidden") != "false" // dotfiles show unless hidden: a home of dotfiles is not empty
	a.files.follow = a.Prefs.ShellIntegration != "off"   // the list follows the terminal unless tracking is off
	a.files.hooks = map[string]error{}
	a.monitor.init()
	a.snippets.init()
	a.reload()
	return a
}

// later runs fn after the view is built, for changes that would disturb the
// loop building the current rows.
func (a *App) later(fn func()) { a.actions = append(a.actions, fn) }

func (a *App) toast(msg string) {
	a.log(msg)
	a.addToast(ui.Toast{Title: msg, Timeout: toastTimeout(msg, 3*time.Second)})
}

// addToast queues t for the window being built, or the one the code runs for.
func (a *App) addToast(t ui.Toast) { a.toasts[a.view] = append(a.toasts[a.view], t) }
func (a *App) fail(e error) {
	if e == nil {
		return
	}
	title, _ := humanize(e.Error())
	a.failAs(title, e.Error())
}

// failAs shows title with the original message msg in its details.
func (a *App) failAs(title, msg string) {
	a.logDetail(title, msg)
	title = clip(title, 60)
	w := a.view
	a.addToast(ui.Toast{Title: title, Type: "error", Timeout: 6 * time.Second, Action: "详情", OnAction: func() { a.dialogs.detail, a.dialogs.detailIn = msg, w }})
}

// humanize turns the common network, SSH and file errors into Chinese; the
// original stays in the toast's details. ok reports a known error.
func humanize(msg string) (string, bool) {
	m := strings.ToLower(msg)
	for _, v := range []struct{ match, text string }{
		{"unable to authenticate", "认证失败：用户名、密码或密钥不正确"},
		{"handshake failed: eof", "服务器不支持此认证方式"},
		{"unexpected message type 51", "服务器不支持此认证方式"},
		{"exited without exit status or exit signal", "连接已断开"},
		{"connection refused", "连接被拒绝：目标端口未开启 SSH 服务"},
		{"no route to host", "无法访问主机"},
		{"network is unreachable", "网络不可达"},
		{"host is down", "无法访问主机"},
		{"no such host", "找不到主机：域名无法解析"},
		{"i/o timeout", "连接超时"},
		{"deadline exceeded", "操作超时"},
		{"timed out", "连接超时"},
		{"connection reset", "连接被服务器重置"},
		{"permission denied", "权限不足"},
		{"no such file", "文件或目录不存在"},
		{"file does not exist", "文件或目录不存在"},
		{"file exists", "目标已存在"},
		{"knownhosts: key mismatch", "known_hosts 主机密钥不匹配"},
		{"remote file changed since open", "远程文件已变更，请重新载入后再保存"},
		{"resource is in use", "资源正在使用中，请先清空目录或解除关联"},
		{"duplicate folder name", "目标位置已有同名文件夹"},
		{"folder cycle", "不能移动到自己的子文件夹"},
		{"folder nesting", "文件夹最多嵌套 30 层"},
		{"editor only accepts regular text files up to 8 mib", "只能编辑不超过 8 MiB 的文本文件"},
		{"file is binary or too large", "只能编辑不超过 8 MiB 的 UTF-8 文本文件"},
	} {
		if strings.Contains(m, v.match) {
			return v.text, true
		}
	}
	return msg, false
}

// report shows e, or ok when e is nil and ok is not empty.
func (a *App) report(e error, ok string) {
	if e != nil {
		a.fail(e)
	} else if ok != "" {
		a.toast(ok)
	}
}

// logEntry is a line of 关于 → 最近操作: what happened, in Chinese, and the original error behind it.
type logEntry struct {
	at           time.Time
	text, detail string
}

func (a *App) log(msg string) { a.logDetail(msg, "") }

// logDetail records text, with detail (the original error) shown on request.
func (a *App) logDetail(text, detail string) {
	if detail == text {
		detail = ""
	}
	a.logs = append(a.logs, logEntry{at: time.Now(), text: text, detail: detail})
	if len(a.logs) > 100 {
		a.logs = a.logs[len(a.logs)-100:]
	}
}

// copyLog copies the log as plain text, oldest first, each original error indented under its line: for a
// problem report. The toast is not logged.
func (a *App) copyLog() {
	var b strings.Builder
	for _, e := range a.logs {
		b.WriteString(e.at.Format("15:04:05") + "  " + e.text + "\n")
		if e.detail != "" {
			b.WriteString("    " + strings.ReplaceAll(e.detail, "\n", "\n    ") + "\n")
		}
	}
	a.P.CopyText(b.String())
	a.addToast(ui.Toast{Title: "已复制", Timeout: 3 * time.Second})
}

// logErr records what failed, with e's reason when it is a known one, and e itself as the detail.
func (a *App) logErr(what string, e error) {
	text := what
	if reason, known := humanize(e.Error()); known {
		text += "：" + reason
	}
	a.logDetail(text, e.Error())
}
func (a *App) flushToasts(c *ui.Context, w window) {
	for _, t := range a.toasts[w] {
		c.AddToast(t)
	}
	a.toasts[w] = nil
}
func (a *App) reload() {
	s, e := a.P.Snapshot()
	if e != nil {
		a.fail(e)
		return
	}
	// Show records in a stable order: the store's order follows random IDs.
	sort.SliceStable(s.Connections, func(i, j int) bool {
		return naturalCompare(s.Connections[i].Name, s.Connections[j].Name) < 0
	})
	sort.SliceStable(s.Folders, func(i, j int) bool {
		a, b := s.Folders[i], s.Folders[j]
		return a.SortIndex < b.SortIndex || a.SortIndex == b.SortIndex && a.Name < b.Name
	})
	sort.SliceStable(s.Commands, func(i, j int) bool {
		a, b := s.Commands[i], s.Commands[j]
		return a.Group < b.Group || a.Group == b.Group && a.Name < b.Name
	})
	a.Data = s
	a.rebuildTree()
	a.followFolder()
}

// rebuildTree makes the manager's tree of the data and the order the user chose.
func (a *App) rebuildTree() {
	a.hosts.tree = newHostTree(a.Data, a.hosts.sort)
	a.hosts.stale = true
}
func (a *App) current() *Session {
	if a.Active < 0 || a.Active >= len(a.Tabs) {
		return nil
	}
	return a.Tabs[a.Active]
}
func (a *App) activeID() string {
	if s := a.current(); s != nil {
		return s.ID
	}
	return ""
}

// remote returns the active session when it is an SSH one.
func (a *App) remote() *Session {
	if s := a.current(); s != nil && !s.Local {
		return s
	}
	return nil
}
func (a *App) theme(c *ui.Context) {
	c.SetTheme(designTheme(c.Theme(), a.Prefs.Appearance, a.Prefs.Accent, c.Preferences().HighContrast))
}
func (a *App) openSettings(section string) {
	if section != "" {
		a.settings.section = section
	}
	call(a.ShowSettings)
	call(a.wakeSettings)
}

// call runs the optional hook f if it is set.
func call(f func()) {
	if f != nil {
		f()
	}
}

// openManager opens (or raises) the connection manager window.
func (a *App) openManager() {
	call(a.ShowManager)
	call(a.wakeManager)
}

// raiseMain brings the main window forward with the keyboard, for a connection
// started in another window.
func (a *App) raiseMain() {
	if a.RaiseWindow != nil {
		a.RaiseWindow(true)
	}
}

// View builds the main window.
func (a *App) View(c *ui.Context) {
	a.theme(c)
	a.wakeMain = c.Services().Invalidate
	invalidate := c.Services().Invalidate
	a.P.SetWake(func() { a.woken.Store(true); invalidate() })
	a.P.SetClipboard(c.Services().WriteClipboard)
	a.P.SetURLopener(c.Services().OpenURL)
	if woken := a.woken.Swap(false); a.poll() || woken {
		for _, wake := range []func(){a.wakeSettings, a.wakeEditor, a.wakeManager} {
			call(wake)
		}
	}
	a.notifyTransfers()
	a.refreshLanded()
	a.restoreTabs()
	a.refreshTitles()
	a.shortcuts(c)
	dialogs := dialogsBuilt.Load()
	a.mainWindow(c)
	a.watchMonitor()
	a.dialogsView(c)
	if shown := dialogsBuilt.Load() != dialogs; shown != a.dialogs.shown {
		a.dialogs.shown = shown
		if !shown && !a.dialogs.justWithdrawn { // the user closed it
			a.dialogs.withdrawn = false
		}
		c.Invalidate() // the home page takes the keyboard back
	}
	a.dialogs.justWithdrawn = false
	a.runActions(c)
	a.saveLayout()
	if !a.editor.windowed { // its window closed with toasts pending
		a.toasts[mainWindow] = append(a.toasts[mainWindow], a.toasts[editorWindow]...)
		a.toasts[editorWindow] = nil
	}
	a.flushToasts(c, mainWindow)
}
func (a *App) runActions(c *ui.Context) {
	actions := a.actions
	a.actions = nil
	for _, fn := range actions {
		fn()
		c.Invalidate()
	}
}

// poll applies the platform's events and reports whether there were any.
func (a *App) poll() bool {
	a.dialogs.prunePrompts()
	events := a.P.Poll()
	if len(events) > 0 {
		a.sync.at = time.Time{} // sync results arrive as events
	}
	for _, e := range events {
		if e.Link != "" {
			if a.Prefs.HyperlinkConfirm {
				a.dialogs.links = append(a.dialogs.links, e.Link)
			} else {
				a.report(a.P.OpenURL(e.Link), "")
			}
		}
		a.settings.handle(a, e)
		a.files.handle(a, e)
		a.monitor.handle(a, e)
		if e.Editor != nil {
			a.receiveDocument(e.Editor)
		} else if e.ForEditor {
			s := &a.editor
			key := s.saveRefused() // a save failed: its document stays open
			// Refused because the remote file changed: the reload banner opens on that document by itself,
			// with the ways out (a local copy, or reloading), instead of only a toast.
			if key != "" && s.document(key) != nil && strings.Contains(strings.ToLower(e.Message), "remote file changed since open") {
				s.reloadKey, s.conflictKey = key, key
			}
		}
		if e.Synced {
			a.sync.at = time.Time{} // the title bar's label reads the new state
			a.reload()
		}
		if e.Agent != nil {
			a.agentActed(e.Agent)
		}
		if e.FocusID != "" {
			if e.Handover {
				a.handover(e.FocusID)
			} else {
				a.selectTabID(e.FocusID)
			}
		}
		if e.CloseID != "" {
			a.closeTabID(e.CloseID)
		}
		if e.Session != nil {
			a.addSession(e.Session)
		}
		if e.ShellHook != nil {
			a.files.hooks[e.ShellHook.Session] = e.ShellHook.Err
			if e.ShellHook.Err != nil {
				a.logErr("Shell 集成未启用", e.ShellHook.Err)
			}
		}
		// A password the user declined to give is no failure: nothing to report, no red mark.
		declined := e.Host != "" && strings.Contains(e.Message, "已取消")
		if e.Failed != "" {
			delete(a.hosts.connecting, e.Failed)
			a.hosts.failed[e.Failed] = !declined
		}
		if e.AuthFailed { // the retry dialog says why and offers the fix
			a.reload()
			title, _ := humanize(e.Message)
			a.logDetail(connectTitle(e.Host, title), e.Message)
			a.retryAuth(e.Failed, e.Message)
		} else if e.ForImport && a.importFailed(e.Message) {
		} else if e.Message != "" {
			a.reload()
			show := func() {
				title, known := humanize(e.Message)
				switch {
				case declined:
				case e.Failed != "" && a.viaProxy(e.Failed) && strings.Contains(strings.ToLower(e.Message), "handshake failed: eof"):
					a.failAs(connectTitle(e.Host, "代理连接被关闭"), e.Message)
				case e.Host != "" || e.Failed != "" || known:
					a.failAs(connectTitle(e.Host, title), e.Message)
				default:
					a.toast(e.Message)
				}
			}
			if e.ForEditor {
				a.inEditor(a.editor.fromWindow, show)
			} else {
				show()
			}
		}
		if e.Prompt != nil {
			a.dialogs.prompts = append(a.dialogs.prompts, e.Prompt)
		}
	}
	return len(events) > 0
}

func (a *App) addSession(s *Session) {
	light, dark := TerminalThemes(a.Prefs)
	s.Terminal.SetTheme(light, dark)
	if s.Connection.ID != "" {
		delete(a.hosts.connecting, s.Connection.ID)
		delete(a.hosts.failed, s.Connection.ID)
	}
	a.tabs.started[s.ID] = time.Now()
	if s.ByAgent && s.Replaces == "" {
		a.addAgentTab(s)
		return
	}
	for i, old := range a.Tabs {
		if s.Replaces == old.ID {
			a.P.CloseSession(old.ID)
			s.Title = old.Title
			s.ManualTitle = old.ManualTitle
			delete(a.tabs.started, old.ID)
			a.cmdbar.rehome(old.ID, s.ID)
			a.rehome(old, s)
			a.Tabs[i] = s
			a.Active = i
			a.tabs.mru.Sync(a.tabIDs(), s.ID)
			return
		}
	}
	a.Tabs = append(a.Tabs, s)
	a.Active = len(a.Tabs) - 1
	a.tabs.mru.Sync(a.tabIDs(), s.ID)
}

func (a *App) shortcuts(c *ui.Context) {
	a.mruShortcuts(c)
	termFocused := a.tabs.term.FocusWithin(c)
	if c.Shortcut(appMod, ui.KeyK) || (!termFocused && c.Shortcut(ui.Cmd, ui.KeyK)) {
		a.palette.show()
		a.palette.query = strings.TrimSpace(a.welcome.quick)
	}
	if c.Shortcut(ui.Cmd, ui.KeyComma) {
		a.openSettings("")
	}
	if c.Shortcut(appMod, ui.KeyT) {
		a.P.Local()
	}
	if c.Shortcut(appMod, ui.KeyW) {
		if doc := a.activeEditor(); doc != nil {
			a.requestDocumentClose(doc.Key)
		} else if tool := a.activeTool(); tool != nil {
			a.closeTool(*tool)
		} else if s := a.current(); s != nil {
			a.requestClose(s.ID)
		} else if pending := a.pendingTabs(); len(a.Tabs) == 0 && len(pending) > 0 { // the 连接中 page shows
			a.cancelConnect(pending[0].ID)
		}
	}
	// The ⌘ letters a shell also uses take Ctrl only outside the terminal, as ⌘K does.
	key := func(k ui.Key) bool { return c.Shortcut(appMod, k) || (!termFocused && c.Shortcut(ui.Cmd, k)) }
	if key(ui.KeyB) {
		a.layout.leftHidden = !a.layout.leftHidden
	}
	if key(ui.KeyJ) {
		a.layout.benchHidden = !a.layout.benchHidden
	}
	if key(ui.KeyO) {
		a.openManager()
	}
	// ⌘Q is the app menu's Quit on macOS. Elsewhere the menu is not shown, so the window takes the quit
	// itself: Ctrl+Shift+Q anywhere, Ctrl+Q outside the terminal (in it, Ctrl+Q is the shell's XON).
	if runtime.GOOS != "darwin" && key(ui.KeyQ) {
		a.later(a.RequestQuit)
	}
	if key(ui.KeyL) && a.current() != nil && a.activeTool() == nil && a.activeEditor() == nil && !a.grid.on {
		a.swapFocus() // the command bar takes the keyboard; pressed there, back to the terminal (so does Esc)
	}
	for _, v := range []struct {
		key   ui.Key
		bench int
	}{{ui.KeyM, benchSysinfo}, {ui.KeyS, benchSnippets}} {
		if c.Shortcut(ui.Cmd|ui.Shift, v.key) {
			a.showBench(v.bench)
		}
	}
	if s := a.current(); s != nil && a.activeTool() == nil && a.activeEditor() == nil && !a.grid.on && c.Shortcut(ui.Cmd|ui.Shift, ui.KeyF) {
		a.toggleFind(s)
	}
	if c.Shortcut(ui.Cmd|ui.Shift, ui.KeyD) {
		if s := a.current(); s != nil {
			a.P.CloneSession(s)
		}
	}
	if len(a.Tabs) == 0 {
		return
	}
	for n, k := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9} {
		if c.Shortcut(ui.Cmd, k) {
			if n == 8 {
				n = len(a.Tabs) - 1
			}
			a.activateTab(n)
		}
	}
	if c.Shortcut(ui.Ctrl, ui.KeyPageUp) || c.Shortcut(ui.Cmd|ui.Shift, ui.KeyBracketLeft) {
		a.activateTab((a.Active - 1 + len(a.Tabs)) % len(a.Tabs))
	}
	if c.Shortcut(ui.Ctrl, ui.KeyPageDown) || c.Shortcut(ui.Cmd|ui.Shift, ui.KeyBracketRight) {
		a.activateTab((a.Active + 1) % len(a.Tabs))
	}
}

// osName is the system the shortcut labels are written for; tests change it to read them for another.
var osName = runtime.GOOS

// chord writes a shortcut the way the system does: ⌘⇧F on macOS, Ctrl+Shift+F elsewhere. Cmd is ⌘ or
// Ctrl, Alt is ⌥ or Alt.
func chord(goos string, mods ui.Modifiers, key string) string {
	out := ""
	for _, m := range []struct {
		bit      ui.Modifiers
		mac, win string
	}{{ui.Cmd, "⌘", "Ctrl+"}, {ui.Shift, "⇧", "Shift+"}, {ui.Alt, "⌥", "Alt+"}} {
		switch {
		case mods&m.bit == 0:
		case goos == "darwin":
			out += m.mac
		default:
			out += m.win
		}
	}
	return out + key
}

// shortcutLabel is a ⌘ (Ctrl) shortcut; appShortcutLabel one of the app's letter shortcuts, which a
// terminal in focus only takes with Shift added outside macOS (see appMod); findShortcutLabel is find in
// the terminal; altShortcutLabel one with the Option (Alt) key.
func shortcutLabel(key string) string { return chord(osName, ui.Cmd, key) }
func appShortcutLabel(key string) string {
	if osName == "darwin" {
		return chord(osName, ui.Cmd, key)
	}
	return chord(osName, ui.Cmd|ui.Shift, key)
}
func findShortcutLabel() string          { return chord(osName, ui.Cmd|ui.Shift, "F") }
func altShortcutLabel(key string) string { return chord(osName, ui.Alt, key) }

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Shared small widgets.

func dot(c *ui.Context, color ui.Color) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(4).Background(color)
}
func iconButton(c *ui.Context, label, icon string) ui.Element {
	return iconButtonTip(c, label, label, icon)
}

// iconButtonTip is iconButton whose tooltip says more than its name, as the shortcut. (A second Tooltip
// call does not replace the first: both show, one over the other.)
func iconButtonTip(c *ui.Context, label, tip, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Tooltip(tip).Size(28, 28).Radius(t.Radius).Center().TextColor(t.TextMuted)
	if b.Hovered() {
		b.Background(t.SurfaceHover).TextColor(t.Text)
	}
	b.Children(func() { ui.Icon(c, appIcons[icon]).FontSize(16) })
	return b
}
func ghost(c *ui.Context, label, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Padding(4, 8).Radius(t.Radius).Gap(6).AlignItems(ui.Center)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		if s := appIcons[icon]; s != nil {
			ui.Icon(c, s).FontSize(16).TextColor(t.TextMuted)
		}
		ui.Text(c, label).SingleLine()
	})
	return b
}
func muted(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).FontSize(12).TextColor(c.Theme().TextMuted)
}

// field is a labeled text input; enter, if given, is set when Enter is pressed in it.
func field(c *ui.Context, label string, value *string, enter ...*bool) ui.Element {
	return ui.Field(c, label, func() { submitted(ui.TextInput(c, value).Label(label).Grow(1), enter) }).FillWidth()
}
func submitted(in ui.Element, enter []*bool) {
	if in.Submitted() && len(enter) > 0 {
		*enter[0] = true
	}
}

// escapeCancels is an OnTextKey handler for an inline edit: Escape runs cancel and is swallowed, other
// keys go on to the input.
func escapeCancels(cancel func()) func(ui.TextKey) bool {
	return func(k ui.TextKey) bool {
		if k.Key == ui.KeyEscape {
			cancel()
			return true
		}
		return false
	}
}

// localPath shows a local path chosen with a native panel; nothing is typed.
// Optional paths can be cleared back to the default.
func (a *App) localPath(c *ui.Context, label, empty string, value *string, o FilePick) ui.Element {
	t := c.Theme()
	return ui.Field(c, label, func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			shown, color := *value, t.Text
			if shown == "" {
				shown, color = empty, t.TextMuted
			}
			ui.Text(c, shown).Label(label + " " + *value).SingleLine().Grow(1).MinWidth(0).TextColor(color).Tooltip(*value)
			if *value != "" && empty != "" && ghost(c, "清除", "").Label("清除"+label).Clicked() {
				*value = ""
			}
			if ui.Button(c, "选择…").Label("选择" + label).Clicked() {
				if o.Title == "" {
					o.Title = label
				}
				if *value != "" {
					o.DefaultPath = *value
				}
				a.pick(o, func(p []string) { *value = p[0] })
			}
		})
	}).FillWidth()
}
func password(c *ui.Context, label string, value *string, enter ...*bool) ui.Element {
	return ui.Field(c, label, func() { submitted(ui.TextInput(c, value).Label(label).Password().Grow(1), enter) }).FillWidth()
}
func choice(c *ui.Context, label string, value *string, options []string) ui.Element {
	return ui.Field(c, label, func() { ui.Select(c, value, options).Label(label).Grow(1) }).FillWidth()
}
func toggle(c *ui.Context, label string, on *bool) bool {
	changed := false
	ui.Field(c, label, func() { changed = ui.Switch(c, on).Label(label).Changed() }).FillWidth()
	return changed
}

// pick shows a Select of names and keeps *id in step; none is the label of the empty choice.
func pick(c *ui.Context, label, none string, id *string, ids, names []string) {
	ui.Field(c, label, func() { pickSelect(c, label, none, id, ids, names) }).FillWidth()
}

// pickInline is pick's Select alone, for a field that has a button beside it.
func pickInline(c *ui.Context, label, none string, id *string, ids, names []string) {
	pickSelect(c, label, none, id, ids, names).MinWidth(0)
}

// pickSelect is the Select of pick and pickInline.
func pickSelect(c *ui.Context, label, none string, id *string, ids, names []string) ui.Element {
	chosen := none
	opts := []string{none}
	for i, v := range ids {
		n := names[i]
		if slices.Contains(opts, n) {
			n += " [" + v[:min(6, len(v))] + "]"
		}
		opts = append(opts, n)
		if *id == v {
			chosen = n
		}
	}
	e := ui.Select(c, &chosen, opts).Label(label).Grow(1)
	*id = ""
	for i, n := range opts[1:] {
		if n == chosen {
			*id = ids[i]
		}
	}
	return e
}
func (a *App) folderPick(c *ui.Context, label string, id *string) {
	var ids, names []string
	for _, f := range a.Data.Folders {
		if !a.inPickScope(f.Meta) {
			continue
		}
		ids = append(ids, f.ID)
		names = append(names, a.folderPath(f.ID))
	}
	pick(c, label, "顶层", id, ids, names)
}
func (a *App) folderPath(id string) string {
	var parts []string
	for depth := 0; id != "" && depth < 30; depth++ {
		found := false
		for _, f := range a.Data.Folders {
			if f.ID == id {
				parts = append([]string{f.Name}, parts...)
				id = f.ParentID
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	return strings.Join(parts, " / ")
}

// FilePick describes a native file panel.
type FilePick struct {
	Title                             string
	DefaultPath                       string // "~/" means the home directory
	Save, Directory, Multiple, Hidden bool
	Images                            bool // only pictures can be chosen
}
