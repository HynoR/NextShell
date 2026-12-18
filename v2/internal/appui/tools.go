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
	name := t.host
	if s := a.toolSession(t); s != nil {
		name = orDefault(s.Connection.Name, s.Title)
	}
	if t.kind == toolNetwork {
		return "网络 · " + name
	}
	return "进程 · " + name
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
		tab := tabs.Tab(first+n).Label(title).Height(28).Padding(0, 6, 0, 10).Gap(6).Radius(t.Radius).AlignItems(ui.Center).Tooltip(title)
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
		tabLook(t, tab, on, a.content(t))
		tab.Children(func() {
			color := t.TextMuted
			if on {
				color = t.Text
			}
			ui.Icon(c, kit.Icons[tool.icon()]).FontSize(kit.IconTiny).TextColor(color)
			ui.Text(c, title).SingleLine().MaxWidth(180).FontSize(kit.FontBody).TextColor(color)
			if kit.TabIconButton(c, "关闭标签页 "+title, "关闭标签页", "close", t.TextMuted) {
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
	ui.Column(c).Fill().MinWidth(0).MinHeight(0).Background(t.Background).Padding(4, 0, 0, 0).Children(func() {
		switch {
		case s != nil && !a.monitorOn(s):
			kit.EmptyState(c, "状态监控已关闭", "可在主机设置中开启「状态监控」")
		case s != nil && a.monitorStopped(s):
			ui.Column(c).Fill().Padding(24).Center().Children(func() { a.monitorUnreadable(c, s, true) })
		case h == nil || h.full.At.IsZero():
			reading(c)
		case tool.kind == toolNetwork:
			a.networkTable(c, s, h.full.Network, cached)
		default:
			id := ""
			if s != nil {
				id = s.ID
			}
			a.processTable(c, id, h.full, cached)
		}
	})
}

// pendingTabs are the saved hosts being connected to that have no tab saying so: none exists yet, or
// only live ones (a further connection is on its way). A tab that ended and is reconnecting says it itself.
func (a *App) pendingTabs() []model.Connection {
	var out []model.Connection
	for id := range a.hosts.connecting {
		if cc, ok := a.host(id); ok && !slices.ContainsFunc(a.Tabs, func(s *Session) bool { return s.Connection.ID == id && a.P.Exited(s.ID) }) {
			out = append(out, cc)
		}
	}
	run := a.hosts.run // its hosts in the order their tabs will have
	slices.SortFunc(out, func(x, y model.Connection) int {
		return cmp.Or(cmp.Compare(run.place(x.ID), run.place(y.ID)), cmp.Compare(x.Name, y.Name))
	})
	return out
}

// pendingStrip shows a 连接中 tab for each of them, until the session replaces it.
func (a *App) pendingStrip(c *ui.Context, pending []model.Connection) {
	if len(pending) > 1 { // they scroll, as the tabs do, rather than shrink until no name is left
		ui.ScrollHorizontal(c.Key("pending")).Height(38).MinWidth(160).Shrink(1).Children(func() {
			ui.Row(c).Height(38).Gap(4).AlignItems(ui.Center).Children(func() { a.pendingChips(c, pending) })
		})
		return
	}
	a.pendingChips(c, pending)
}
func (a *App) pendingChips(c *ui.Context, pending []model.Connection) {
	t := c.Theme()
	for _, cc := range pending {
		chip := ui.Row(c.Key("pending-"+cc.ID)).Height(28).Padding(0, 10).Gap(6).Radius(t.Radius).AlignItems(ui.Center).Background(t.Background).Border(1, t.Border).Label("连接中 " + cc.Name).ContextMenu(func(m *ui.Menu) {
			if m.Item("取消连接").Chosen() {
				a.later(func() { a.cancelConnect(cc.ID) })
			}
			if n, label := a.manyWaiting(); n > 1 && m.Item(label).Chosen() {
				a.later(a.cancelMany)
			}
		})
		if len(pending) > 1 {
			chip.Shrink(0)
		}
		chip.Children(func() {
			ui.Box(c).Size(3, 14).Radius(kit.RadiusFull).Background(hostColor(cc))
			ui.Box(c).Size(6, 6).Radius(kit.RadiusFull).Background(t.Warning)
			ui.Text(c, cc.Name).SingleLine().MaxWidth(180).FontSize(kit.FontBody)
			ui.Text(c, "连接中").FontSize(kit.FontCaption).TextColor(t.Warning).SingleLine()
			if kit.TabIconButton(c, "取消连接 "+cc.Name, "取消连接", "close", t.TextMuted) {
				a.later(func() { a.cancelConnect(cc.ID) })
			}
		})
	}
}

// cancelConnect stops connecting to saved host id; its 连接中 tab or status goes.
func (a *App) cancelConnect(id string) {
	delete(a.hosts.connecting, id)
	a.P.CancelConnect(id)
	a.settle(id)
}

// connectingView fills the centre column while the first tab is still connecting.
func (a *App) connectingView(c *ui.Context, pending []model.Connection) {
	ui.Column(c).Grow(1).FillWidth().MinHeight(0).Center().Gap(10).Background(a.page(c.Theme())).Children(func() {
		ui.Spinner(c)
		ui.Text(c, "正在连接 "+pending[0].Name+"…").Bold()
		kit.Muted(c, a.login(pending[0]))
		ui.Row(c).Gap(8).Children(func() {
			// The second click of a double click on the home page lands here, maybe on this button.
			if ui.Button(c, "取消").Label("取消连接").Clicked() && time.Since(a.welcome.clicked) > doubleClickTime || c.Shortcut(0, ui.KeyEscape) {
				a.later(func() { a.cancelConnect(pending[0].ID) })
			}
			a.cancelManyButton(c)
		})
		kit.Muted(c, "按 Esc 取消").FontSize(kit.FontCaption)
	})
}
