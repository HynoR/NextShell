package appui

import (
	"cmp"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// A tool tab is the process or network manager of one host, a tab beside the host's sessions as in 1.x.
// It reads the host's current session; the full probe runs while the tab exists, and closing it stops it.
type toolTab struct{ kind, host string } // host is a hostKey

const (
	toolProcess = "process"
	toolNetwork = "network"
)

func (t toolTab) key() string { return t.kind + ":" + t.host }
func (t toolTab) icon() string {
	if t.kind == toolNetwork {
		return "globe"
	}
	return "cpu"
}

// toolSession is the session a tool tab samples: its host's connected session, else any of them.
func (a *App) toolSession(t toolTab) *Session { return a.hostSession(t.host) }

func (a *App) toolTitle(t toolTab) string {
	if t.kind == toolNetwork {
		return "网络 · " + a.toolHost(t)
	}
	return "进程 · " + a.toolHost(t)
}

// toolHost is the name of the tool tab's host.
func (a *App) toolHost(t toolTab) string {
	if s := a.toolSession(t); s != nil {
		return orDefault(s.Connection.Name, s.Title)
	}
	return t.host
}

// openTool opens (or shows) the host's tool tab.
func (a *App) openTool(kind string, s *Session) {
	t := toolTab{kind, hostKey(s)}
	if !slices.Contains(a.monitor.tools, t) {
		a.monitor.tools = append(a.monitor.tools, t)
	}
	a.showTool(t)
}
func (a *App) showTool(t toolTab) {
	if s := a.toolSession(t); s != nil {
		a.Active = a.tabIndex(s.ID)
		a.monitor.tool = t.key()
		a.editor.shown = ""
	}
}
func (a *App) closeTool(t toolTab) {
	a.monitor.tools = slices.DeleteFunc(a.monitor.tools, func(o toolTab) bool { return o == t })
	if a.monitor.tool == t.key() {
		a.monitor.tool = ""
	}
}

// dropTools closes the tool tabs whose host has no session left.
func (a *App) dropTools() {
	for _, t := range slices.Clone(a.monitor.tools) {
		if a.toolSession(t) == nil {
			a.closeTool(t)
		}
	}
}

// activeTool is the tool tab shown, or nil while a terminal shows: it shows only with its host's session active.
func (a *App) activeTool() *toolTab {
	for _, t := range a.monitor.tools {
		if t.key() == a.monitor.tool {
			if s := a.current(); s != nil && hostKey(s) == t.host {
				return &t
			}
		}
	}
	a.monitor.tool = ""
	return nil
}

// toolTabs are the tool tabs of the strip, after the sessions'; first is the index of the first.
func (a *App) toolTabs(c *ui.Context, tabs ui.TabsParts, first int) {
	t := c.Theme()
	for n, tool := range slices.Clone(a.monitor.tools) {
		on := a.monitor.tool == tool.key()
		title := a.toolTitle(tool)
		tab := tabs.Tab(first + n).Label(title).Tooltip(title).SnapAlignY(ui.Start)
		if a.tabs.reveal == "tool:"+tool.key() {
			tab.ScrollIntoView()
		}
		if a.middleClicked(tab, "tool:"+tool.key()) {
			a.later(func() { a.closeTool(tool) })
		}
		tab.ContextMenu(func(m *ui.Menu) {
			if m.Item("关闭").Chosen() {
				a.later(func() { a.closeTool(tool) })
			}
		})
		kit.Tab(t, tab, on, a.content(t))
		tab.Children(func() {
			color := t.TextMuted
			if on {
				color = t.Text
			}
			ui.Icon(c, kit.Icons[tool.icon()]).FontSize(kit.IconTiny).TextColor(color)
			kit.TabText(c, t, title, on)
			if kit.TabIconButton(c, t, "关闭标签页 "+title, "关闭标签页", "close", t.TextMuted) {
				a.later(func() { a.closeTool(tool) })
			}
		})
	}
}

// toolView is the centre column while a tool tab shows: the host's processes or connections.
func (a *App) toolView(c *ui.Context, tool toolTab) {
	t := c.Theme()
	s := a.toolSession(tool)
	h := a.monitor.hosts[tool.host]
	// The tab names the tool and its host; the table's first line carries 缓存数据 when what it lists is old.
	cached := h != nil && !h.full.At.IsZero() && (s == nil || a.cached(s, h) || !a.sampling(s))
	ui.Column(c.Key(tool.key())).Fill().MinWidth(0).MinHeight(0).Background(a.page(t)).Padding(4, 0, 0, 0).Children(func() {
		switch {
		case s != nil && !a.monitorOn(s):
			a.monitorOffState(c, s)
		case s != nil && a.monitorStopped(s):
			ui.Column(c).Fill().Padding(24).Center().Children(func() { a.monitorUnreadable(c, s, true) })
		case h == nil || h.full.At.IsZero():
			reading(c)
		case tool.kind == toolNetwork:
			a.networkTable(c, s, h, cached)
		default:
			id := ""
			if s != nil {
				id = s.ID
			}
			a.processTable(c, id, a.toolHost(tool), h, cached)
		}
	})
}

// pendingTab is a connection on its way that no tab says; id is what cancelConnect takes for it.
type pendingTab struct {
	model.Connection
	id string
}

// pendingTabs are the saved hosts a new tab is on its way to, and the sessions being replaced while they still
// live, whose tabs say 已连接. A tab that ended and is reconnecting says it itself.
func (a *App) pendingTabs() []pendingTab {
	var out []pendingTab
	for id := range a.hosts.connecting {
		if cc, ok := a.host(id); ok {
			out = append(out, pendingTab{cc, id})
		}
	}
	for _, s := range a.Tabs {
		if !s.Local && a.tabs.reconnecting[s.ID] && !a.P.Exited(s.ID) {
			cc, ok := a.host(s.Connection.ID)
			if !ok {
				cc = s.Connection
			}
			out = append(out, pendingTab{cc, s.ID})
		}
	}
	run := a.hosts.run // its hosts in the order their tabs will have
	slices.SortFunc(out, func(x, y pendingTab) int {
		return cmp.Or(cmp.Compare(run.place(x.id), run.place(y.id)), cmp.Compare(x.Name, y.Name), cmp.Compare(x.id, y.id))
	})
	return out
}

// pendingChips show a 连接中 chip for each of them, after the tabs, until the session replaces it; lead is
// the room before the first.
func (a *App) pendingChips(c *ui.Context, pending []pendingTab, lead float32) {
	t := c.Theme()
	for i, cc := range pending {
		chip := ui.Row(c.Key("pending-" + cc.id)).Label("连接中 " + cc.Name).ContextMenu(func(m *ui.Menu) {
			if m.Item("取消连接").Chosen() {
				a.later(func() { a.cancelConnect(cc.id) })
			}
			if n, label := a.manyWaiting(); n > 1 && m.Item(label).Chosen() {
				a.later(a.cancelMany)
			}
		})
		kit.Tab(t, chip, false, ui.Color{})
		if i == 0 {
			chip.Margin(0, 0, 0, lead)
		}
		chip.Shrink(0).SnapAlignY(ui.Start).Children(func() {
			kit.HostBar(c, hostColor(cc.Connection))
			kit.Dot(c, t.Warning)
			kit.TabText(c, t, cc.Name, true)
			ui.Text(c, "连接中").FontSize(kit.FontCaption).TextColor(t.Warning).SingleLine()
			if kit.TabIconButton(c, t, "取消连接 "+cc.Name, "取消连接", "close", t.TextMuted) {
				a.later(func() { a.cancelConnect(cc.id) })
			}
		})
	}
}

// cancelConnect stops the new tab on its way to saved host id, or the reconnect of session id; its 连接中
// goes. The other attempts to the same host go on.
func (a *App) cancelConnect(id string) {
	delete(a.hosts.connecting, id)
	delete(a.tabs.reconnecting, id)
	a.P.CancelConnect(id)
	a.forget(id, true)
	a.settle(id)
}

// connectingView fills the centre column while the first tab is still connecting.
func (a *App) connectingView(c *ui.Context, pending []pendingTab) {
	kit.LoadingWith(c, "正在连接 "+pending[0].Name+"…", a.login(pending[0].Connection), "按 Esc 取消", func() {
		// The second click of a double click on the home page lands here, maybe on this button.
		if ui.Button(c, "取消").Label("取消连接").Clicked() && time.Since(a.welcome.clicked) > doubleClickTime || c.Shortcut(0, ui.KeyEscape) {
			a.later(func() { a.cancelConnect(pending[0].id) })
		}
		a.cancelManyButton(c)
	}).Background(a.page(c.Theme()))
}
