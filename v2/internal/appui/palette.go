package appui

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

type paletteState struct {
	open            bool
	query, previous string
	selected        int
	held            bool // the last key down was a repeat
	scroll          bool // the keys moved the selection: show it
}

func (p *paletteState) show() {
	p.open = true
	p.query, p.previous = "", "\x00" // no text of before: the first frame chooses the target of what query is by then
	p.selected = 0
}

// paletteAction is a command of the palette that is no host, tab or snippet.
type paletteAction struct {
	title string
	run   func()
}

// paletteItem is one result; run gets the modifiers held with Enter. mark, if set, draws what tells it
// apart before the title: a session's status dot, a host's color bar.
type paletteItem struct {
	group, title, detail string
	run                  func(mods ui.Modifiers)
	mark                 func(c *ui.Context)
	rank                 int // how well the query finds it
}

// The palette's groups. A session is a tab already open; a host opens a new one.
const (
	paletteSessions = "会话"
	paletteHosts    = "主机"
	paletteSnippets = "片段"
)

// fuzzy reports whether every rune of q appears in s in order, ignoring case.
func fuzzy(s, q string) bool {
	s = strings.ToLower(s)
	for _, r := range strings.ToLower(q) {
		if unicode.IsSpace(r) {
			continue
		}
		i := strings.IndexRune(s, r)
		if i < 0 {
			return false
		}
		s = s[i+len(string(r)):]
	}
	return true
}

// textRank is how well q finds a thing called name, with more known of it; loose is what of the two its
// letters alone may find.
func textRank(q hostQuery, name, more, loose string) int {
	switch {
	case strings.EqualFold(name, q.text):
		return rankName
	case hasAll(name, q.words):
		return rankPart
	case hasAll(name+"\n"+more, q.words):
		return rankText
	case fuzzy(name+" "+loose, q.text):
		return rankFuzzy
	}
	return rankNone
}

// paletteTarget is the result Enter runs unless the keys chose one: the session or host the query names whole,
// the session before the host, else the first.
func paletteTarget(items []paletteItem) int {
	at := 0
	best := rankPart
	for i, it := range items {
		if (it.group == paletteSessions || it.group == paletteHosts) && it.rank < best {
			at, best = i, it.rank
		}
	}
	return at
}

// paletteItems are the results by group, the best matches first in each.
func (a *App) paletteItems() []paletteItem {
	q := strings.TrimSpace(a.palette.query)
	var out []paletteItem
	find := newHostQuery(q)
	add := func(group, title, detail string, rank int, run func(ui.Modifiers)) bool {
		if q == "" {
			rank = rankName // all, in their own order
		}
		if rank < rankNone {
			out = append(out, paletteItem{group: group, title: title, detail: detail, rank: rank, run: run})
			return true
		}
		return false
	}
	start := 0
	sorted := func() { // ends a group
		slices.SortStableFunc(out[start:], func(x, y paletteItem) int { return x.rank - y.rank })
		start = len(out)
	}
	if strings.Contains(q, "@") {
		if cc := find.direct; find.login {
			out = append(out, paletteItem{group: "连接", title: "连接 " + q, detail: "回车直连主机", run: func(ui.Modifiers) {
				a.connect(cc)
				a.toast("正在连接 " + a.login(cc) + "…") // an unsaved host has no 连接中 tab
			}})
		}
	}
	sorted()
	// An open tab comes before the host it is a session of, so Enter switches to it instead of opening another.
	open := map[string]bool{}
	for i, s := range a.Tabs {
		if id := s.Connection.ID; id != "" && !s.Local {
			open[id] = true
		}
		title, cc := a.tabTitle(s), s.Connection
		rank := textRank(find, title, "", cc.Name+" "+cc.Host)
		if r := a.hostRank(cc, find); r <= rankPart { // its tags and notes are the host's to be found by
			rank = min(rank, r)
		}
		if add(paletteSessions, title, a.tabTooltip(s), rank, func(ui.Modifiers) { a.activateTab(i) }) {
			out[len(out)-1].mark = func(c *ui.Context) {
				_, color := a.sessionStatus(c, s)
				kit.Dot(c, color)
			}
		}
	}
	sorted()
	for _, cc := range a.hosts.recentHosts(a, len(a.Data.Connections)) {
		detail := a.login(cc)
		if open[cc.ID] { // the session above switches to it; this row opens another
			detail += " · 已打开"
		}
		rank := a.hostRank(cc, find)
		if rank == rankNone && fuzzy(cc.Name+" "+cc.Host+" "+a.resolved(cc).User+" "+strings.Join(cc.Tags, " ")+" "+a.folderPath(cc.FolderID), q) {
			rank = rankFuzzy
		}
		if add(paletteHosts, cc.Name, detail, rank, func(mods ui.Modifiers) {
			a.connect(cc)
			if mods&ui.Cmd != 0 {
				a.showBench(benchFiles)
			}
		}) {
			color := a.hostColor(cc)
			out[len(out)-1].mark = func(c *ui.Context) { kit.HostBar(c, color) }
		}
	}
	hosts := start
	sorted()
	if len(out) > hosts+30 {
		out = out[:hosts+30]
		start = len(out)
	}
	for _, v := range a.Data.Commands { // its text runs in the session at once: letters scattered in it find nothing
		add(paletteSnippets, v.Name, firstLine(v.Text), textRank(find, v.Name, v.Group+"\n"+v.Description+"\n"+v.Text, v.Group+" "+v.Description), func(mods ui.Modifiers) { a.runSnippet(v, mods&ui.Alt != 0) })
	}
	sorted()
	actions := []paletteAction{
		{"新建主机", func() { a.newHostIn(model.LocalScope, "") }},
		{"新建文件夹", func() { a.editFolder(model.Folder{}) }},
		{"打开本地终端", a.P.Local},
		{"连接管理器", a.openManager},
		{"打开设置", func() { a.openSettings("") }},
		{"切换深浅色", a.toggleAppearance},
		{"导入主机", func() { a.openImport("") }},
		{"导出主机", func() { a.openExport(nil) }},
		{"管理密钥", func() { a.openManagerPage(managerKeys) }},
		{"管理代理", func() { a.openManagerPage(managerProxies) }},
		{"管理凭据", func() { a.openManagerPage(managerCredentials) }},
		{"管理主机密钥", func() { a.openManagerPage(managerHostKeys) }},
		{"Agent 与 MCP", func() { a.openSettings("Agent") }},
		{"回收站", func() { a.openManagerPage(managerTrash) }},
		{"nexttrace 路径", a.openNexttrace},
		{"发送命令…", func() { a.snippets.commandOpen = true }},
		{"新建片段", func() { a.editSnippet(model.Command{Group: "默认"}) }},
		{"显示 / 隐藏左栏", func() { a.layout.leftHidden = !a.layout.leftHidden }},
		{"显示 / 隐藏底部工作区", func() { a.layout.benchHidden = !a.layout.benchHidden }},
		{"显示 / 隐藏活动栏", func() { a.layout.rightOpen = !a.layout.rightOpen }},
		{"显示 / 隐藏监视网格", a.toggleGrid},
		{"SFTP", func() { a.showBench(benchFiles) }},
		{"命令库", func() { a.showBench(benchSnippets) }},
		{"状态监控", func() { a.showBench(benchMonitor) }},
		{"传输队列", func() { a.layout.rightOpen = true }},
		{"云同步", func() { a.openSettings("云同步") }},
	}
	if len(a.ended()) > 1 {
		actions = append(actions, paletteAction{"全部重新连接", a.reconnectAll})
	}
	if len(a.editor.documents) > 0 {
		actions = append(actions, paletteAction{"远程编辑器", a.focusEditor})
	}
	if state := a.P.AgentOverview(); state.URL != "" { // the MCP service is on
		if state.Halted {
			actions = append(actions, paletteAction{"恢复 Agent", func() { a.P.AgentHalt(false) }})
		} else {
			actions = append(actions, paletteAction{"紧急停止 Agent", func() {
				a.P.AgentHalt(true)
				a.toast("已紧急停止 Agent")
			}})
		}
	}
	if s := a.current(); s != nil {
		actions = append(actions, []paletteAction{
			{"复制会话", func() { a.cloneSession(s) }},
			{"重新连接", func() { a.requestReconnect(s) }},
			{"重命名标签页", func() { a.startRename(s) }},
			{"关闭标签页", func() { a.requestClose(s.ID) }},
			{"清屏", func() { s.Terminal.ClearScreen() }},
			{"清除滚动缓冲", func() { s.Terminal.ClearScrollback() }},
			{"输入命令", func() { // the command bar, where a terminal shows
				a.activateTab(a.Active)
				a.cmdbar.focus = true
			}},
			{"查找终端内容", func() {
				a.activateTab(a.Active)
				if !a.cmdbar.finding {
					a.toggleFind()
				}
			}},
		}...)
		if !s.Local && !a.P.Exited(s.ID) {
			actions = append(actions, paletteAction{"进程管理器", func() { a.openTool(toolProcess, s) }}, paletteAction{"网络管理器", func() { a.openTool(toolNetwork, s) }})
		}
		if !s.Local && a.Prefs.ShellIntegration != "off" {
			for _, shell := range []string{"bash", "zsh"} {
				actions = append(actions, paletteAction{"让 SFTP 面板跟随终端目录（" + shell + "）", func() { a.insertShellHook(s, shell) }})
			}
		}
	}
	for _, v := range actions {
		key := actionKey(v.title)
		if v.title == "关闭标签页" && a.activeTabKey() != a.activeID() { // the key closes the tool or the document that shows
			key = ""
		}
		add("操作", v.title, key, textRank(find, v.title, "", ""), func(ui.Modifiers) { v.run() })
	}
	sorted()
	return out
}

// paletteHint says what Enter does to the selected result, and with which modifier.
func paletteHint(items []paletteItem, selected int) string {
	if selected < 0 || selected >= len(items) {
		return ""
	}
	switch items[selected].group {
	case paletteSessions:
		return "回车 切换到该会话"
	case paletteHosts:
		return "回车 连接 · " + shortcutLabel("回车") + " 连接并打开 SFTP"
	case paletteSnippets:
		return "回车 发送到当前会话 · " + altShortcutLabel("回车") + " 发送到全部会话"
	}
	return "回车执行"
}

// actionKey is the shortcut the palette shows beside an action that has one. The letters take appMod
// (⌘ on macOS, Ctrl+Shift elsewhere: a plain Ctrl+letter belongs to the shell); the comma takes ⌘ or Ctrl.
func actionKey(title string) string {
	switch title {
	case "打开本地终端":
		return appShortcutLabel("T")
	case "连接管理器":
		return appShortcutLabel("O")
	case "打开设置":
		return shortcutLabel(",")
	case "显示 / 隐藏左栏":
		return appShortcutLabel("B")
	case "显示 / 隐藏底部工作区":
		return appShortcutLabel("J")
	case "命令库":
		return chord(osName, ui.Cmd|ui.Shift, "S")
	case "状态监控":
		return chord(osName, ui.Cmd|ui.Shift, "M")
	case "复制会话":
		return chord(osName, ui.Cmd|ui.Shift, "D")
	case "关闭标签页":
		return appShortcutLabel("W")
	case "输入命令":
		return appShortcutLabel("L")
	case "查找终端内容":
		return findShortcutLabel()
	}
	return ""
}

func (a *App) toggleAppearance() {
	p := a.Prefs
	if p.Appearance == "深色" {
		p.Appearance = "浅色"
	} else {
		p.Appearance = "深色"
	}
	a.savePreferences(p)
}

// insertShellHook types the directory hook into the session for the user to review and run.
func (a *App) insertShellHook(s *Session, shell string) {
	command, e := a.P.ShellCommand(shell)
	if e != nil {
		a.fail(e)
		return
	}
	a.report(a.P.Send(s.ID, strings.TrimRight(command, "\r\n")), "已填入目录跟踪脚本，按回车执行") // one line; the leading space keeps it out of the history
	a.tabs.term.Focus()
}

func (a *App) paletteView(c *ui.Context, anchor ui.Element) {
	p := &a.palette
	if !p.open {
		return
	}
	t := c.Theme()
	items := a.paletteItems()
	if p.query != p.previous {
		p.previous, p.selected, p.scroll = p.query, paletteTarget(items), true
	}
	p.selected = max(0, min(p.selected, len(items)-1))
	run := func(i int, mods ui.Modifiers) {
		if i < 0 || i >= len(items) {
			return
		}
		p.open = false
		item := items[i]
		a.later(func() { item.run(mods) })
	}
	ui.PopoverBase(c, anchor, &p.open, func(panel ui.Element) {
		// The panel opens over the title bar's search field, its input where the field was: one search
		// field that grew into the results, not a second one under it.
		kit.Floating(c, panel, kit.LiftPanel).AttachTo(anchor, ui.AnchorTop, ui.AnchorTop).Margin(-4, 0, 0, 0).Width(560).Padding(4, 8, 8, 8).Gap(6)
		box := kit.SearchBox(t, ui.Row(c).FillWidth().Shrink(0), true)
		var in ui.Element
		box.Children(func() {
			kit.SearchIcon(c)
			in = ui.TextInputBase(c, &p.query).Label("命令面板").Placeholder("搜索主机、会话、片段和操作，或输入 user@host").Grow(1).MinWidth(0).FontSize(kit.FontBody).AutoFocus()
		})
		in.ObserveInput(func(ev ui.InputEvent) {
			if ev.Kind == ui.InputKeyDown {
				p.held = ev.Repeat
			}
		}).OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyDown:
				p.selected, p.scroll = min(p.selected+1, len(items)-1), true
			case ui.KeyUp:
				p.selected, p.scroll = max(p.selected-1, 0), true
			case ui.KeyEnter:
				if !p.held { // the Enter that opened the palette may still be down
					run(p.selected, k.Mods)
				}
			case ui.KeyEscape:
				p.open = false
			default:
				return false
			}
			return true
		})
		ui.Scroll(c).MaxHeight(420).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(1).Children(func() {
				if len(items) == 0 {
					kit.NoMatch(c, "没有结果")
				}
				group := ""
				for i, it := range items {
					if it.group != group {
						group = it.group
						kit.SectionLabel(c, group).Padding(6, 8, 2, 8)
					}
					row := kit.RowButton(c.Key(fmt.Sprint("palette-", i)), it.title).Padding(6, 8).Gap(8).AlignItems(ui.Center)
					on := i == p.selected
					if on {
						kit.SelectedRow(t, row, true) // the keys that move it are the input's: it has the keyboard
						if p.scroll {
							row.ScrollIntoView()
							p.scroll = false
						}
					}
					row.Children(func() {
						if it.mark != nil { // one width for the dot and the bar, so the titles line up
							ui.Row(c).Size(8, 14).Shrink(0).Center().Children(func() { it.mark(c) })
						}
						ui.Text(c, it.title).SingleLine().Grow(1).MinWidth(0)
						if it.detail != "" {
							ui.Text(c, it.detail).FontSize(kit.FontSmall).TextColor(kit.MutedOnRow(t, on)).SingleLine().MaxWidth(240)
						}
					})
					if row.Clicked() {
						run(i, row.ClickModifiers())
					}
				}
			})
		})
		kit.Muted(c, paletteHint(items, p.selected)).Padding(2, 4)
	})
}
