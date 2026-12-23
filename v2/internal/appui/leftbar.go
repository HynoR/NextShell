package appui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// leftColumn is the active session's address and its server's live readings; ⌘B
// folds it to a strip that keeps the status dot. With no session to show
// (welcome, connecting, or only a background tab) it draws nothing, and the
// remembered fold is left as it is.
func (a *App) leftColumn(c *ui.Context) {
	s := a.current()
	a.traceDrawer(c)
	if s == nil {
		return
	}
	t := c.Theme()
	if a.layout.leftHidden {
		ui.Column(c).Width(stripWidth).FillHeight().Padding(8, 0).Gap(kit.StripGap).AlignItems(ui.Center).Background(a.frame(t)).BorderColor(t.Border).BorderWidth(0, 1, 0, 0).Children(func() {
			if kit.IconButtonTip(c, "展开左栏", "展开左栏 "+appShortcutLabel("B"), "panel-left").Clicked() {
				a.layout.leftHidden = false
			}
			label, color := a.sessionStatus(c, s)
			kit.Dot(c, color).Label(label).Tooltip(label)
		})
		return
	}
	col := ui.Column(c).Width(leftWidth).FillHeight().Background(a.frame(t)).BorderColor(t.Border).BorderWidth(0, 1, 0, 0)
	// LayoutBounds is the previous frame's: the first one has the disks at their full height.
	height := col.LayoutBounds().H
	if height <= 0 {
		c.Invalidate()
	}
	col.Children(func() {
		a.sessionCard(c, s)
		var h *hostMonitor
		// The rows are flat buttons whose own padding of 4 puts their text 12 from the column's edge.
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Padding(4, 8, 12, 8).Gap(2).Children(func() {
				h = a.monitorSidebar(c, s)
				a.pingCard(c, s)
			})
		})
		if h != nil {
			a.sidebarDisks(c, h, height)
		}
	})
}

func (a *App) foldLeft(c *ui.Context) {
	if kit.IconButtonTip(c, "收起左栏", "收起左栏 "+appShortcutLabel("B"), "panel-left").Clicked() {
		a.layout.leftHidden = true
	}
}

// sessionStatus is the state the session card and the tab show.
func (a *App) sessionStatus(c *ui.Context, s *Session) (string, ui.Color) {
	return a.sessionStatusIn(c.Theme(), s)
}

// sessionStatusIn is sessionStatus in the colors of t: the selected tab's may be GroundTheme's.
func (a *App) sessionStatusIn(t *ui.Theme, s *Session) (string, ui.Color) {
	switch {
	case !a.P.Exited(s.ID):
		if s.Local {
			return "运行中", t.Success
		}
		return "已连接", t.Success
	case s.Local:
		return "已退出", t.TextMuted
	case a.tabs.reconnecting[s.ID]:
		return "连接中", t.Warning
	case a.tabs.failed[s.ID]:
		return "失败", t.Danger
	}
	return "已断开", t.TextMuted
}

// reconnect reopens a session's tab; its card says 连接中 until the new session or a failure arrives, and
// asking again meanwhile does nothing.
func (a *App) reconnect(s *Session) {
	if a.tabs.reconnecting[s.ID] {
		return
	}
	a.markReconnecting(s)
	a.launched(s.Connection, s.ID)
	a.P.Reconnect(s)
}

// markReconnecting shows the tab of s as 连接中, unlike the other tabs of its host.
func (a *App) markReconnecting(s *Session) {
	a.tabs.reconnecting[s.ID] = true
	delete(a.tabs.failed, s.ID)
	delete(a.hosts.failed, s.Connection.ID)
	a.hosts.run.retried(s.ID)
}

// cloneSession opens a further session as s, shown as 连接中 meanwhile.
func (a *App) cloneSession(s *Session) {
	if !s.Local {
		a.markConnecting(s.Connection)
		if id := s.Connection.ID; id != "" {
			a.remember([]string{id})
		}
		a.launched(s.Connection, "")
	}
	a.P.CloneSession(s)
}

// requestReconnect is a reconnect the user asked for in a menu: a session still alive is replaced, and what
// runs in it ends, so that asks first (a connected SSH tab as a close does, the 不再询问 preference
// included). A session that has ended reconnects at once.
func (a *App) requestReconnect(s *Session) {
	if a.tabs.reconnecting[s.ID] {
		return
	}
	if a.P.Exited(s.ID) || !s.Local && a.Prefs.NoTabConfirm {
		a.reconnect(s)
		return
	}
	title, msg, action := "重新连接 "+a.tabTitle(s)+"？", "正在运行的命令会中断。", "断开并重新连接"
	if s.Local {
		title, msg, action = "重新打开 "+a.tabTitle(s)+"？", "将结束终端内正在运行的程序。", "结束并重新打开"
	}
	a.confirmDanger(title, msg, action, func() {
		if a.tabIndex(s.ID) >= 0 { // the tab may have closed while the question was open
			a.reconnect(s)
		}
	})
	a.dialogs.pending.closed = func() { a.later(a.focusTerminal) } // the menu's tab had the keyboard
}

// sessionCard is the column's head: the address, which copies, and the fold. The tab's dot already says the
// state, so the card says it only where something can be done about it: an ended session's reconnect.
// The rest of what is known of the session (its encoding, uptime and the program's title) is the address's tooltip.
func (a *App) sessionCard(c *ui.Context, s *Session) {
	t := c.Theme()
	label, _ := a.sessionStatus(c, s)
	exited := a.P.Exited(s.ID)
	ui.Column(c).FillWidth().Padding(8, 8, 8, 8).Gap(6).Children(func() {
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
			if s.Local {
				kit.Muted(c, "本地终端").SingleLine().Padding(0, 4).Grow(1).MinWidth(0)
			} else {
				addr := shortAddress(s.Connection)
				copied := time.Since(a.layout.copied) < 1500*time.Millisecond
				b := kit.FlatButton(c, "复制地址 "+addr).Tooltip(a.addressTip(s, exited)).Gap(6).Radius(kit.RadiusSmall).AlignItems(ui.Center).Grow(1).MinWidth(0).Padding(4)
				b.Children(func() {
					ui.Text(c, addr).Font("monospace").FontSize(kit.FontSmall).SingleLine().TruncateMiddle().Grow(1).MinWidth(0)
					if copied {
						c.After(1500 * time.Millisecond)
						ui.Text(c, "已复制").FontSize(kit.FontCaption).TextColor(kit.AccentInk(t)).SingleLine()
					}
				})
				if b.Clicked() {
					a.P.CopyText(addr)
					a.layout.copied = time.Now()
				}
			}
			a.foldLeft(c)
		})
		switch {
		case !exited:
		case label == "连接中":
			ui.Box(c).Padding(0, 4).Children(func() { kit.LoadingLine(c, "正在重新连接…") })
		default:
			hint, action := "已断开 · 按回车重新连接", "重新连接"
			if s.Local {
				hint, action = "终端已退出 · 按回车重新打开", "重新打开"
			}
			ui.Column(c).FillWidth().Padding(0, 4).Gap(6).Children(func() {
				kit.Muted(c, hint)
				if ui.Button(c, action).FillWidth().Clicked() {
					a.reconnect(s)
				}
				a.reconnectAllButton(c, s, true)
			})
		}
	})
}

// shortAddress is user@host, with the port only when it is not SSH's own 22.
func shortAddress(cc model.Connection) string {
	addr := cc.Address()
	if cc.Port == 22 || cc.Port == 0 {
		addr = cc.Host
	}
	return cc.User + "@" + addr
}

// addressTip is the address's tooltip: the whole of it, how to copy it, then its encoding when not UTF-8, how long it has been
// up, and the title the program set, which the tab does not show.
func (a *App) addressTip(s *Session, exited bool) string {
	parts := []string{"点击复制"}
	if enc := strings.ToUpper(orDefault(s.Connection.Encoding, "utf-8")); enc != "UTF-8" {
		parts = append(parts, enc)
	}
	if !exited {
		parts = append(parts, connectedFor(a.tabs.started[s.ID]))
	}
	tip := shortAddress(s.Connection) + "\n" + strings.Join(parts, " · ")
	if title := a.P.TerminalTitle(s.ID); title != "" {
		tip += "\n" + title
	}
	return tip
}

// connectedFor is how long the session has been up: 刚刚连接, 已连接 5 分钟, 已连接 2 小时 3 分钟.
func connectedFor(at time.Time) string {
	d := time.Since(at)
	switch {
	case at.IsZero() || d < time.Minute:
		return "刚刚连接"
	case d < time.Hour:
		return fmt.Sprintf("已连接 %d 分钟", int(d.Minutes()))
	default:
		return fmt.Sprintf("已连接 %d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
	}
}
