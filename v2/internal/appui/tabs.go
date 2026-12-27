package appui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/tabswitch"
)

type tabsState struct {
	mru                  tabswitch.MRU
	started              map[string]time.Time
	reconnecting, failed map[string]bool // the sessions whose own reconnect is under way, and those whose last one failed
	still                string          // a session that came alive in place: see autoFocus
	many                 bool            // still is one of 全部重新连接
	renaming, renameText string
	term, tile           ui.Handle // what shows of the active session: its terminal, or in the grid its picture
	restored             bool
	restore              *tabRestore
	ask                  *closeAsk // a close waiting for the user's answer
	shown, reveal        string    // the tab last scrolled to; the one to scroll to in this frame, if it changed
	middle, held         string    // the tab the middle button was held on in the last frame, and in this one
}

// closeAsk is a close of session tabs that asks first: some are connected, have transfers under way, or
// leave unsaved files.
type closeAsk struct {
	ids   []string
	live  int               // connected SSH tabs among them
	jobs  int               // transfers under way that use them
	dirty []*remoteDocument // the unsaved files that go with them
	never bool              // 不再询问 ticked
}

// ExitNeedsConfirm says whether closing the main window should ask first.
func (a *App) ExitNeedsConfirm() bool {
	return !a.ExitConfirmed && (a.DirtyDocumentCount() > 0 || activeTransfers(a.P.Transfers()) > 0 || len(a.Tabs) > 0 && !a.Prefs.NoCloseConfirm)
}

// SaveOpenTabs remembers the open hosts and local shells for the next start.
func (a *App) SaveOpenTabs() {
	var ids []string
	for _, s := range a.Tabs {
		switch {
		case s.Local:
			ids = append(ids, "local")
		case s.Connection.ID != "":
			ids = append(ids, s.Connection.ID)
		}
	}
	a.report(a.P.SaveUIState("tabs", strings.Join(ids, "\n")), "")
}

// restoreTabs reopens the last run's tabs once, when the preference asks.
func (a *App) restoreTabs() {
	if a.tabs.restored {
		return
	}
	a.tabs.restored = true
	if !a.Prefs.RestoreTabs {
		return
	}
	r := &tabRestore{tabs: map[string]int{}, touches: a.touches}
	for _, id := range strings.Fields(a.P.UIState("tabs")) {
		if id == "local" {
			r.waiting = append(r.waiting, id)
			a.P.Local()
		} else if cc, ok := a.host(id); ok && !cc.Deleted { // no choice of the user's now: 最近连接 stays
			r.waiting = append(r.waiting, id)
			a.markConnecting(cc)
			a.P.Connect(cc)
		}
	}
	if len(r.waiting) > 0 {
		a.tabs.restore = r
	}
}

// tabRestore is the last run's tabs being reopened: they keep their order, whichever connects first.
type tabRestore struct {
	waiting []string       // by place, the host's ID or "local", "" once it came or failed
	tabs    map[string]int // each session's place
	touches int            // App.touches as the restore started
}

// takeRestored is the place of the first tab still waited for that is id's, which no longer is, or -1.
func (a *App) takeRestored(id string) int {
	r := a.tabs.restore
	if r == nil || id == "" {
		return -1
	}
	i := slices.Index(r.waiting, id)
	if i >= 0 {
		r.waiting[i] = ""
	}
	if !slices.ContainsFunc(r.waiting, func(v string) bool { return v != "" }) {
		a.tabs.restore = nil
	}
	return i
}

// addRestored gives s its tab if it is one of the last run's, and reports whether it was.
func (a *App) addRestored(s *Session) bool {
	id := s.Connection.ID
	if s.Local {
		id = "local"
	}
	r := a.tabs.restore
	place := a.takeRestored(id)
	if place < 0 {
		return false
	}
	a.placeTab(s, place, r.tabs, a.touches != r.touches)
	return true
}

type tabDrag string

// tabRows is the most rows of tabs the tab bar grows to; past them its tabs scroll up and down.
const tabRows = 3

// tabBar heads the centre column: the tabs, wrapping onto further rows, and after them a button for a new
// local terminal or a recent host. The grid button stays at the right of the first row.
func (a *App) tabBar(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).FillWidth().Shrink(0).Background(a.frame(t)).Draw(kit.StripRule(t)).Children(func() {
		kit.TabRowsScroll(ui.Scroll(c.Key("tab-rows")), tabRows).FillWidth().Children(func() { a.tabStrip(c) })
		if len(a.Tabs) > 0 {
			ui.Row(c).Absolute().Top(0).Right(8).Height(kit.StripH).AlignItems(ui.Center).Children(func() { a.gridButton(c) })
		}
	})
}

// tabsEnd is the room at the right of the rows of tabs: the bar's inset, and the grid button over it.
func (a *App) tabsEnd() float32 {
	if len(a.Tabs) > 0 {
		return 8 + kit.BarButtonH + 4
	}
	return 8
}

// plusAfter is the 「+」 after the last tab or 连接中 chip, centred on its row as on a strip of its own.
func (a *App) plusAfter(c *ui.Context, lead float32) {
	ui.Row(c).Height(kit.TabH).Padding(0, 0, kit.StripH-kit.TabH, 0).Margin(0, 0, 0, lead).AlignItems(ui.Center).Shrink(0).SnapAlignY(ui.Start).Children(func() { a.plusMenu(c) })
}

// plusMenu is the 「+」: a new local terminal, a recent host, or the connection manager.
func (a *App) plusMenu(c *ui.Context) {
	kit.IconButton(c, "新建标签页", "plus").PopoverMenuButton(func(m *ui.Menu) {
		if m.Item("本地终端").Shortcut(appMod, ui.KeyT).Chosen() {
			a.later(a.P.Local)
		}
		section := func(title string, hosts []model.Connection) {
			if len(hosts) == 0 {
				return
			}
			m.Separator()
			m.Item(title).Disabled(true) // a heading for the hosts below
			for _, cc := range hosts {
				if m.Item(cc.Name).ID(cc.ID).Subtitle(a.login(cc)).Chosen() {
					a.later(func() { a.connect(cc) })
				}
			}
		}
		// Each heading says what is under it: 最近连接 is the hosts connected to, as the manager's folder
		// of that name, not padded out with others.
		seen := map[string]bool{}
		var favorites, rest []model.Connection
		recent := a.hosts.connectedHosts(a, 6)
		for _, cc := range recent {
			seen[cc.ID] = true
		}
		for _, cc := range a.Data.Connections {
			if cc.Favorite && !cc.Deleted && !seen[cc.ID] && len(favorites) < 6 {
				favorites = append(favorites, cc)
			}
		}
		if len(recent) == 0 && len(favorites) == 0 {
			for _, cc := range a.Data.Connections {
				if !cc.Deleted && len(rest) < 8 {
					rest = append(rest, cc)
				}
			}
		}
		section("最近连接", recent)
		section("收藏", favorites)
		section("主机", rest)
		m.Separator()
		if m.Item("打开连接管理器…").Chosen() {
			a.later(a.openManager)
		}
	})
}

// tabStrip is the rows of tabs: the sessions', the tools', the documents', then the 连接中 chips and the 「+」.
func (a *App) tabStrip(c *ui.Context) {
	t := c.Theme()
	docs := a.documentsIn(mainWindow)
	pending := a.pendingTabs()
	n := len(a.Tabs) + len(a.monitor.tools) + len(docs)
	// The widget keeps a selection inside the strip; a window with tabs but none active (an agent opened
	// the only one in the background) must stay that way, so it gets a copy and a.Active only follows a click.
	selected := a.Active
	if a.grid.on {
		selected = -1 // the grid shows every session: no tab is the one showing
	}
	tool := a.activeTool() // the tool tabs follow the sessions' tabs, and the documents' the tools'
	doc := a.activeEditor()
	switch {
	case doc != nil:
		selected = len(a.Tabs) + len(a.monitor.tools) + slices.Index(docs, doc)
	case tool != nil:
		selected = len(a.Tabs) + slices.Index(a.monitor.tools, *tool)
	}
	other := tool != nil || doc != nil || a.grid.on
	a.tabs.reveal = ""
	if key := a.activeTabKey(); key != a.tabs.shown { // scrolled to once, when it changes: not again, to leave the scrolling to the user
		a.tabs.reveal, a.tabs.shown = key, key
	}
	defer func() { a.tabs.middle, a.tabs.held = a.tabs.held, "" }()
	tabs := ui.TabsBase(c, &selected, n)
	kit.TabRows(t, tabs.List).FillWidth().Padding(0, a.tabsEnd(), 0, 8).Children(func() {
		for i, s := range a.Tabs {
			a.sessionTab(c, tabs, i, s, other)
		}
		a.toolTabs(c, tabs, len(a.Tabs))
		a.editorTabs(c, tabs, len(a.Tabs)+len(a.monitor.tools))
		// The gaps the chips and the 「+」 had as parts of the bar of their own: 4 after what comes before.
		chips, plus := float32(4), float32(8)
		if n > 0 {
			chips, plus = 2, 6
		}
		if len(pending) > 0 {
			plus = 2
		}
		a.pendingChips(c, pending, chips)
		a.plusAfter(c, plus)
	})
	if tabs.List.Changed() {
		a.selectTabKey(a.tabKeys()[selected])
	}
}

// sessionTab is the tab of session s, the i-th; other is whether a tool, a document or the grid shows instead.
func (a *App) sessionTab(c *ui.Context, tabs ui.TabsParts, i int, s *Session, other bool) {
	t := c.Theme()
	exited := a.P.Exited(s.ID)
	title := a.tabTitle(s)
	tab := tabs.Tab(i).Label(title).Drag(tabDrag(s.ID)).Tooltip(a.tabTooltip(s)).SnapAlignY(ui.Start)
	if a.tabs.reveal == s.ID {
		tab.ScrollIntoView()
	}
	if a.middleClicked(tab, s.ID) {
		a.later(func() { a.requestClose(s.ID) })
	}
	a.tabMenu(tab, s)
	if x, ok := ui.Drop[tabDrag](tab); ok {
		a.moveTab(string(x), i)
	}
	if (a.Active < 0 || a.grid.on) && tab.Clicked() { // the strip's own selection cannot be "none": the click picks the tab
		a.later(func() { a.activateTab(i) })
	}
	if tab.DoubleClicked() {
		a.startRename(s)
	}
	on := i == a.Active && !other
	ground := a.terminalGround(c)
	kit.Tab(t, tab, on, ground)
	// What the selected tab holds is drawn on the terminal's ground, which a fixed terminal theme can make dark
	// in a light app or light in a dark one: it takes the colors that read there.
	ink := t
	if on {
		ink = kit.GroundTheme(t, ground, a.Prefs.Accent, c.Preferences().HighContrast)
	}
	tab.Children(func() {
		if !s.Local {
			kit.HostBar(c, a.hostColor(s.Connection))
		}
		label, status := a.sessionStatusIn(ink, s)
		kit.Dot(c, kit.StatusLight(ink, status)).Label("状态 " + label) // Dot lightens the window theme's green only
		a.agentBadge(c, ink, s)
		if a.tabs.renaming == s.ID {
			in := ui.TextInput(c.Key("rename-"+s.ID), &a.tabs.renameText).Label("标签页名称").Width(140).AutoFocus().OnTextKey(escapeCancels(func() {
				a.tabs.renaming = ""
				a.later(a.focusTerminal)
			}))
			if in.Submitted() {
				a.finishRename(s)
				a.later(a.focusTerminal)
			} else if in.FocusLeft() { // what was clicked has the keyboard
				a.finishRename(s)
			}
		} else {
			kit.TabText(c, ink, title, !exited && on)
		}
		if exited && label != "连接中" {
			if kit.TabIconButton(c, ink, "重新连接 "+title, "重新连接", "refresh", ink.Warning) {
				a.later(func() { a.reconnect(s) })
			}
		}
		if kit.TabIconButton(c, ink, "关闭标签页 "+title, "关闭标签页", "close", ink.TextMuted) {
			a.later(func() { a.requestClose(s.ID) })
		}
	})
}

// activeTabKey names the tab that shows, to scroll it into view when it changes.
func (a *App) activeTabKey() string {
	if doc := a.activeEditor(); doc != nil {
		return "doc:" + doc.Key
	}
	if tool := a.activeTool(); tool != nil {
		return "tool:" + tool.key()
	}
	return a.activeID()
}

// middleClicked reports a click of the middle button on tab, released on it.
func (a *App) middleClicked(tab ui.Element, key string) bool {
	if b, ok := tab.PressedButton(); ok && b == 2 {
		a.tabs.held = key
		return false
	}
	return a.tabs.middle == key && tab.Hovered()
}

// tabTitle is the title of s's tab: a duplicate of an earlier tab's automatic title reads 「名称 (2)」.
func (a *App) tabTitle(s *Session) string {
	if s.ManualTitle {
		return s.Title
	}
	tabs := a.Tabs
	if !slices.Contains(tabs, s) { // not open yet: it reads as the next tab would
		tabs = append(slices.Clip(tabs), s)
	}
	// A repeat takes the first 「名称 (n)」 no earlier tab shows and no automatic tab is named, so a host
	// named 「web (2)」 next to two named 「web」 does not read like the second of them.
	named := map[string]bool{}
	for _, o := range tabs {
		if !o.ManualTitle {
			named[o.Title] = true
		}
	}
	shown := map[string]bool{}
	for _, o := range tabs {
		if o.ManualTitle {
			continue
		}
		t := o.Title
		for n := 2; shown[t]; n++ {
			if t = fmt.Sprintf("%s (%d)", o.Title, n); named[t] {
				t = o.Title // taken by a tab's own name: try the next number
			}
		}
		if o == s {
			return t
		}
		shown[t] = true
	}
	return s.Title
}

// tabTooltip names what the tab is. An SSH tab shows its connection name, so the title the remote
// program set (often the same user@host for every tab) is shown here instead.
func (a *App) tabTooltip(s *Session) string {
	if s.Local {
		return "本地终端"
	}
	tip := s.Connection.User + "@" + s.Connection.Address()
	if title := a.P.TerminalTitle(s.ID); title != "" {
		tip += "\n" + title
	}
	return tip
}

func (a *App) tabMenu(item ui.Element, s *Session) {
	item.ContextMenu(func(m *ui.Menu) {
		if m.Item("重命名").Chosen() {
			a.later(func() { a.startRename(s) })
		}
		if s.ManualTitle && m.Item("恢复自动标题").Chosen() {
			a.later(func() {
				s.ManualTitle = false
				s.Title = s.Connection.Name
				if s.Local {
					s.Title = "本地终端"
				}
				a.refreshTitles()
			})
		}
		// The keys act on the tab that shows: only its menu names them.
		shows := a.activeTabKey() == s.ID
		clone := m.Item("复制会话")
		if shows {
			clone.Shortcut(ui.Cmd|ui.Shift, ui.KeyD)
		}
		if clone.Chosen() {
			a.later(func() { a.cloneSession(s) })
		}
		if m.Item("重新连接").Disabled(a.tabs.reconnecting[s.ID]).Chosen() {
			a.later(func() { a.requestReconnect(s) })
		}
		if n, label := a.endedLabel(); n > 1 && m.Item(label).Chosen() {
			a.later(a.reconnectAll)
		}
		if n, label := a.manyWaiting(); n > 1 && a.tabs.reconnecting[s.ID] && m.Item(label).Chosen() {
			a.later(a.cancelMany)
		}
		if !s.Local { // the tab's own host, as FinalShell's: a host deleted since is not one to edit
			cc, ok := a.host(s.Connection.ID)
			ok = ok && !cc.Deleted
			if m.Item("编辑主机…").Disabled(!ok).Chosen() {
				a.later(func() { a.editHost(cc) })
			}
			if m.Item("复制地址").Chosen() {
				addr := a.login(s.Connection) // as the manager's menu: the user a credential gives
				if ok {
					addr = a.login(cc)
				}
				a.copy(addr, "地址")
			}
		}
		if m.Item("打开连接管理器…").Chosen() {
			a.later(a.openManager)
		}
		m.Separator()
		if m.Item("清屏").Chosen() {
			s.Terminal.ClearScreen()
		}
		if m.Item("清除滚动缓冲").Chosen() {
			s.Terminal.ClearScrollback()
		}
		m.Separator()
		shut := m.Item("关闭")
		if shows {
			shut.Shortcut(appMod, ui.KeyW)
		}
		if shut.Chosen() {
			a.later(func() { a.requestClose(s.ID) })
		}
		if m.Item("关闭其他").Disabled(len(a.Tabs) < 2).Chosen() {
			a.later(func() { a.closeWhere(func(i int, o *Session) bool { return o != s }) })
		}
		idx := a.tabIndex(s.ID)
		if m.Item("关闭右侧").Disabled(idx == len(a.Tabs)-1).Chosen() {
			a.later(func() { a.closeWhere(func(i int, _ *Session) bool { return i > a.tabIndex(s.ID) }) })
		}
	})
}
func (a *App) startRename(s *Session) {
	a.tabs.renaming = s.ID
	a.tabs.renameText = s.Title
}
func (a *App) finishRename(s *Session) {
	if a.tabs.renaming != s.ID {
		return
	}
	a.tabs.renaming = ""
	if name := strings.TrimSpace(a.tabs.renameText); name != "" && name != s.Title {
		s.Title = name
		s.ManualTitle = true
	}
}

// focusTerminal gives the terminal the keyboard back, if it shows.
func (a *App) focusTerminal() {
	if a.terminalShows() {
		a.tabs.term.Focus()
	}
}

// tabKeys names the tabs of the strip in its order, as activeTabKey does: the sessions', the tools', the documents'.
func (a *App) tabKeys() []string {
	var keys []string
	for _, s := range a.Tabs {
		keys = append(keys, s.ID)
	}
	for _, t := range a.monitor.tools {
		keys = append(keys, "tool:"+t.key())
	}
	for _, d := range a.documentsIn(mainWindow) {
		keys = append(keys, "doc:"+d.Key)
	}
	return keys
}

// selectTabKey shows the tab that key names.
func (a *App) selectTabKey(key string) {
	if i := a.tabIndex(key); i >= 0 {
		a.activateTab(i)
		return
	}
	for _, t := range a.monitor.tools {
		if "tool:"+t.key() == key {
			a.closeGrid()
			a.showTool(t)
			return
		}
	}
	for _, d := range a.documentsIn(mainWindow) {
		if "doc:"+d.Key == key {
			a.closeGrid()
			a.showDocument(d)
			return
		}
	}
}

// tabKeyTitle is the title of the tab that key names, "" when it has closed.
func (a *App) tabKeyTitle(key string) string {
	if i := a.tabIndex(key); i >= 0 {
		return a.tabTitle(a.Tabs[i])
	}
	for _, t := range a.monitor.tools {
		if "tool:"+t.key() == key {
			return a.toolTitle(t)
		}
	}
	for _, d := range a.documentsIn(mainWindow) {
		if "doc:"+d.Key == key {
			return a.docTitle(d)
		}
	}
	return ""
}
func (a *App) tabIndex(id string) int {
	return slices.IndexFunc(a.Tabs, func(s *Session) bool { return s.ID == id })
}

func (a *App) selectTabID(id string) {
	if i := a.tabIndex(id); i >= 0 {
		a.activateTab(i)
	}
}
func (a *App) activateTab(i int) {
	if i >= 0 && i < len(a.Tabs) {
		a.closeGrid()
		a.Active = i
		a.monitor.tool, a.editor.shown = "", ""
		a.tabs.term.Focus()
	}
}
func (a *App) closeTabID(id string) { a.closeTab(a.tabIndex(id)) }

// requestClose is the user closing session tabs: it asks first when one is connected or has transfers
// under way, or when the host's last session goes with unsaved files. An agent's close, and what the
// user confirmed, go straight to closeTab.
func (a *App) requestClose(ids ...string) {
	ask := &closeAsk{ids: ids, live: a.liveTabs(ids)}
	for _, j := range a.P.Transfers() {
		if (j.State == "queued" || j.State == "running") && (slices.Contains(ids, j.Session) || slices.Contains(ids, j.Target)) {
			ask.jobs++
		}
	}
	ask.dirty = a.dirtyWith(ids)
	if ask.live == 0 && ask.jobs == 0 && len(ask.dirty) == 0 {
		a.closeTabs(ids)
		return
	}
	a.tabs.ask = ask
}

// liveTabs is how many of the tabs ids are connected SSH ones whose close asks first.
func (a *App) liveTabs(ids []string) int {
	n := 0
	for _, id := range ids {
		if i := a.tabIndex(id); i >= 0 && !a.Tabs[i].Local && !a.P.Exited(id) && !a.Prefs.NoTabConfirm {
			n++
		}
	}
	return n
}
func (a *App) closeTabs(ids []string) {
	for _, id := range ids {
		a.closeTabID(id)
	}
}
func (a *App) closeTab(i int) {
	if i < 0 || i >= len(a.Tabs) {
		return
	}
	id := a.Tabs[i].ID
	if a.tabs.reconnecting[id] {
		a.cancelConnect(id)
	}
	delete(a.tabs.failed, id)
	delete(a.tabs.started, id)
	a.cmdbar.forget(id)
	a.files.forget(id)
	a.P.CloseSession(id)
	a.Tabs = append(a.Tabs[:i], a.Tabs[i+1:]...)
	switch {
	case len(a.Tabs) == 0:
		a.Active = -1
	case i < a.Active:
		a.Active--
	case a.Active >= len(a.Tabs):
		a.Active = len(a.Tabs) - 1
	}
	a.dropTools()
	a.dropDocuments()
	a.gridRebase()
}

// closeWhere closes the tabs for which close reports true, from the right.
func (a *App) closeWhere(close func(i int, s *Session) bool) {
	var ids []string
	for i := len(a.Tabs) - 1; i >= 0; i-- {
		if close(i, a.Tabs[i]) {
			ids = append(ids, a.Tabs[i].ID)
		}
	}
	a.requestClose(ids...)
}
func (a *App) moveTab(id string, to int) {
	from := a.tabIndex(id)
	if from < 0 || to < 0 || to >= len(a.Tabs) || from == to {
		return
	}
	active := a.activeID()
	s := a.Tabs[from] // before Delete, which zeroes the slot it vacates
	a.Tabs = slices.Insert(slices.Delete(a.Tabs, from, from+1), to, s)
	a.Active = a.tabIndex(active)
}

// refreshTitles follows the titles programs set in local terminals, unless the user named the tab.
// An SSH tab keeps its connection name: ten tabs to similar hosts would otherwise all read user@host.
func (a *App) refreshTitles() {
	for _, s := range a.Tabs {
		if s.ManualTitle || !s.Local || !a.Prefs.TitleUpdates {
			continue
		}
		if next := a.P.TerminalTitle(s.ID); next != "" && next != s.Title {
			s.Title = next
		}
	}
}

func (a *App) mruShortcuts(c *ui.Context) {
	ids := a.tabKeys()
	current := a.activeTabKey()
	m := &a.tabs.mru
	m.Sync(ids, current)
	if m.Active() && !c.WindowActive() {
		m.Cancel(ids)
		return
	}
	if m.Active() && (c.Shortcut(0, ui.KeyEscape) || c.Shortcut(ui.Ctrl, ui.KeyEscape)) {
		m.Cancel(ids)
		return
	}
	forward := c.Shortcut(ui.Ctrl, ui.KeyTab)
	reverse := c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyTab)
	if m.Active() {
		forward = forward || c.Shortcut(ui.Ctrl, ui.KeyDown)
		reverse = reverse || c.Shortcut(ui.Ctrl, ui.KeyUp)
	}
	if forward || reverse {
		m.Step(ids, current, reverse)
	}
	if m.Active() && c.Modifiers()&ui.Ctrl == 0 {
		a.selectTabKey(m.Commit())
	}
}

// mruOverlay lists the recent tabs while Ctrl is held, with the last lines of the one chosen.
func (a *App) mruOverlay(c *ui.Context) {
	t := c.Theme()
	ui.Overlay(c, func() {
		w, _ := c.Size()
		kit.Floating(c, ui.Column(c), kit.LiftPanel).Absolute().Top(60).Left(max(w/2-260, 16)).Width(520).Padding(8).Gap(2).Children(func() {
			kit.Muted(c, "最近使用 · 松开 Ctrl 切换 · Esc 取消").Padding(4, 8)
			for _, id := range a.tabs.mru.Cycle {
				title := a.tabKeyTitle(id)
				if title == "" {
					continue
				}
				row := ui.Row(c).Key("mru-"+id).Padding(6, 8).Radius(c.Theme().Radius)
				if id == a.tabs.mru.Preview() {
					row.Background(t.Accent.Alpha(.15))
				}
				row.Children(func() { ui.Text(c, title).SingleLine() })
			}
			preview := a.tabs.mru.Preview()
			if a.tabIndex(preview) < 0 { // a tool or a document has no screen
				return
			}
			if lines := lastLines(a.P.ScreenText(preview), 6); lines != "" {
				kit.CodeBox(c).Children(func() {
					ui.Text(c, lines).Font("monospace").FontSize(kit.FontCaption).TextColor(t.TextMuted).FillWidth()
				})
			}
		})
	})
}
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n "), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// closeDialog asks before the tabs of a.tabs.ask close.
func (a *App) closeDialog(c *ui.Context) {
	k := a.tabs.ask
	if k == nil {
		return
	}
	var ends []string // what closing ends
	if k.live > 0 {
		ends = append(ends, "正在运行的命令")
	}
	if k.jobs > 0 {
		ends = append(ends, fmt.Sprintf(" %d 个进行中的传输", k.jobs))
	}
	stops := "中断" + strings.Join(ends, "和") + "。"
	title, msg, action := "关闭标签页？", "关闭会"+stops, "断开并关闭"
	if k.live > 0 {
		msg = "连接未断开，" + msg
	}
	if i := a.tabIndex(k.ids[0]); len(k.ids) == 1 && i >= 0 {
		title = "关闭 " + a.tabTitle(a.Tabs[i]) + "？"
	} else if len(k.ids) > 1 {
		title = fmt.Sprintf("关闭 %d 个标签页？", len(k.ids))
		if k.live > 0 {
			msg = fmt.Sprintf("其中 %d 个", k.live) + msg
		}
	}
	if len(k.dirty) > 0 { // unsaved files are asked about whatever 不再询问 says
		action = "不保存并关闭"
		var names []string
		for _, d := range k.dirty[:min(len(k.dirty), 6)] {
			names = append(names, d.Document.Path)
		}
		msg = "以下文件有未保存的修改，关闭会丢失这些修改：\n" + strings.Join(names, "\n")
		if len(k.dirty) > 6 {
			msg += fmt.Sprintf("\n……共 %d 个", len(k.dirty))
		}
		if k.live > 0 {
			msg += "\n\n关闭还会断开连接，" + stops
		} else if k.jobs > 0 {
			msg += "\n\n关闭还会" + stops
		}
	}
	open := true
	var more func()
	if len(k.dirty) == 0 && k.live > 0 { // transfers are asked about whatever 不再询问 says, too
		more = func() { ui.Checkbox(c, &k.never, "不再询问") }
	}
	// Enter takes the focused button (docs/v2/UI-SPEC.md, the Enter rule): with edits at stake that is 取消,
	// never the loss; closing sessions alone loses nothing saved, and 关闭 is what the shortcut asked for.
	cancel, confirm := kit.BackOut("取消"), kit.Action(action, len(k.dirty) > 0)
	if len(k.dirty) == 0 {
		cancel.Focus, confirm.Focus = false, true
	}
	if kit.AlertWith(c, &open, title, msg, "", more, cancel, confirm) == 1 {
		a.later(func() {
			if k.never && len(k.dirty) == 0 {
				p := a.Prefs
				p.NoTabConfirm = true
				if e := a.P.SavePreferences(p); e != nil {
					a.fail(e)
				} else {
					a.Prefs, a.settings.draft.NoTabConfirm = p, true
				}
			}
			for _, d := range k.dirty {
				a.editor.removeDocument(d.Key)
			}
			a.closeTabs(k.ids)
		})
	}
	if !open {
		a.tabs.ask = nil
	}
}
