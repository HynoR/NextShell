package appui

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

type welcomeState struct{ quick string }

// quickConnect connects to a saved host by name, or to user@host[:port]. Other text is looked for in the
// saved hosts' names and addresses: one match connects, anything else opens the command palette on it.
func (a *App) quickConnect(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	for _, cc := range a.Data.Connections {
		if !cc.Deleted && strings.EqualFold(cc.Name, text) {
			a.connect(cc)
			return true
		}
	}
	if !strings.Contains(text, "@") {
		var found []model.Connection
		for _, cc := range a.Data.Connections {
			if !cc.Deleted && (containsFold(cc.Name, text) || containsFold(cc.Host, text)) {
				found = append(found, cc)
			}
		}
		if len(found) == 1 {
			a.connect(found[0])
		} else {
			a.palette.show()
			a.palette.query = text
		}
		return true
	}
	cc, e := model.QuickConnect(text)
	if e != nil {
		a.fail(e)
		return false
	}
	a.connect(cc)
	a.toast("正在连接 " + a.login(cc) + "…") // an unsaved host has no 连接中 tab
	return true
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func (a *App) welcomeView(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c).Fill().Children(func() {
		ui.Column(c).FillWidth().Padding(64, 32).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Width(560).Gap(24).Children(func() {
				ui.Text(c, "NextShell").FontSize(28).Bold().AlignSelf(ui.Center)
				in := ui.TextInput(c, &a.welcome.quick).Label("快速连接").Placeholder("user@host 或主机名，回车连接").FillWidth().Height(36).AutoFocus()
				if in.Submitted() && a.quickConnect(a.welcome.quick) {
					a.welcome.quick = ""
				}
				hosts := a.hosts.recentHosts(a, 6) // two full rows of three
				// 最近 only when every card was connected to, as the 「+」 menu's 最近连接; padded out with
				// favorites or other saved hosts, they are just 主机.
				title := "最近"
				if len(a.hosts.connectedHosts(a, len(hosts))) < len(hosts) {
					title = "主机"
				}
				if len(hosts) == 0 {
					// First run: the three ways in, as cards of one kind; no button row repeats them.
					ui.Column(c).FillWidth().Gap(8).Children(func() {
						muted(c, "开始使用")
						guide(c, "新建主机", "添加常用 SSH 服务器", func() { a.newHost("") })
						guide(c, "导入 NextShell 1.x / FinalShell 连接", "选择 1.x 导出的连接文件，或 FinalShell 的配置目录", func() { a.openImport("") })
						guide(c, "打开本地终端", "不连服务器，直接使用本机 Shell", func() { a.P.Local() })
					})
				} else {
					ui.Column(c).FillWidth().Gap(8).Children(func() {
						muted(c, title)
						ui.Grid(c).Columns(3).FillWidth().Gap(8).Children(func() {
							for _, cc := range hosts {
								if card(c, "recent-"+cc.ID, cc.Name, a.resolved(cc).User+"@"+cc.Host, a.hostColor(cc)).Clicked() {
									a.connect(cc)
								}
							}
						})
					})
					// The local terminal is here once, not also as a card among the hosts.
					ui.Row(c).Gap(8).Children(func() {
						if ui.Button(c, "+ 新建主机").Clicked() {
							a.newHost("")
						}
						if ui.Button(c, "导入…").Clicked() {
							a.openImport("")
						}
						if ui.Button(c, "打开本地终端").Clicked() {
							a.P.Local()
						}
					})
				}
				muted(c, appShortcutLabel("K")+" 搜索主机、会话和操作").AlignSelf(ui.Center).TextColor(t.TextMuted)
			})
		})
	})
}

// card is a recent host: its color bar, as on its tile and tab, then its name over its address.
func card(c *ui.Context, key, title, sub string, bar ui.Color) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(key)).Label(title).Tooltip(title+"  "+sub).Padding(10, 12).Gap(8).Radius(t.Radius).Border(1, t.Border).Background(t.Surface)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Row().AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(3, 30).Radius(1.5).Background(bar).Shrink(0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).Bold().SingleLine()
			ui.Text(c, sub).Font("monospace").FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
	})
	return b
}

func guide(c *ui.Context, title, sub string, run func()) {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(title)).Label(title).FillWidth().Padding(12).Gap(2).Radius(t.Radius).Border(1, t.Border).Background(t.Surface)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Column().Children(func() {
		ui.Text(c, title).Bold()
		ui.Text(c, sub).FontSize(12).TextColor(t.TextMuted)
	})
	if b.Clicked() {
		run()
	}
}
