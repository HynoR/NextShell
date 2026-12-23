package appui

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

var authNames = map[string]string{"password": "密码", "key": "密钥", "agent": "SSH Agent", "keyboard": "键盘交互"}

// ManagerView builds the connection manager window: on the left the places hosts are in and what they
// share (keys, proxies, credentials, trusted host keys, the recycle bin), beside it the chosen one. A connection it starts opens in the main window, which comes forward.
func (a *App) ManagerView(c *ui.Context) {
	a.view = managerWindow
	defer func() { a.view = mainWindow }()
	a.theme(c)
	a.wakeManager = c.Services().Invalidate
	t := c.Theme()
	h := &a.hosts
	root := ui.Column(c).Fill().Background(a.page(t))
	if dropped := root.DroppedFiles(); len(dropped) > 0 {
		a.importDropped(dropped)
	}
	if root.FileDragOver() {
		root.Border(2, t.Accent)
	}
	root.Children(func() {
		// One strip at the top, under the window controls: the page's toolbar is the window's title strip.
		kit.WindowBar(c, a.frame(t)).Children(func() {
			switch h.page {
			case managerKeys:
				a.keysToolbar(c)
			case managerProxies:
				a.proxiesToolbar(c)
			case managerCredentials:
				a.credentialsToolbar(c)
			case managerHostKeys:
				a.hostKeysToolbar(c)
			case managerTrash:
				a.trashToolbar(c)
			default:
				a.hostToolbar(c)
			}
		})
		ui.Row(c).Grow(1).FillWidth().MinHeight(0).AlignItems(ui.Stretch).Children(func() {
			a.managerRail(c)
			page := ui.Column(c).Grow(1).MinWidth(0).FillHeight()
			page.Children(func() {
				switch h.page {
				case managerKeys:
					a.keysPage(c)
				case managerProxies:
					a.proxiesPage(c)
				case managerCredentials:
					a.credentialsPage(c)
				case managerHostKeys:
					a.hostKeysPage(c)
				case managerTrash:
					a.trashPage(c)
				default:
					a.hostsPage(c, page)
				}
			})
		})
	})
	a.folderDialog(c)
	a.batchDialog(c)
	a.recordDialogs(c)
	a.confirmView(c, managerWindow)
	a.detailView(c, managerWindow)
	a.runActions(c)
	a.flushToasts(c, managerWindow)
	a.wake()
}

// openManagerPage opens the manager on one of its pages.
func (a *App) openManagerPage(page int) {
	a.hosts.page = page
	a.hosts.keys.failedAt = time.Time{} // opening the page tries at once to read the keys that failed
	a.openManager()
}

// importDropped previews the first connection file dropped on the manager.
func (a *App) importDropped(paths []string) {
	for _, p := range paths {
		if strings.EqualFold(filepath.Ext(p), ".json") {
			a.openImport(p)
			return
		}
	}
	a.toast("只能导入 .json 导出文件")
}

// The manager's columns: the places, the tree and, while something is chosen, its card or the host form.
const (
	cardWidth, formWidth = 310, 440
	treeRowHeight        = kit.ListRowH
	// ManagerMinWidth is the narrowest manager window: with the form open the tree keeps room for names.
	ManagerMinWidth = 880
	// From these widths on the tree has room for the address, and the user, of each host beside its name.
	addressFrom, userFrom = 430, 640
	userColumn            = 110
)

// addressWidth is the address column's in a tree width wide: the names come first, and a wide tree shows
// long addresses whole.
func addressWidth(width float32) float32 { return min(max(width*.28, 150), 280) }

// nameRoom is the widest name of a host in a row width wide that also shows its folder: all that the mark,
// the address, the user and up to three signs leave.
func nameRoom(width float32) float32 {
	room := width - 110
	if width >= addressFrom {
		room -= addressWidth(width) + 6
	}
	if width >= userFrom {
		room -= userColumn + 6
	}
	return room - max(width-460-addressWidth(width)-userColumn, 0)
}

// managerRail is the left column: every place and page of the manager, always in sight.
func (a *App) managerRail(c *ui.Context) {
	h := &a.hosts
	t := c.Theme()
	kit.SideColumn(c, kit.SideWidth, a.frame(t)).Padding(0).Children(func() {
		at := h.folder
		if h.page != managerHosts {
			at = pagePrefix + strconv.Itoa(h.page)
		}
		place := func(id, icon, name string, n int, node treeNode) ui.Element {
			item := ui.SidebarItem(c.Key("at-"+id), id, kit.Icons[icon], name)
			item.Children(func() { ui.Badge(c, strconv.Itoa(n)) })
			if node != (treeNode{}) && a.dropTarget(item, node) {
				item.Background(t.Accent.Alpha(.25))
			}
			return item
		}
		local := treeNode{scopeNode, model.LocalScope}
		label, _ := a.syncLabel()
		signedOut := label == ""
		rail := ui.Sidebar(c.Key("rail"), &at, func() {
			ui.SidebarItem(c, recentFolder, kit.Icons["history"], "最近连接")
			place(favoriteFolder, "star", "收藏", a.countHosts(func(cc model.Connection) bool { return cc.Favorite }), treeNode{})
			ui.SidebarSection(c, "位置", nil, func() {
				all := treeNode{}
				if len(a.Data.Spaces) == 0 {
					all = local
				}
				place("", "server", "全部主机", len(h.tree.hosts), all)
				if len(a.Data.Spaces) > 0 {
					place(localFolder, "computer", "本机", h.tree.count[local], local)
				}
				for _, sp := range a.Data.Spaces {
					n := treeNode{scopeNode, sp.ID}
					item := place(spaceRoot+sp.ID, spaceIcon(sp), spaceName(sp), h.tree.count[n], n)
					if sp.Writable {
						a.spaceMenu(item, sp)
					} else {
						item.Children(func() { kit.ReadOnlyTag(c) })
					}
				}
				if signedOut {
					ui.SidebarItem(c, syncLocation, kit.Icons["cloud"], "登录以同步…")
				}
			})
			ui.SidebarSection(c, "管理", nil, func() {
				for _, p := range []struct {
					page       int
					icon, name string
				}{{managerKeys, "keys", "密钥"}, {managerProxies, "proxies", "代理"}, {managerCredentials, "lock", "凭据"}, {managerHostKeys, "trusted", "主机密钥"}, {managerTrash, "trash", "回收站"}} {
					ui.SidebarItem(c, pagePrefix+strconv.Itoa(p.page), kit.Icons[p.icon], p.name)
				}
			})
		}).Label("位置").Grow(1).FillWidth().Background(a.frame(t))
		if rail.Changed() {
			a.goTo(at)
		}
		ui.Column(c).FillWidth().Padding(6, 8).Gap(2).BorderColor(t.Border).BorderWidth(1, 0, 0, 0).Children(func() {
			a.syncButton(c)
			if kit.Ghost(c, "本地终端", "terminal").FillWidth().Justify(ui.Start).Clicked() {
				a.P.Local()
				a.raiseMain()
			}
		})
	})
}

// syncButton shows the state of the sync: a click syncs now, or where that does not help opens the settings
// that say what is wrong.
func (a *App) syncButton(c *ui.Context) {
	label, bad := a.syncLabel()
	if label == "" {
		return
	}
	if label == syncRunning {
		c.After(time.Second) // a sync that changed nothing ends without a word
	}
	tip := "点击立即同步"
	if bad {
		tip = "点击打开云同步设置"
	}
	if a.sync.detail != "" {
		tip = a.sync.detail + "\n" + tip
	}
	b := kit.Ghost(c, label, "cloud").FillWidth().Justify(ui.Start).Tooltip(tip)
	if bad {
		b.TextColor(syncTone(c.Theme(), label))
	}
	if !b.Clicked() {
		return
	}
	if bad {
		a.openSettings("云同步")
		return
	}
	a.P.SyncNow()
	a.sync.label, a.sync.at = syncRunning, time.Now() // the click shows at once
	c.Invalidate()
}

// goTo shows the place or page at of the left column.
func (a *App) goTo(at string) {
	h := &a.hosts
	if at == syncLocation {
		a.openSettings("云同步")
		return
	}
	if page, ok := strings.CutPrefix(at, pagePrefix); ok {
		h.page, _ = strconv.Atoi(page)
		h.keys.failedAt = time.Time{} // as openManagerPage
		return
	}
	h.page = managerHosts
	if h.folder == at && !h.searching() {
		return
	}
	h.folder, h.filter = at, ""
	h.outline.List.ScrollTo(0, ui.Start)
	if !h.editor.open {
		a.unpick()
	}
}

// hostsPage is the toolbar, the tree of the chosen place, and the card or form of what is chosen in it.
func (a *App) hostsPage(c *ui.Context, page ui.Element) {
	h := &a.hosts
	width := page.LayoutBounds().W
	if width == 0 { // not laid out yet
		c.Invalidate()
		width = 10000
	}
	side := a.sideWidth(c)
	ui.Row(c).Grow(1).FillWidth().MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		body := ui.Column(c).Grow(1).MinWidth(0).FillHeight().Background(a.content(c.Theme()))
		body.Children(func() { a.hostTreeView(c, width-side) })
		if side > 0 {
			a.hostSide(c, side)
		}
	})
	// A first click that opens the column over the spot clicked would put it between that click and the
	// second of a double click: there it waits until no second can come.
	if x, _, ok := page.PointerPosition(); side == 0 && h.justChose && ok && x > width-cardWidth {
		h.sideAfter = time.Now().Add(doubleClickTime)
		c.After(doubleClickTime)
	}
	h.justChose = false
}

// doubleClickTime is the longest the systems wait for the second click, by default.
const doubleClickTime = 500 * time.Millisecond

// sideWidth is the right column's width now, 0 while it is closed.
func (a *App) sideWidth(c *ui.Context) float32 {
	h := &a.hosts
	switch {
	case h.editor.open:
		return formWidth
	}
	if _, ok := a.shownNode(); !ok {
		return 0 // nothing chosen, or a search or a closed folder hides it
	}
	if wait := time.Until(h.sideAfter); wait > 0 {
		c.After(wait)
		return 0
	}
	return cardWidth
}

// homeNode is the folder or scope at the top of what the tree shows, if it is one.
func (a *App) homeNode() (treeNode, bool) {
	h := &a.hosts
	if id, ok := cutSpace(h.folder); ok {
		return treeNode{scopeNode, id}, true
	}
	return treeNode{scopeNode, model.LocalScope}, h.folder == localFolder || len(h.tree.scopes) == 1
}

// hostToolbar holds what works without choosing a host first, in the window's title strip.
func (a *App) hostToolbar(c *ui.Context) {
	h := &a.hosts
	scope, folder := a.target()
	ro := a.readOnly(scope)
	if kit.PrimaryButton(c, "+ 新建主机", ro).Shrink(0).Clicked() {
		a.newHostIn(scope, folder)
	}
	if ui.Button(c, "新建文件夹").Shrink(0).Disabled(ro).Clicked() {
		a.editFolder(model.Folder{ParentID: folder, Meta: model.Meta{Scope: scope}})
	}
	kit.SearchKeys(c, ui.SearchField(c, &h.filter).Label("搜索主机").Placeholder("搜索名称 / 地址 / 用户名 / 标签").Width(380).MinWidth(120).Shrink(1))
	// The strip is the window's only drag handle: blank room is kept here, and the field gives way first.
	ui.Spacer(c).Grow(1).Basis(0).MinWidth(120).FillHeight()
	if ui.Button(c, "导入…").Shrink(0).Clicked() {
		a.openImport("")
	}
	if ui.Button(c, "导出…").Label("导出全部主机…").Shrink(0).Clicked() {
		a.openExport(nil)
	}
}

// hostSide is the right column: the card of what is chosen, or the form, whose buttons stay below the
// scrolling fields so a long form never hides them.
func (a *App) hostSide(c *ui.Context, width float32) {
	t := c.Theme()
	e := &a.hosts.editor
	var footer func()
	if e.open {
		footer = func() { a.hostFooter(c) }
	}
	side := kit.DetailPane(c, "host-side", width, a.content(t), func() {
		if e.open {
			a.hostForm(c)
		} else {
			a.nodeCard(c)
		}
	}, footer)
	if e.open && side.Shortcut(0, ui.KeyEscape) {
		a.cancelHostEdit()
	}
}

// hostTreeView is the middle column, width wide: what can be done with the choice, then the tree.
func (a *App) hostTreeView(c *ui.Context, width float32) {
	h := &a.hosts
	a.keepOpen()
	a.search()
	roots := a.treeRoots()
	if h.searching() {
		roots = slices.DeleteFunc(slices.Clone(roots), func(n treeNode) bool { return !h.shown[n] })
	}
	a.localBanner(c)
	if len(roots) == 0 {
		empty := ui.Column(c).Grow(1).FillWidth()
		empty.Children(func() {
			switch {
			case h.searching():
				kit.EmptyState(c, "没有匹配的主机", "试试其他关键词")
			case h.folder == recentFolder:
				kit.EmptyState(c, "还没有连接过主机", "连接过的主机会显示在这里")
			case h.folder == favoriteFolder:
				kit.EmptyState(c, "还没有收藏", "右键点击主机，选择「收藏」")
			case strings.HasPrefix(h.folder, spaceRoot):
				a.emptySpace(c)
			default:
				kit.EmptyState(c, "暂无主机", "新建主机，或把 .json 导出文件拖到这里")
			}
		})
		if n, ok := a.homeNode(); ok && !h.flat() && a.dropTarget(empty, n) {
			empty.Background(c.Theme().Accent.Alpha(.08))
		}
		a.treeFooter(c, width)
		return
	}
	if picked := a.pickedNodes(); len(picked) > 0 {
		a.choiceBar(c, picked, width)
	} else {
		a.treeHeader(c, width)
	}
	rows := h.rows()
	rows.Prefix = func(r ui.OutlineRow) { h.row = r } // the row builds its own indentation and arrow
	rows.List.Label = func(i int) string { return a.nodeName(rows.Item(i)) }
	rows.List.Selected = &h.chosen
	rows.List.Selection = &h.picked
	rows.List.DragRows = a.dragRows
	key := "tree-" + h.folder
	if h.searching() {
		key = "found"
	}
	over := false
	var tree ui.Element
	frame := ui.Column(c).Grow(1).FillWidth().MinHeight(0)
	frame.Children(func() {
		tree = ui.Outline(c.Key(key), rows, roots, a.treeKids, func(n treeNode) { over = a.treeRow(c, n, width) || over }).Padding(4, 6).Grow(1).FillWidth().Label("主机")
		over = a.folderStrip(c, rows) || over
	})
	// The room below the rows is the place itself, as are the hosts at its top.
	if n, ok := a.homeNode(); ok && !h.flat() && (a.dropTarget(frame, n) || over && h.dropInto == n) {
		frame.Background(c.Theme().Accent.Alpha(.08))
	}
	a.treeFooter(c, width)
	if !over && h.dropInto != (treeNode{}) {
		h.dropInto = treeNode{}
		c.Invalidate()
	}
	at := func() (treeNode, bool) {
		if h.chosen < 0 || h.chosen >= rows.Rows() {
			return treeNode{}, false
		}
		return rows.Item(h.chosen), true
	}
	switch n, ok := at(); {
	case h.reveal != (treeNode{}):
		a.pickOnly(h.reveal)
		if h.chosen >= 0 {
			rows.List.ScrollIntoView(h.chosen)
		}
		h.reveal = treeNode{}
		c.Invalidate()
	case tree.Changed() && ok:
		h.cursor = n
		if h.editor.open && n != h.selected && h.folds[n] && !rows.Open.Has(n) && h.tree.under(h.selected, n) && !h.searching() {
			// The folder around the host being edited was closed: that is no other choice.
			h.picked.Clear()
			h.picked.Add(h.selected)
			h.chosen, h.cursor = -1, h.selected
			break
		}
		h.justChose = true
		if !h.picked.Has(n) { // taken out of the choice, or passed over with Ctrl and the arrows
			n, _ = a.shownNode()
		}
		if n != h.selected {
			a.chooseNode(n)
		}
	case !ok || n != h.cursor:
		// Another list showed meanwhile (a search, another place), or a folder closed over the choice.
		i := -1
		for j := range rows.Rows() {
			if rows.Item(j) == h.cursor {
				i = j
			}
		}
		if i != h.chosen {
			h.chosen = i
			c.Invalidate()
		}
	}
	if n, ok := at(); ok && tree.Submitted() {
		switch {
		case n.kind == hostNode:
			a.connect(h.tree.hosts[n.id])
		case rows.Open.Has(n):
			rows.Open.Remove(n)
		default:
			rows.Open.Add(n)
		}
	}
	a.treeKeys(tree)
}

// treeKeys are the tree's keys, as the file list's and the records tables': Delete (⌘⌫) deletes what is
// picked, after asking or into the recycle bin as its menu would; F2 edits the host or renames the folder.
func (a *App) treeKeys(tree ui.Element) {
	h := &a.hosts
	picked := a.pickedNodes()
	if len(picked) == 0 {
		return
	}
	if _, one, ro := a.scopeOf(picked); ro || !one && slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind != hostNode }) {
		return
	}
	switch {
	case tree.Shortcut(0, ui.KeyDelete), tree.Shortcut(ui.Cmd, ui.KeyBackspace):
		if !slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind == scopeNode }) {
			a.later(func() { a.deleteNodes(picked) })
		}
	case tree.Shortcut(0, ui.KeyF2) && len(picked) == 1:
		switch n := picked[0]; n.kind {
		case hostNode:
			a.later(func() { a.editHost(h.tree.hosts[n.id]) })
		case folderNode:
			a.later(func() { a.editFolder(h.tree.names[n.id]) })
		}
	}
}

// localBanner says above 本机's hosts that they do not sync, and offers to move them, until the user has it
// not shown again.
func (a *App) localBanner(c *ui.Context) {
	h := &a.hosts
	n := h.tree.count[treeNode{scopeNode, model.LocalScope}]
	if h.folder != localFolder || h.searching() || n == 0 {
		return
	}
	if _, ok := a.personalSpace(); !ok {
		return
	}
	if label, _ := a.syncLabel(); label == "" || label == syncLost {
		return
	}
	if !h.bannerRead {
		h.bannerRead, h.bannerOff = true, a.P.UIState("localBanner") == "off"
	}
	if h.bannerOff {
		return
	}
	text := fmt.Sprintf("这 %d 个主机只在这台设备上，不会同步", n)
	kit.EdgeBanner(c.Key("local-banner"), kit.ToneInfo, text, kit.EdgeBelow, func() {
		if ui.Button(c, "全部移到个人空间…").Shrink(0).Clicked() {
			a.moveAllToPersonal()
		}
		if kit.IconButton(c, "不再提示", "close").Clicked() {
			h.bannerOff = true
			a.report(a.P.SaveUIState("localBanner", "off"), "")
		}
	})
}

// emptySpace says what the chosen space is for while it has nothing.
func (a *App) emptySpace(c *ui.Context) {
	id, _ := cutSpace(a.hosts.folder)
	sp, _ := a.space(id)
	local := a.hosts.tree.count[treeNode{scopeNode, model.LocalScope}]
	switch {
	case sp.Personal && sp.Writable:
		var move func()
		sub := "这里的主机会同步到你登录了同一账号的其他设备"
		if local > 0 {
			sub += "。也可以把「本机」的主机拖到左侧的「个人空间」"
			move = func() {
				if ui.PrimaryButton(c, fmt.Sprintf("移入本机的 %d 个主机…", local)).Clicked() {
					a.moveAllToPersonal()
				}
			}
		}
		kit.EmptyStateWith(c, "lock", "个人空间还是空的", sub, move)
	case sp.Writable:
		kit.EmptyState(c, "这个空间还没有主机", "新建主机，或从「本机」拖到左侧的「"+spaceName(sp)+"」。能看到这个空间的人都能连接")
	default:
		kit.EmptyState(c, "这个空间还没有主机", "管理员添加的主机会显示在这里")
	}
}

// folderStrip names the folder of the rows at the top while its own row is scrolled away, and reports
// whether rows dragged are over it. A click goes to that row; a drop goes into the folder.
func (a *App) folderStrip(c *ui.Context, rows *ui.OutlineState[treeNode]) bool {
	h := &a.hosts
	t := c.Theme()
	first, last := rows.List.Visible()
	if h.flat() || first <= 0 || last < first || first >= rows.Rows() || h.chosen == first { // never over the chosen row
		return false
	}
	up, at := treeNode{}, -1
	for i := first - 1; i >= 0; i-- {
		if rows.Depth(i) < rows.Depth(first) {
			up, at = rows.Item(i), i
			break
		}
	}
	if at < 0 {
		return false
	}
	name := a.nodeName(up)
	if up.kind == folderNode {
		name = a.folderPath(up.id)
	}
	b := kit.PlainButton(c.Key("strip"), "回到文件夹 "+name).Tooltip("回到「"+a.nodeName(up)+"」").Absolute().Left(0).Right(0).Top(0).Height(kit.ListRowH).Padding(0, 16, 0, 12).Gap(6).AlignItems(ui.Center).Justify(ui.Start).Background(a.content(t)).BorderColor(t.Border).BorderWidth(0, 0, 1, 0)
	over := a.dropTarget(b, up)
	if over {
		b.Background(t.SurfaceHover).BorderColor(t.Accent)
	}
	b.Children(func() {
		ui.Icon(c, kit.Icons["folder"]).FontSize(kit.IconSmall).TextColor(kit.AccentInk(t)).Shrink(0)
		ui.Text(c, name).FontSize(kit.FontSmall).FontWeight(600).SingleLine().MinWidth(0)
	})
	if b.Clicked() {
		rows.List.ScrollTo(at, ui.Start)
	}
	return over
}

// treeFooter is the quiet line under the tree: how to choose, and what the hosts lack.
func (a *App) treeFooter(c *ui.Context, width float32) {
	t := c.Theme()
	missing := a.hostsUsing(func(cc model.Connection) bool { return a.missingKey(cc) && !a.readOnly(cc.ScopeID()) })
	ui.Row(c).FillWidth().Height(30).Shrink(0).Padding(0, 8, 0, 12).Gap(6).AlignItems(ui.Center).BorderColor(t.Border).BorderWidth(1, 0, 0, 0).Children(func() {
		hint := len(missing) == 0 || width >= 720
		if hint {
			kit.Muted(c, "点击查看详情，双击连接。按住 "+modifierName()+" 或 Shift 可多选").SingleLine().MinWidth(0).Grow(1)
		}
		if len(missing) == 0 {
			return
		}
		// It counts every folder; its button fixes one space at a time, as a key serves only its own.
		kit.MissingKey(c, false, "")
		text := ui.Text(c, fmt.Sprintf("%d 个主机缺少密钥", len(missing))).FontSize(kit.FontSmall).TextColor(t.TextMuted).SingleLine()
		if hint {
			text.Shrink(0)
		} else {
			text.Grow(1).MinWidth(0)
		}
		if kit.Ghost(c, "选择密钥…", "").Shrink(0).Clicked() {
			title, scope := "缺少密钥的主机", missing[0].ScopeID()
			if commonScope(missing) == mixedScopes {
				title = a.scopeName(scope) + title
			}
			a.openBatch(title, hostIDs(slices.DeleteFunc(missing, func(cc model.Connection) bool { return cc.ScopeID() != scope })), "key")
		}
	})
}

// choiceBar says how much is chosen and what can be done with it, in place of the column titles and as
// tall: the first click must not move the rows under the second.
func (a *App) choiceBar(c *ui.Context, picked []treeNode, width float32) {
	h := &a.hosts
	t := c.Theme()
	kit.PanelHeader(c, a.content(t)).Gap(2).Children(func() {
		act := func(label, icon string) ui.Element {
			if width < 540 {
				return kit.IconButton(c, label, icon)
			}
			return kit.Ghost(c, label, icon).Shrink(0)
		}
		hosts := h.tree.hostIDs(picked)
		label := fmt.Sprintf("已选 %d", len(picked))
		ui.Text(c, label).Bold().NoWrap().Shrink(0)
		extra := ""
		if trashLabel(picked) != "移入回收站" {
			extra = fmt.Sprintf("共 %d 个主机", len(hosts)) // what a folder brings along
		}
		kit.Muted(c, extra).Padding(0, 0, 0, 4).SingleLine().Grow(1).MinWidth(0)
		scope, one, ro := a.scopeOf(picked)
		switch {
		case ro:
			from := a.notIn(model.LocalScope, hosts)
			if act("复制到本机", "download").Disabled(len(from) == 0).Clicked() {
				a.copyHosts(model.LocalScope, from)
			}
			if act("导出所选…", "upload").Disabled(len(hosts) == 0).Clicked() {
				a.openExport(hosts)
			}
		default:
			movable := one && !slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind == scopeNode })
			move := act("移动到…", "folder").Disabled(!movable)
			if movable {
				move.PopoverMenuButton(func(m *ui.Menu) { a.moveItems(m, picked, scope) }, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart})
			}
			if act("绑定认证…", "keys").Disabled(len(hosts) == 0).Clicked() {
				a.openBatch("所选", hosts, "")
			}
			if act("导出所选…", "upload").Disabled(len(hosts) == 0).Clicked() {
				a.openExport(hosts)
			}
			if act(trashLabel(picked), "trash").Disabled(!movable && slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind != hostNode })).Clicked() {
				a.deleteNodes(picked)
			}
		}
		if kit.IconButton(c, "取消选择", "close").Clicked() {
			a.confirmDiscard(func() { h.editor.open = false; a.unpick() })
		}
	})
}

// trashLabel names what deleting nodes does: hosts can come back, folders cannot.
func trashLabel(nodes []treeNode) string {
	if slices.ContainsFunc(nodes, func(n treeNode) bool { return n.kind != hostNode }) {
		return "删除…"
	}
	return "移入回收站"
}

// scopeOf is the scope of nodes, whether they share one, and whether any may only be read.
func (a *App) scopeOf(nodes []treeNode) (scope string, one, readOnly bool) {
	one = true
	for i, n := range nodes {
		s := a.hosts.tree.scope(n)
		readOnly = readOnly || a.readOnly(s)
		one = one && (i == 0 || s == scope)
		scope = s
	}
	return scope, one, readOnly
}

// moveItems offers where nodes, all of scope, can move to: the other places that can be written, as there are
// few, then the folders of their own.
func (a *App) moveItems(m *ui.Menu, nodes []treeNode, scope string) {
	others := []string{model.LocalScope}
	for _, sp := range a.Data.Spaces {
		if sp.Writable {
			others = append(others, sp.ID)
		}
	}
	others = slices.DeleteFunc(others, func(s string) bool { return s == scope })
	for _, s := range others {
		top := treeNode{scopeNode, s}
		if slices.ContainsFunc(a.hosts.tree.kids[top], func(n treeNode) bool { return n.kind == folderNode }) {
			m.Submenu(a.scopeName(s), func(m *ui.Menu) { a.folderItems(m, nodes, s) })
		} else if m.Item(a.scopeName(s)).ID("to " + s).Chosen() {
			a.later(func() { a.moveNodes(nodes, top) })
		}
	}
	if len(others) > 0 {
		m.Separator()
	}
	a.folderItems(m, nodes, scope)
}

// folderItems offers the folders of scope, and its top, to move nodes to.
func (a *App) folderItems(m *ui.Menu, nodes []treeNode, scope string) {
	t := &a.hosts.tree
	offer := func(name string, n treeNode) {
		here := !slices.ContainsFunc(nodes, func(k treeNode) bool { return t.parent[k] != n })
		inside := slices.ContainsFunc(nodes, func(k treeNode) bool { return t.under(n, k) })
		if m.Item(name).ID(string(n.kind) + n.id).Radio(here).Disabled(inside).Chosen() {
			a.later(func() { a.moveNodes(nodes, n) })
		}
	}
	top := treeNode{scopeNode, scope}
	offer("顶层", top)
	var walk func(up treeNode, path string)
	walk = func(up treeNode, path string) {
		for _, n := range t.kids[up] {
			if n.kind == folderNode {
				name := path + t.names[n.id].Name
				offer(name, n)
				walk(n, name+" / ")
			}
		}
	}
	walk(top, "")
}

// treeHeader names the columns, which sort the hosts in each folder, and opens or closes all folders.
func (a *App) treeHeader(c *ui.Context, width float32) {
	h := &a.hosts
	t := c.Theme()
	kit.PanelHeader(c, a.content(t)).Padding(0, 16, 0, 10).Children(func() {
		if h.flat() {
			kit.Muted(c, "名称").Grow(1)
		} else {
			rows := h.rows()
			open := false
			for i := range rows.Rows() {
				n := rows.Item(i)
				open = open || rows.Open.Has(n) && len(h.tree.kids[n]) > 0
			}
			label, icon := "全部展开", "chevron-right"
			if open {
				label, icon = "全部折叠", "chevron-down"
			}
			if kit.IconButton(c, label, icon).Size(20, 20).Clicked() {
				if open {
					rows.Open.Clear()
					if len(h.tree.scopes) == 1 { // it has no row to open it by
						rows.Open.Add(treeNode{scopeNode, model.LocalScope})
					}
				} else {
					for n := range h.tree.kids {
						rows.Open.Add(n)
					}
					for id := range h.tree.names {
						rows.Open.Add(treeNode{folderNode, id})
					}
				}
			}
			a.sortTitle(c, "名称", false).Grow(1)
		}
		if width >= addressFrom {
			if h.flat() {
				kit.Muted(c, "地址").Width(addressWidth(width)).Shrink(0)
			} else {
				a.sortTitle(c, "地址", true).Width(addressWidth(width)).Shrink(0)
			}
		}
		if width >= userFrom {
			kit.Muted(c, "用户").Width(userColumn).Shrink(0)
		}
		columnsEnd(c, width)
	})
}

// columnsEnd leaves what a wide tree has to spare at its right edge, so that each address stays near its name.
func columnsEnd(c *ui.Context, width float32) {
	if spare := width - 460 - addressWidth(width) - userColumn; spare > 0 {
		ui.Box(c).Width(spare).Shrink(0)
	}
}

// closedMarks shows on a closed folder what its hosts' own rows would: the most pressing state of their
// connections, and that some lack their key.
func (a *App) closedMarks(c *ui.Context, n treeNode) {
	t := c.Theme()
	missing, failed, connecting, connected := 0, 0, 0, 0
	for _, id := range a.hosts.tree.hostIDs([]treeNode{n}) {
		if a.missingKey(a.hosts.tree.hosts[id]) {
			missing++
		}
		switch color, _ := a.hostStatus(c, id); color {
		case t.Danger:
			failed++
		case t.Warning:
			connecting++
		case t.Success:
			connected++
		}
	}
	if missing > 0 {
		kit.MissingKey(c, a.hosts.picked.Has(n), fmt.Sprintf("%d 个主机缺少密钥", missing))
	}
	for _, s := range []struct {
		n     int
		color ui.Color
		name  string
	}{{failed, t.Danger, "连接失败"}, {connecting, t.Warning, "连接中"}, {connected, t.Success, "已连接"}} {
		if s.n > 0 {
			ui.Row(c).Label(fmt.Sprintf("%d 个%s", s.n, s.name)).Tooltip(fmt.Sprintf("%d 个%s", s.n, s.name)).Shrink(0).Children(func() { kit.Dot(c, s.color) })
			return
		}
	}
}

// portLights is a closed folder's hosts as the lights of a switch's ports, one each, from the address column
// on: lit for a connection, its failure or a missing key, else dark.
func (a *App) portLights(c *ui.Context, n treeNode, chosen bool, width float32) {
	t := c.Theme()
	room := addressWidth(width)
	if width >= userFrom {
		room += 6 + userColumn
	}
	idle := t.TextMuted.Alpha(.28)
	warn, bad := kit.MeterColors(t)
	if chosen {
		idle = t.AccentText.Alpha(.45)
	}
	var lights []ui.Color
	on, failed, missing := 0, 0, 0
	ids := a.hosts.tree.hostIDs([]treeNode{n})
	for _, id := range ids {
		light := idle
		color, _ := a.hostStatus(c, id)
		switch {
		case color == t.Danger:
			light, failed = bad, failed+1
		case color == t.Success || color == t.Warning:
			light, on = kit.StatusLight(t, color), on+1
		case a.missingKey(a.hosts.tree.hosts[id]):
			light, missing = warn, missing+1
		}
		lights = append(lights, light)
	}
	said := fmt.Sprintf("%d 个主机", len(ids))
	for _, v := range []struct {
		n    int
		name string
	}{{on, "已连接"}, {failed, "连接失败"}, {missing, "缺少密钥"}} {
		if v.n > 0 {
			said += fmt.Sprintf("，%d 个%s", v.n, v.name)
		}
	}
	const pitch = 6                                  // the same for every folder, so that the length tells how many
	if fit := int(room / pitch); len(lights) > fit { // the lit ones first: they are what matters
		slices.SortStableFunc(lights, func(x, y ui.Color) int { return cmp.Compare(btoi(x == idle), btoi(y == idle)) })
		lights = lights[:fit]
	}
	ui.Box(c).Width(room).Height(12).Shrink(0).Label(said).Tooltip(said).DrawOver(func(p *ui.Painter, r ui.Rect) {
		for i, color := range lights {
			p.Fill(ui.Rect{X: r.X + float32(i)*pitch, Y: r.Y, W: 4, H: r.H}, color, 1)
		}
	})
	columnsEnd(c, width)
}

func (a *App) sortTitle(c *ui.Context, title string, byAddress bool) ui.Element {
	h := &a.hosts
	on := h.sort.byAddress == byAddress
	b := kit.PlainButton(c, "按"+title+"排序").AlignItems(ui.Center).Justify(ui.Start).Gap(2).MinWidth(0)
	b.Children(func() {
		kit.Muted(c, title)
		if on {
			icon := "chevron-up"
			if h.sort.descending {
				icon = "chevron-down"
			}
			ui.Icon(c, kit.Icons[icon]).FontSize(kit.IconTiny).TextColor(c.Theme().TextMuted)
		}
	})
	if b.Clicked() {
		h.sort = hostSort{byAddress: byAddress, descending: on && !h.sort.descending}
		a.rebuildTree()
	}
	return b
}

// treeRow is a row of the tree, and reports whether rows dragged are over it. All of it drags and takes
// drops: on a host, they go to the folder around it, which lights up.
func (a *App) treeRow(c *ui.Context, n treeNode, width float32) bool {
	h := &a.hosts
	t := c.Theme()
	r := h.row
	chosen := h.picked.Has(n)
	faintInk := kit.MutedOnRow(t, chosen)
	row := ui.Row(c).Grow(1).MinWidth(0).Height(treeRowHeight).Padding(0, 10, 0, 4+min(16*float32(r.Depth), width*.35)).Gap(6).AlignItems(ui.Center).Radius(t.Radius)
	over := false
	if !h.flat() {
		into := a.into(n)
		if over = a.dropTarget(row, into); over && h.dropInto != into {
			h.dropInto = into
			c.Invalidate() // the folder's row is above, already built
		}
		if n.kind != hostNode {
			a.springOpen(c, n, over && !r.Open)
		}
		if h.dropInto == n {
			row.Background(t.Accent.Alpha(.25)).Border(1, t.Accent)
		}
	}
	row.ContextMenu(func(m *ui.Menu) { a.nodeMenu(m, n) })
	row.Children(func() {
		if !h.flat() {
			arrow := r.Arrow().Size(20, treeRowHeight).Center().Shrink(0)
			if r.Branch {
				icon := "chevron-right"
				if r.Open {
					icon = "chevron-down"
				}
				arrow.Children(func() { ui.Icon(c, kit.Icons[icon]).FontSize(kit.IconSmall).TextColor(faintInk) })
			}
		}
		if n.kind != hostNode {
			icon := "folder"
			if sp, ok := a.space(n.id); n.kind == scopeNode && ok {
				icon = spaceIcon(sp)
			} else if n.kind == scopeNode {
				icon = "computer"
			}
			ink := kit.AccentInk(t)
			if chosen {
				ink = t.AccentText
			}
			ui.Icon(c, kit.Icons[icon]).FontSize(kit.IconSide).TextColor(ink).Shrink(0)
			ui.Text(c, a.nodeName(n)).FontWeight(600).SingleLine().MinWidth(0)
			kit.Count(c, h.countIn(n), faintInk)
			if n.kind == scopeNode && a.readOnly(n.id) {
				kit.ReadOnlyTag(c).TextColor(faintInk)
			}
			if r.Branch && !r.Open && !h.searching() {
				if width >= addressFrom {
					ui.Box(c).Grow(1)
					a.portLights(c, n, chosen, width)
				} else {
					a.closedMarks(c, n)
				}
			}
			return
		}
		a.hostRow(c, row, h.tree.hosts[n.id], chosen, h.flat(), width)
	})
	return over
}

// hostRow fills a host's row: its color and name, what is wrong with it, its address and who it logs in as.
func (a *App) hostRow(c *ui.Context, row ui.Element, cc model.Connection, chosen, folder bool, width float32) {
	t := c.Theme()
	faintInk := kit.MutedOnRow(t, chosen)
	cr, viaCredential := a.credential(cc.CredentialID)
	tip := cc.Name + "\n" + a.login(cc) // whole, where the row has to cut them
	if viaCredential {
		tip += "\n用户名来自凭据「" + cr.Name + "」"
	}
	if a.missingKey(cc) {
		tip += "\n缺少密钥"
	}
	if a.hosts.failed[cc.ID] {
		tip += "\n连接失败"
	}
	row.Tooltip(tip)
	// As wide as a folder's icon, so that names line up. Only a color the user gave shows: one picked for
	// every host would be a hundred that say nothing.
	ui.Row(c).Size(16, 16).Shrink(0).Center().Children(func() {
		if cc.Color == "" {
			return
		}
		bar := kit.HostBar(c, hostColor(cc))
		if chosen {
			bar.Border(1, t.AccentText)
		}
	})
	where := ""
	if folder {
		where = a.folderPath(cc.FolderID)
		if sp, ok := a.space(cc.ScopeID()); ok {
			where = strings.TrimSuffix(spaceName(sp)+" / "+where, " / ")
		}
	}
	ui.Row(c).Grow(1).Basis(0).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
		name := ui.Text(c, cc.Name).SingleLine().MinWidth(0)
		if where != "" { // whole, and the folder takes what is left: sharing the squeeze would cut a name's number off
			name.Shrink(0).MaxWidth(nameRoom(width))
		}
		if cc.Favorite {
			ink := t.Warning
			if chosen {
				ink = t.AccentText
			}
			ui.Text(c, "★").FontSize(kit.FontCaption).TextColor(ink).Shrink(0)
		}
		if a.missingKey(cc) {
			kit.MissingKey(c, chosen, "")
		}
		if color, ok := a.hostStatus(c, cc.ID); ok {
			kit.Dot(c, color)
		}
		if where != "" {
			ui.Text(c, where).FontSize(kit.FontCaption).TextColor(faintInk).SingleLine().MinWidth(0).Shrink(50) // before the name does
		}
	})
	if width >= addressFrom {
		addr, port := cc.Host, ""
		if cc.Port != 22 {
			addr = cc.Address()
			i := strings.LastIndex(addr, ":")
			addr, port = addr[:i], addr[i:]
		}
		ui.Row(c).Width(addressWidth(width)).Shrink(0).Label(addr + port).Children(func() {
			ui.Text(c, addr).Font("monospace").FontSize(kit.FontSmall).TextColor(faintInk).SingleLine().MinWidth(0)
			if port != "" { // whole when the address is cut: hosts behind one name differ only in it
				ui.Text(c, port).Font("monospace").FontSize(kit.FontSmall).TextColor(faintInk).SingleLine().Shrink(0)
			}
		})
	}
	if width >= userFrom {
		ui.Row(c).Width(userColumn).Shrink(0).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Text(c, a.resolved(cc).User).FontSize(kit.FontSmall).TextColor(faintInk).SingleLine().MinWidth(0)
			if viaCredential {
				credentialTag(c, cr).TextColor(faintInk)
			}
		})
	}
	columnsEnd(c, width)
}

// nodeCard shows what is chosen in the tree: a host, a folder, or what is picked when that is several.
func (a *App) nodeCard(c *ui.Context) {
	h := &a.hosts
	if picked := a.pickedNodes(); len(picked) >= 2 {
		a.pickedCard(c, picked)
		return
	}
	n, _ := a.shownNode()
	if cc, ok := h.tree.hosts[n.id]; ok && n.kind == hostNode {
		a.hostCard(c, cc)
		return
	}
	a.folderCard(c, n)
}

// folderCard is a folder's or a scope's card: what it holds and what can be done there.
func (a *App) folderCard(c *ui.Context, n treeNode) {
	h := &a.hosts
	scope := h.tree.scope(n)
	ro := a.readOnly(scope)
	folder := ""
	if n.kind == folderNode {
		folder = n.id
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		kit.PageTitle(c, a.nodeName(n)).MinWidth(0)
		if ro {
			kit.ReadOnlyTag(c)
		}
	})
	subs := 0
	for _, k := range h.tree.kids[n] {
		if k.kind == folderNode {
			subs++
		}
	}
	about := fmt.Sprintf("%d 个主机", h.tree.count[n])
	if subs > 0 {
		about += fmt.Sprintf("，%d 个子文件夹", subs)
	}
	kit.Muted(c, about)
	if up := h.tree.parent[n]; up.kind == folderNode {
		kit.Muted(c, "位于 "+a.folderPath(up.id))
	}
	if ro {
		return
	}
	ui.Row(c).Wrap().Gap(8).Padding(8, 0, 0, 0).Children(func() {
		if ui.Button(c, "在此新建主机…").Clicked() {
			a.newHostIn(scope, folder)
		}
		if ui.Button(c, "新建子文件夹…").Clicked() {
			a.editFolder(model.Folder{ParentID: folder, Meta: model.Meta{Scope: scope}})
		}
		if n.kind == folderNode && ui.Button(c, "重命名…").Clicked() {
			a.editFolder(h.tree.names[n.id])
		}
	})
}

// hostCard is a host's card.
func (a *App) hostCard(c *ui.Context, cc model.Connection) {
	r := a.resolved(cc)
	ro := a.readOnly(cc.ScopeID())
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		kit.PageTitle(c, cc.Name).MinWidth(0)
		if ro {
			kit.ReadOnlyTag(c)
		}
	})
	login := authLabel(a, r.Auth, r.KeyID)
	cr, viaCredential := a.credential(cc.CredentialID)
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
		a.copyLogin(c, a.login(cc))
		if viaCredential {
			credentialTag(c, cr)
		}
	})
	ui.Row(c).Wrap().Gap(8).Padding(0, 0, 8, 0).Children(func() {
		if ui.PrimaryButton(c, "连接").Clicked() {
			a.connect(cc)
		}
		if !ro && ui.Button(c, "编辑…").Clicked() {
			a.editHost(cc)
		}
		if ro && ui.Button(c, "复制到本机").Clicked() {
			a.copyHosts(model.LocalScope, []string{cc.ID})
		}
		if !ro && a.missingKey(cc) && ui.Button(c, "选择密钥…").Clicked() {
			a.openBatch("「"+cc.Name+"」", []string{cc.ID}, "key")
		}
		kit.MoreMenu(c, "更多操作", func(m *ui.Menu) { a.hostMenuItems(m, cc) })
	})
	if viaCredential {
		login = "凭据「" + cr.Name + "」· " + login
	}
	space := ""
	if len(a.Data.Spaces) > 0 {
		space = a.scopeName(cc.ScopeID())
	}
	for _, kv := range [][2]string{
		{"认证", login},
		{"代理", a.proxyName(cc.ProxyID)},
		{"空间", space},
		{"文件夹", orDefault(a.folderPath(cc.FolderID), "顶层")},
		{"标签", strings.Join(cc.Tags, ", ")},
		{"备注", cc.Notes},
	} {
		if kv[1] == "" {
			continue
		}
		ui.Row(c).FillWidth().Gap(12).Children(func() {
			kit.Muted(c, kv[0]).Width(48)
			ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, kv[1]).FontSize(kit.FontBody).MinWidth(0)
				if kv[0] == "认证" && a.missingKey(cc) {
					kit.MissingKey(c, false, "")
				}
			})
		})
	}
}

// copyLogin is the card's login, copied with a click.
func (a *App) copyLogin(c *ui.Context, addr string) {
	t := c.Theme()
	b := kit.CopyButton(c, addr).Padding(2, 4).Margin(0, 0, 0, -4).Shrink(1).MinWidth(0)
	b.Children(func() {
		ui.Text(c, addr).Font("monospace").FontSize(kit.FontStrong).FontWeight(600).MinWidth(0) // a long address wraps, whole
		if a.hosts.copiedLogin == addr && time.Since(a.hosts.copied) < 1500*time.Millisecond {
			c.After(1500 * time.Millisecond)
			ui.Text(c, "已复制").FontSize(kit.FontCaption).TextColor(kit.AccentInk(t)).SingleLine().Shrink(0)
		}
	})
	if b.Clicked() {
		a.P.CopyText(addr)
		a.hosts.copied, a.hosts.copiedLogin = time.Now(), addr
	}
}

// pickedCard sums up what is picked for a batch: the names in one line, as the tree shows each.
func (a *App) pickedCard(c *ui.Context, picked []treeNode) {
	const shown = 8
	hosts := len(a.hosts.tree.hostIDs(picked))
	title := fmt.Sprintf("已选 %d 个主机", hosts)
	if slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind != hostNode }) {
		title = fmt.Sprintf("已选 %d 项，共 %d 个主机", len(picked), hosts)
	}
	kit.PageTitle(c, title)
	var names []string
	for _, n := range picked[:min(len(picked), shown)] {
		names = append(names, a.nodeName(n))
	}
	line := strings.Join(names, "、")
	if len(picked) > shown {
		line += fmt.Sprintf(" 等 %d 项", len(picked))
	}
	ui.Text(c, line).FontSize(kit.FontBody)
	kit.Muted(c, "批量操作在列表上方。按住 "+modifierName()+" 点击可取消选择")
}

// modifierName is the key that adds to a choice: ⌘ on macOS, Ctrl elsewhere.
func modifierName() string { return strings.TrimSuffix(shortcutLabel(""), "+") }
