package appui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

// welcomeState is the home page: the title bar's field, and the hosts below it.
type welcomeState struct {
	quick, previous string
	pick            string    // the key of the tinted row: what Enter acts on, "" for none
	field           ui.Handle // the title bar's input
	input           ui.Element
	list            ui.ListState
	grab            bool // nothing has the keyboard: the field takes it in this frame
	want            bool // what had the keyboard is gone: the field takes it once it may
	tabbed          bool // the last key down in the window was Tab
	// The last frame: the page showed, a dialog or the palette covered it, the activity column was open, and
	// the keyboard was in the window itself.
	home, covered, right, within bool
	held                         bool      // the last key down was a repeat
	cols                         int       // cards side by side
	clicked                      time.Time // the last click on a row that moves the others or leaves the page
}

// homeHosts is how many hosts the page lists while nothing is typed; the manager has them all.
const homeHosts = 10

// atHome reports whether the home page shows: the title bar's search is its field then.
func (a *App) atHome() bool {
	return !a.gridShown() && a.current() == nil && a.activeEditor() == nil && (len(a.Tabs) > 0 || len(a.pendingTabs()) == 0)
}

// homeRow is a line of the page: a heading, a host, or a host not saved to connect to.
type homeRow struct {
	key    string
	title  string // a heading's
	id     string // a saved host's
	direct model.Connection
}

func (r homeRow) heading() bool { return r.title != "" }

// homeRows is the page for what is typed, under title, and the key of the row Enter acts on unless the keys
// chose one. With nothing typed it is the hosts last connected to, and while those are few, others.
func (a *App) homeRows(q string) (title string, rows []homeRow, target string) {
	if q = strings.TrimSpace(q); q != "" {
		rows, target = a.homeFound(q)
		return "搜索结果", rows, target
	}
	title = "主机"
	connected := a.hosts.connectedHosts(a, homeHosts)
	if len(connected) > 0 {
		title = "最近连接"
	}
	for i, cc := range a.hosts.recentHosts(a, homeHosts) { // connected ones first, then favorites
		if i == len(connected) && i > 0 {
			rows = append(rows, homeRow{key: "#other", title: "其他主机"})
		}
		rows = append(rows, homeRow{key: cc.ID, id: cc.ID})
	}
	return title, rows, ""
}

// homeFound is the hosts q finds: those called exactly so, those with exactly that address or login, those
// with it in their name or address, then those with it in their user, tags, notes or folders. The target is
// the one host of the first kind found, but none of the last kind; user@host of no saved host is one itself.
func (a *App) homeFound(q string) (rows []homeRow, target string) {
	direct, e := model.QuickConnect(q)
	login := strings.Contains(q, "@") && e == nil
	words := strings.Fields(strings.ToLower(q))
	var ranks [4][]homeRow
	for _, cc := range a.hosts.recentHosts(a, len(a.Data.Connections)) {
		rank := 3
		switch {
		case strings.EqualFold(cc.Name, q):
			rank = 0
		case strings.EqualFold(cc.Host, q), login && strings.EqualFold(cc.Host, direct.Host) && cc.Port == direct.Port && a.resolved(cc).User == direct.User:
			rank = 1
		case hasAll(cc.Name+"\n"+cc.Host, words):
			rank = 2
		case !hasAll(a.hostText(cc), words):
			continue
		}
		ranks[rank] = append(ranks[rank], homeRow{key: cc.ID, id: cc.ID})
	}
	for i, r := range ranks {
		if i == 2 && login { // a saved host of that name or login has its key and proxy, so it goes first
			if len(rows) == 0 {
				target = "@"
			}
			rows = append(rows, homeRow{key: "@", direct: direct})
		}
		if len(rows) == 0 && len(r) == 1 && i < 3 {
			target = r[0].key
		}
		rows = append(rows, r...)
	}
	return rows, target
}

func (a *App) hostText(cc model.Connection) string {
	return cc.Name + "\n" + a.login(cc) + "\n" + cc.Notes + "\n" + strings.Join(cc.Tags, "\n") + "\n" + a.folderPath(cc.FolderID)
}

func hasAll(s string, words []string) bool {
	s = strings.ToLower(s)
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(s, w) })
}

// homeSync drops the choice of another text, and chooses the target of this one.
func (a *App) homeSync(q string) (title string, rows []homeRow) {
	w := &a.welcome
	title, rows, target := a.homeRows(q)
	if q != w.previous {
		w.previous, w.pick = q, target
		w.list.ScrollTo(0, ui.Start)
	}
	if !slices.ContainsFunc(rows, func(r homeRow) bool { return r.key == w.pick }) {
		w.pick = ""
	}
	return title, rows
}

// homeKey is a key pressed in the field: the arrows move the tint, Enter acts on the tinted row.
func (a *App) homeKey(k ui.TextKey) bool {
	w := &a.welcome
	q := k.Text()
	_, rows := a.homeSync(q)
	at := slices.IndexFunc(rows, func(r homeRow) bool { return r.key == w.pick })
	if w.pick == "" {
		at = -1
	}
	switch k.Key {
	case ui.KeyDown, ui.KeyUp:
		a.homeMove(rows, at, k.Key == ui.KeyUp)
	case ui.KeyRight, ui.KeyLeft: // the caret's, in a text
		if q != "" || at < 0 {
			return false
		}
		by := 1
		if k.Key == ui.KeyLeft {
			by = -1
		}
		for i := at + by; i >= 0 && i < len(rows); i += by {
			if !rows[i].heading() {
				a.homePick(rows, i)
				break
			}
		}
	case ui.KeyEnter:
		if w.held { // held down, it would go on to connect to the match it only chose
			return true
		}
		mods := k.Mods
		a.later(func() { a.homeEnter(q, mods) })
	case ui.KeyEscape:
		if q == "" && w.pick == "" {
			return false
		}
		w.pick = ""
		k.SetText("")
	default:
		return false
	}
	return true
}

// homeLines puts the rows in the lines of the page: a heading alone, up to cols cards side by side.
func homeLines(rows []homeRow, cols int) (lines [][]int) {
	for i, r := range rows {
		n := len(lines) - 1
		if i == 0 || r.heading() || rows[i-1].heading() || len(lines[n]) >= max(cols, 1) {
			lines = append(lines, []int{i})
		} else {
			lines[n] = append(lines[n], i)
		}
	}
	return lines
}

// homePick tints row i and scrolls to its line.
func (a *App) homePick(rows []homeRow, i int) {
	w := &a.welcome
	w.pick = rows[i].key
	w.list.ScrollIntoView(slices.IndexFunc(homeLines(rows, w.cols), func(l []int) bool { return slices.Contains(l, i) }))
}

// homeMove moves the tint from row at to the line below or above, from none (-1) to the first card, and off
// the first line to none.
func (a *App) homeMove(rows []homeRow, at int, up bool) {
	w := &a.welcome
	lines := homeLines(rows, w.cols)
	line := slices.IndexFunc(lines, func(l []int) bool { return slices.Contains(l, at) })
	col, by := 0, 1
	if line >= 0 {
		col = slices.Index(lines[line], at)
	}
	if up {
		by = -1
	}
	for i := line + by; i < len(lines); i += by {
		if i < 0 {
			w.pick = ""
			w.list.ScrollTo(0, ui.Start)
			return
		}
		if !rows[lines[i][0]].heading() {
			a.homePick(rows, lines[i][min(col, len(lines[i])-1)])
			return
		}
	}
}

// homeEnter acts on the tinted row. Without one, several matches tint the first for a second Enter, and
// text no host has goes to the command palette, which also searches sessions, snippets and actions.
func (a *App) homeEnter(q string, mods ui.Modifiers) {
	w := &a.welcome
	_, rows := a.homeSync(q)
	if i := slices.IndexFunc(rows, func(r homeRow) bool { return !r.heading() && r.key == w.pick }); i >= 0 {
		a.homeRun(rows[i], mods)
		return
	}
	if q = strings.TrimSpace(q); q == "" {
		return
	}
	if len(rows) > 0 {
		a.homeMove(rows, -1, false)
		return
	}
	if strings.Contains(q, "@") {
		_, e := model.QuickConnect(q)
		a.fail(e)
		return
	}
	a.palette.show()
	a.palette.query = q
}

// homeRun connects to a row's host, with its files when ⌘ was held, as the palette does.
func (a *App) homeRun(r homeRow, mods ui.Modifiers) {
	w := &a.welcome
	cc, saved := a.host(r.id)
	if r.key == "@" {
		cc = r.direct
		a.toast("正在连接 " + a.login(cc) + "…") // an unsaved host has no 连接中 tab
	} else if !saved {
		return
	}
	w.quick, w.pick = "", ""
	a.connect(cc)
	if mods&ui.Cmd != 0 {
		a.showBench(benchFiles)
	}
}

// homeHint says what Enter does now.
func (a *App) homeHint(rows []homeRow) string {
	w := &a.welcome
	i := slices.IndexFunc(rows, func(r homeRow) bool { return !r.heading() && r.key == w.pick })
	switch {
	case i < 0 && strings.TrimSpace(w.quick) == "":
		return "点击连接，或用方向键选择后回车"
	case i < 0 && len(rows) == 0 && strings.Contains(w.quick, "@"):
		return "格式：user@host 或 user@host:端口"
	case i < 0 && len(rows) == 0:
		return "回车搜索会话、片段和操作"
	case i < 0:
		return fmt.Sprintf("%d 个匹配，回车选择第一个", len(rows))
	case rows[i].key == "@":
		return "回车连接 " + a.login(rows[i].direct)
	}
	cc, _ := a.host(rows[i].id)
	return "回车连接 " + cc.Name + "，" + shortcutLabel("回车") + " 连接并打开 SFTP"
}

// homeField is the title bar's search on the home page: a real input, so that typing, and an input method,
// work at once.
func (a *App) homeField(c *ui.Context) ui.Element {
	t, w := c.Theme(), &a.welcome
	// Its icon and edges are the field too, and no handle to drag the window by.
	box := ui.Row(c.Key("home-search")).KeepFocus().ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputKeyDown {
			w.held = ev.Repeat
		}
	}).Width(420).MinWidth(180).Shrink(1).Height(32).Padding(0, 10).Gap(8).Radius(t.Radius).AlignItems(ui.Center).Background(t.Surface).Border(1, t.Border)
	if box.Clicked() {
		w.field.Focus()
	}
	box.Children(func() {
		ui.Icon(c, appIcons["search"]).FontSize(IconSmall).TextColor(t.TextMuted)
		ask := "搜索主机，或输入 user@host"
		if len(a.hosts.tree.hosts) == 0 {
			ask = "输入 user@host 直接连接"
		}
		w.input = ui.TextInputBase(c, &w.quick).Label("快速连接").Placeholder(ask).Grow(1).MinWidth(0).FontSize(FontBody).Bind(&w.field).OnTextKey(a.homeKey)
		if w.grab {
			w.input.Focus()
		}
		if w.input.Focused() {
			box.Border(1, t.Accent).Background(t.Surface)
		}
		ui.Text(c, appShortcutLabel("K")).FontSize(FontCaption).TextColor(t.TextMuted).Padding(1, 5).Radius(RadiusSmall).Border(1, t.Border).Shrink(0)
	})
	return box
}

// homeKeyboard gives the home page's field the keyboard when the page appears, and when what had it is gone: a
// dialog, the palette, a tab, the activity column's button. Where Tab or a click took it, as to a toast or the
// route trace, it stays. A dialog still open keeps it, and after a password prompt that the platform withdrew
// the field waits for the user: the rest of the password would show in it.
func (a *App) homeKeyboard(c *ui.Context, root ui.Element) {
	w, d := &a.welcome, &a.dialogs
	within, home := root.FocusWithin(), a.atHome()
	if within || a.palette.open {
		d.withdrawn = false
	}
	covered := a.palette.open || d.shown || len(d.prompts) > 0
	if home && !w.home || w.covered && !covered || w.right != a.layout.rightOpen || w.within && !within && !w.tabbed {
		w.want = true
	}
	if a.monitor.trace.open && a.monitor.trace.drawer.FocusWithin(c) {
		w.want = false
	}
	w.home, w.covered, w.right, w.within = home, covered, a.layout.rightOpen, within
	w.grab = w.want && home && !d.withdrawn && !covered
	if w.grab || !home {
		w.want = false
	}
}

// homeInput sees the input in the main window, outside its dialogs, menus and drawers.
func (a *App) homeInput(ev ui.InputEvent) {
	switch ev.Kind {
	case ui.InputPointerDown:
		a.welcome.want, a.dialogs.withdrawn = true, false
	case ui.InputKeyDown:
		a.welcome.tabbed = ev.Key == ui.KeyTab
	}
}

// The home page's measures: the rail with the ways in, and the cards.
const (
	homePanel               = 200
	homeCard, homeGap       = 78, 14
	homeCardMin, homeAcross = 270, 4 // the narrowest card, and the most side by side
)

// homeColors are the home page's layers: the window's ground, and the cards on it.
func homeColors(t *ui.Theme) (ground, card ui.Color) { return t.Background, t.Surface }

// welcomeView is the home page beside its panel: the hosts last connected to, or those found, as cards.
func (a *App) welcomeView(c *ui.Context) {
	t := c.Theme()
	w := &a.welcome
	page := ui.Column(c).Fill().KeepFocus().ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputPointerDown {
			w.field.Focus()
		}
	})
	const left, right = 24, 18
	room := page.LayoutBounds().W - left - right
	if room < 0 { // not laid out yet
		c.Invalidate()
		room = 900
	}
	w.cols = min(max(int((room+homeGap)/(homeCardMin+homeGap)), 1), homeAcross)
	width := (room - homeGap*float32(w.cols-1)) / float32(w.cols)
	title, rows := a.homeSync(w.quick)
	lines := homeLines(rows, w.cols)
	page.Children(func() {
		if len(a.hosts.tree.hosts) == 0 && strings.TrimSpace(w.quick) == "" {
			ui.Scroll(c).Fill().Children(func() {
				ui.Row(c).FillWidth().Justify(ui.Center).Padding(72, 16, 16, 16).Children(func() { a.firstRun(c) })
			})
			return
		}
		ui.Row(c).FillWidth().Shrink(0).Height(68).Padding(0, right, 0, left).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(FontTitle).FontWeight(700).SingleLine().Grow(1).MinWidth(0)
			if ui.Button(c, "导入…").Shrink(0).Clicked() {
				a.openImport("")
			}
			if ui.PrimaryButton(c, "+ 新建主机").Shrink(0).Clicked() {
				a.newHostIn(model.LocalScope, "")
			}
		})
		if len(rows) == 0 {
			emptyState(c, "没有匹配的主机", "要连接未保存的主机，输入 user@host")
		} else {
			w.list.Key = func(i int) any { return rows[lines[i][0]].key }
			ui.List(c.Key("home"), &w.list, len(lines), func(i int) {
				if r := rows[lines[i][0]]; r.heading() {
					ui.Row(c).FillWidth().Height(38).Padding(4, 0, 0, 0).AlignItems(ui.Center).Children(func() {
						ui.Text(c, r.title).FontSize(FontBody).FontWeight(600).TextColor(t.TextMuted)
					})
					return
				}
				ui.Row(c).FillWidth().Height(homeCard + homeGap).Gap(homeGap).Children(func() {
					for _, at := range lines[i] {
						el := a.homeCardView(c.Key(rows[at].key), rows[at], width)
						if rows[at].key == w.pick && w.input != (ui.Element{}) {
							w.input.ActiveDescendant(el)
						}
					}
				})
			}).Grow(1).FillWidth().MinHeight(0).Padding(2, right, 8, left).Label("主机")
		}
		ui.Row(c).FillWidth().Height(34).Shrink(0).Padding(0, right, 4, left).AlignItems(ui.Center).Children(func() {
			muted(c, a.homeHint(rows)).SingleLine().Grow(1).MinWidth(0)
		})
	})
}

// homeRail is the column with the quick ways in: the same sidebar as the settings' and the manager's.
func (a *App) homeRail(c *ui.Context) {
	t := c.Theme()
	w := &a.welcome
	manager := func(page int) func() { return func() { a.openManagerPage(page) } }
	place := func(at string) func() {
		return func() {
			a.hosts.page = managerHosts
			a.goTo(at)
			a.openManager()
		}
	}
	// The rail only launches: it shows 最近连接 chosen, an entry acts when clicked (最近连接 too, which is
	// chosen already) or chosen with the keys, and a click leaves the keyboard in the title bar's field.
	runs := map[string]func(){}
	var run func()
	entry := func(icon, name string, n int, act func()) {
		item := ui.SidebarItem(c.Key("way-"+name), name, appIcons[icon], name)
		if n > 0 {
			item.Children(func() { ui.Badge(c, strconv.Itoa(n)) })
		}
		runs[name] = act
		if item.Clicked() {
			run = act
		}
	}
	at := "最近连接"
	ui.Column(c).Width(homePanel).Shrink(0).FillHeight().Padding(8).Background(a.pane(t)).BorderColor(t.Border).BorderWidth(0, 1, 0, 0).KeepFocus().Children(func() {
		rail := ui.Sidebar(c.Key("ways"), &at, func() {
			ui.SidebarSection(c, "快速入口", nil, func() {
				entry("history", "最近连接", 0, func() { w.quick = "" })
				entry("server", "全部主机", len(a.hosts.tree.hosts), place(""))
				entry("star", "收藏", a.countHosts(func(cc model.Connection) bool { return cc.Favorite }), place(favoriteFolder))
				entry("terminal", "本地终端", 0, func() { a.P.Local() })
			})
			ui.SidebarSection(c, "管理", nil, func() {
				entry("keys", "密钥", 0, manager(managerKeys))
				entry("proxies", "代理", 0, manager(managerProxies))
				entry("lock", "凭据", 0, manager(managerCredentials))
				entry("trash", "回收站", 0, manager(managerTrash))
			})
		}).Label("快速入口").Grow(1).FillWidth().Background(ui.Transparent) // the column's face, translucent over a picture
		if run == nil && rail.Changed() {
			run = runs[at]
		}
	})
	if run != nil {
		run()
	}
}

// chip is a small square tinted with color, with an icon in that color.
func chip(c *ui.Context, icon string, color ui.Color, size float32) {
	t := c.Theme()
	ui.Box(c).Size(size, size).Radius(t.Radius).Shrink(0).Center().Background(color.Alpha(.14).Over(t.Surface)).Children(func() {
		ui.Icon(c, appIcons[icon]).FontSize(size * .5).TextColor(color)
	})
}

// homeCardView is a host: its name, login and folder, beside a chip in the color of its tab. A click connects.
func (a *App) homeCardView(c *ui.Context, r homeRow, width float32) ui.Element {
	t := c.Theme()
	cc, saved := a.host(r.id)
	name, sub, where := cc.Name, "", ""
	color := t.TextMuted
	if saved {
		color = hostColor(cc)
		sub = a.login(cc)
		if cc.Port == 22 {
			sub = strings.TrimSuffix(sub, ":22")
		}
		if name == a.resolved(cc).User+"@"+cc.Host { // not the same twice
			sub = "端口 " + strconv.Itoa(cc.Port)
		}
		where = a.folderPath(cc.FolderID)
		if sp, ok := a.space(cc.ScopeID()); ok {
			where = strings.TrimSuffix(spaceName(sp)+" / "+where, " / ")
		}
	} else {
		name, sub = "连接 "+a.login(r.direct), "未保存的主机"
	}
	_, card := homeColors(t)
	b := cardButton(c, name).TabStop(false).Width(width).Shrink(0).Height(homeCard).Padding(0, 14).Gap(12).AlignItems(ui.Center).Justify(ui.Start)
	switch {
	case r.key == a.welcome.pick:
		b.Background(t.SurfacePressed).Border(1, t.Accent)
	case b.Hovered():
		b.Background(card).Border(1, t.Accent.Alpha(.5))
	default:
		b.Background(card).Border(1, t.Border)
	}
	if saved {
		tip := cc.Name + "\n" + a.login(cc) // whole, where the card has to cut them
		if where != "" {
			tip += "\n" + where
		}
		if a.hosts.failed[cc.ID] {
			tip += "\n连接失败"
		}
		b.Tooltip(tip)
	}
	b.Children(func() {
		chip(c, "server", color, 42)
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(1).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, name).FontSize(FontStrong).FontWeight(600).SingleLine().MinWidth(0)
				if cc.Favorite {
					ui.Text(c, "★").FontSize(FontCaption).TextColor(t.Warning).Shrink(0)
				}
				if saved && a.missingKey(cc) {
					fill, _, _, ink := dangerFace(t)
					ui.Text(c, "!").Label("缺少密钥").Bold().FontSize(FontCaption).TextColor(ink).Background(fill).Padding(0, 6).Radius(RadiusFull).Shrink(0).Tooltip("缺少密钥")
				}
				if color, ok := a.hostStatus(c, cc.ID); saved && ok {
					dot(c, color)
				}
			})
			ui.Text(c, sub).FontSize(FontSmall).TextColor(t.TextMuted).SingleLine().MinWidth(0)
			if where != "" {
				ui.Text(c, where).FontSize(FontCaption).TextColor(t.TextMuted).SingleLine().MinWidth(0)
			}
		})
	})
	if saved {
		b.ContextMenu(func(m *ui.Menu) { a.hostMenuItems(m, cc) })
	}
	// The second click of a double click finds another card in the place of the first.
	if b.Clicked() && time.Since(a.welcome.clicked) > doubleClickTime {
		mods := b.ClickModifiers()
		a.welcome.clicked = time.Now()
		a.later(func() { a.homeRun(r, mods) })
	}
	return b
}

// firstRun is the ways in while no host is saved, in the place of the list.
func (a *App) firstRun(c *ui.Context) {
	t := c.Theme()
	_, card := homeColors(t)
	ui.Column(c).Width(480).Children(func() {
		ui.Text(c, "还没有主机").FontSize(FontTitle).FontWeight(700).Padding(0, 14)
		ui.Text(c, "在上方输入 user@host 按回车，可以直接连接，不必先保存。").TextColor(t.TextMuted).Padding(6, 14, 16, 14)
		ui.Column(c).FillWidth().Radius(PanelRadius).Clip().Background(card).Border(1, t.Border).Children(func() {
			guide(c, "plus", "新建主机", "保存地址和登录方式，以后点一下就能连接", func() { a.newHostIn(model.LocalScope, "") })
			guide(c, "download", "导入 NextShell 1.x / FinalShell 主机", "选择 1.x 的导出文件，或 FinalShell 的配置目录", func() { a.openImport("") })
			guide(c, "terminal", "打开本地终端", "不连接主机，使用本地 Shell", func() { a.P.Local() })
		})
	})
}

func guide(c *ui.Context, icon, title, sub string, run func()) {
	t := c.Theme()
	b := flatButton(c.Key(title), title).FillWidth().Height(60).Padding(0, 14).Gap(12).AlignItems(ui.Center).Justify(ui.Start)
	b.Children(func() {
		chip(c, icon, t.Accent, 34)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontWeight(600).SingleLine()
			muted(c, sub).SingleLine()
		})
	})
	if b.Clicked() {
		run()
	}
}
