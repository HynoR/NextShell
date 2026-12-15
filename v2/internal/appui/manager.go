package appui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

var authNames = map[string]string{"password": "密码", "key": "密钥", "agent": "SSH Agent", "keyboard": "键盘交互"}

// ManagerView builds the connection manager window: hosts in folders, and the keys, proxies and
// credentials they share. A connection it starts opens in the main window, which comes forward.
func (a *App) ManagerView(c *ui.Context) {
	a.view = managerWindow
	defer func() { a.view = mainWindow }()
	a.theme(c)
	a.wakeManager = c.Services().Invalidate
	t := c.Theme()
	h := &a.hosts
	root := ui.Column(c).Fill().Background(t.Background)
	if dropped := root.DroppedFiles(); len(dropped) > 0 {
		a.importDropped(dropped)
	}
	if root.FileDragOver() {
		root.Border(2, t.Accent)
	}
	root.Children(func() {
		ui.Row(c).FillWidth().Height(44).Padding(0, 12).AlignItems(ui.Center).Gap(12).BorderColor(t.Border).BorderWidth(0, 0, 1, 0).Children(func() {
			ui.Segmented(c, &h.page, "主机", "密钥", "代理", "凭据").Label("管理器页面")
		})
		switch h.page {
		case managerKeys:
			a.keysPage(c)
		case managerProxies:
			a.proxiesPage(c)
		case managerCredentials:
			a.credentialsPage(c)
		default:
			a.hostsPage(c)
		}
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

// The manager's columns: the folder tree, the tiles (a grid of cells with the padding around it) and the
// card or form of the chosen host.
const (
	folderWidth, sideWidth = 220, 440
	tileWidth, tilePad     = 190, 12
	// ManagerMinWidth is the narrowest manager window: the tiles column keeps room for a whole tile, so
	// nothing is cut off and the side column never has to shrink.
	ManagerMinWidth = 880
)

// hostsPage is the 1.x manager: the folder tree, the hosts of the chosen folder as tiles, and the
// chosen host's card or form.
func (a *App) hostsPage(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Grow(1).FillWidth().MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		ui.Column(c).Width(folderWidth).FillHeight().Background(t.Surface).BorderColor(t.Border).BorderWidth(0, 1, 0, 0).Children(func() { a.folderList(c) })
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() { a.hostTiles(c) })
		a.hostSide(c)
	})
}

// hostSide is the right column: the chosen host's card, or the form, whose buttons stay below the
// scrolling fields so a long form never hides them.
func (a *App) hostSide(c *ui.Context) {
	t := c.Theme()
	e := &a.hosts.editor
	side := ui.Column(c).Width(sideWidth).FillHeight().BorderColor(t.Border).BorderWidth(0, 0, 0, 1)
	side.Children(func() {
		ui.Scroll(c.Key("host-side")).FillWidth().Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Padding(16, 18).Gap(12).Children(func() {
				if e.open {
					a.hostForm(c)
				} else {
					a.hostCard(c)
				}
			})
		})
		if e.open {
			a.hostFooter(c)
		}
	})
	if e.open && side.Shortcut(0, ui.KeyEscape) {
		a.cancelHostEdit()
	}
}

// folderList is the folder tree: recent hosts, all hosts, then the folders, counts in badges at the end.
func (a *App) folderList(c *ui.Context) {
	h := &a.hosts
	t := c.Theme()
	ui.Row(c).FillWidth().Height(36).Padding(0, 6, 0, 12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "分组").Bold().Grow(1)
		scope := a.chosenScope()
		if iconButton(c, "新建分组", "plus").Disabled(a.readOnly(scope)).Clicked() {
			a.editFolder(model.Folder{Meta: model.Meta{Scope: scope}})
		}
	})
	n := a.countHosts(func(model.Connection) bool { return true })
	ui.Sidebar(c.Key("folders"), &h.folder, func() {
		ui.SidebarItem(c, recentFolder, appIcons["refresh"], "最近连接")
		all := ui.SidebarItem(c, "", appIcons["server"], "全部主机")
		all.Children(func() { ui.Badge(c, strconv.Itoa(n)) })
		a.hostDropTarget(c, all, "")
		// shown keeps each folder to one row. A folder the walk down from the top never reaches (its
		// parent is missing, or a sync put it in a cycle with another) is shown at the top level after
		// the others, so that it and its hosts stay in sight and can be moved back.
		shown := map[string]bool{}
		var tree func(scope, parent string, depth int)
		row := func(f model.Folder, depth int) {
			shown[f.ID] = true
			// Top-level folders line up with 全部主机; each level below goes 16px further in.
			item := ui.SidebarItem(c.Key("folder-"+f.ID), f.ID, appIcons["folder"], f.Name).PaddingStart(t.Space(2) + float32(depth)*16)
			count := a.folderCount(f.ID)
			item.Children(func() { ui.Badge(c, strconv.Itoa(count)) })
			if !a.readOnly(f.ScopeID()) {
				a.folderMenu(item, f)
			}
			a.hostDropTarget(c, item, f.ID)
			tree(f.ScopeID(), f.ID, depth+1)
		}
		tree = func(scope, parent string, depth int) {
			for _, f := range a.Data.Folders {
				if f.ParentID != parent || f.ScopeID() != scope || depth > 30 || shown[f.ID] {
					continue
				}
				row(f, depth)
			}
		}
		top := func(scope string, depth int) {
			tree(scope, "", depth)
			for _, f := range a.Data.Folders {
				if f.ScopeID() == scope && !shown[f.ID] {
					row(f, depth)
				}
			}
		}
		top(model.LocalScope, 0)
		// Each sync space is a branch of its own, its folders below it.
		for _, sp := range a.Data.Spaces {
			item := ui.SidebarItem(c.Key("space-"+sp.ID), spaceRoot+sp.ID, appIcons[spaceIcon(sp)], spaceName(sp))
			count := a.spaceCount(sp.ID)
			item.Children(func() {
				if !sp.Writable {
					readOnlyTag(c)
				}
				ui.Badge(c, strconv.Itoa(count))
			})
			if sp.Writable {
				a.spaceMenu(item, sp)
			}
			a.hostDropTarget(c, item, spaceRoot+sp.ID)
			top(sp.ID, 1)
		}
	}).Label("分组").Grow(1).FillWidth()
	ui.Row(c).FillWidth().Padding(6, 8).BorderColor(t.Border).BorderWidth(1, 0, 0, 0).Children(func() {
		if ghost(c, "本地终端", "terminal").Grow(1).Clicked() {
			a.P.Local()
			a.raiseMain()
		}
	})
}

// shownHosts is what the tiles show: the search results across all folders, else the chosen folder's.
func (a *App) shownHosts() []model.Connection {
	h := &a.hosts
	switch {
	case strings.TrimSpace(h.filter) != "":
		return a.hostsUsing(a.matches)
	case h.folder == recentFolder:
		return a.hostsByID(h.recent)
	case h.folder == "":
		return a.hostsUsing(func(model.Connection) bool { return true })
	case strings.HasPrefix(h.folder, spaceRoot):
		id, _ := cutSpace(h.folder)
		return a.hostsUsing(func(cc model.Connection) bool { return cc.ScopeID() == id })
	default:
		return a.folderHosts(h.folder)
	}
}

func (a *App) hostTiles(c *ui.Context) {
	h := &a.hosts
	t := c.Theme()
	hosts := a.shownHosts()
	ui.Row(c).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Wrap().BorderColor(t.Border).BorderWidth(0, 0, 1, 0).Children(func() {
		if ui.PrimaryButton(c, "+ 新建主机").Disabled(a.readOnly(a.chosenScope())).Clicked() {
			folder := h.folder
			if folder == recentFolder {
				folder = ""
			}
			a.newHost(folder)
		}
		ui.SearchField(c, &h.filter).Label("搜索主机").Placeholder("名称 / 地址 / 用户名 / 标签").Grow(1).MinWidth(120)
		if ui.Button(c, "导入…").Clicked() {
			a.openImport("")
		}
		if ui.Button(c, "导出…").Clicked() {
			a.openExport(nil)
		}
	})
	missing := hostIDs(a.hostsUsing(a.missingKey))
	if len(missing) > 0 {
		// One quiet line, as the tiles already mark each host; it counts every folder, as its button
		// fixes them all.
		ui.Row(c).FillWidth().Padding(4, 12).Gap(6).AlignItems(ui.Center).BorderColor(t.Border).BorderWidth(0, 0, 1, 0).Children(func() {
			ui.Text(c, "⚠").Label("警告").FontSize(12).TextColor(t.Warning).Shrink(0)
			ui.Text(c, fmt.Sprintf("%d 个主机缺少密钥", len(missing))).FontSize(12).TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0)
			if ghost(c, "选择密钥…", "").Shrink(0).Clicked() {
				a.openBatch("缺少密钥的主机", missing, "key")
			}
		})
	}
	picked := a.pickedHosts(hosts)
	if len(picked) >= 2 {
		ui.Row(c).FillWidth().Wrap().Padding(6, 12).Gap(8).AlignItems(ui.Center).Background(t.Accent.Alpha(.12)).Children(func() {
			ui.Text(c, fmt.Sprintf("已选 %d", len(picked))).Bold().NoWrap().Grow(1)
			if ui.Button(c, "绑定认证…").Clicked() {
				a.openBatch("所选", hostIDs(picked), "")
			}
			if ui.Button(c, "导出所选…").Clicked() {
				a.openExport(hostIDs(picked))
			}
			if ui.Button(c, "移入回收站").Clicked() {
				a.trashHosts(picked)
			}
			if ghost(c, "取消选择", "").Clicked() {
				h.picked.Clear()
			}
		})
	}
	if len(hosts) == 0 {
		ui.Column(c).Grow(1).FillWidth().Children(func() {
			if strings.TrimSpace(h.filter) != "" {
				emptyState(c, "没有匹配的主机", "试试其他关键词")
			} else {
				emptyState(c, "暂无主机", "点击「新建主机」，或把 .json 导出文件拖到这里导入")
			}
		})
		return
	}
	h.grid.Key = func(i int) any { return hosts[i].ID }
	h.grid.Label = func(i int) string { return hosts[i].Name }
	h.grid.Selected = &h.chosen
	h.grid.Selection = &h.picked
	if h.chosen >= len(hosts) {
		h.chosen = -1
	}
	grid := ui.GridView(c.Key("tiles"), &h.grid, len(hosts), tileWidth, 60, func(i int) { a.hostTile(c, hosts[i]) }).Padding(tilePad).Grow(1).FillWidth()
	if grid.Changed() && h.chosen >= 0 && h.chosen < len(hosts) {
		if id := hosts[h.chosen].ID; id != h.selected {
			a.chooseHost(id)
		}
	}
	if grid.Submitted() && h.chosen >= 0 && h.chosen < len(hosts) {
		a.connect(hosts[h.chosen])
	}
}

// pickedHosts is the hosts among the tiles' hosts that are picked, in their order.
func (a *App) pickedHosts(hosts []model.Connection) []model.Connection {
	var picked []model.Connection
	for _, cc := range hosts {
		if a.hosts.picked.Has(cc.ID) {
			picked = append(picked, cc)
		}
	}
	return picked
}

// chooseHost shows host id in the right column, which closes the form there. With unsaved edits in it,
// the tiles keep the choice they had until the user agrees to drop them.
func (a *App) chooseHost(id string) {
	h := &a.hosts
	if !h.editor.dirty() {
		h.selected, h.editor.open = id, false
		return
	}
	picked := slices.Collect(h.picked.All())
	at := func(id string) int {
		return slices.IndexFunc(a.shownHosts(), func(cc model.Connection) bool { return cc.ID == id })
	}
	h.picked.Clear()
	if h.chosen = at(h.selected); h.chosen >= 0 {
		h.picked.Add(h.selected)
	}
	a.confirmDiscard(func() {
		h.selected, h.editor.open = id, false
		h.chosen = at(id)
		h.picked.Clear()
		for _, k := range picked {
			h.picked.Add(k)
		}
	})
}

// hostTile is a host in the grid: its name and login, its status, and a red mark when it logs in
// with a key it does not have.
func (a *App) hostTile(c *ui.Context, cc model.Connection) {
	t := c.Theme()
	cr, viaCredential := a.credential(cc.CredentialID)
	tip := a.login(cc)
	if viaCredential {
		tip += "\n用户名来自凭据「" + cr.Name + "」"
	}
	tile := ui.Row(c).Grow(1).FillWidth().Padding(8, 10).Gap(8).AlignItems(ui.Center).Radius(t.Radius).Tooltip(tip)
	if !a.hosts.picked.Has(cc.ID) { // a chosen tile shows the grid's fill
		tile.Background(t.Surface).Border(1, t.Border)
	}
	a.hostMenu(tile, cc)
	tile.Children(func() {
		ui.Box(c).Size(3, 30).Radius(1.5).Background(hostColor(cc))
		// The icon is the handle that drags the host onto a folder: the rest of the tile takes clicks.
		handle := ui.Icon(c, appIcons["server"]).FontSize(18).TextColor(t.TextMuted)
		if !a.readOnly(cc.ScopeID()) {
			handle.Label("拖动 " + cc.Name).Tooltip("拖到左侧分组即可移动").Drag(hostDrag(cc.ID))
		}
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if cc.Favorite {
					ui.Text(c, "★").FontSize(11).TextColor(t.Warning)
				}
				ui.Text(c, cc.Name).Bold().SingleLine().MinWidth(0)
			})
			ui.Row(c).Gap(4).AlignItems(ui.Center).MinWidth(0).Children(func() {
				ui.Text(c, a.login(cc)).Font("monospace").FontSize(11).TextColor(t.TextMuted).SingleLine().MinWidth(0)
				if viaCredential {
					credentialTag(c, cr)
				}
			})
		})
		if sp, ok := a.space(cc.ScopeID()); ok && a.hosts.folder == "" || ok && strings.TrimSpace(a.hosts.filter) != "" {
			ui.Icon(c, appIcons[spaceIcon(sp)]).Label(spaceName(sp)).Tooltip("同步空间「" + spaceName(sp) + "」").FontSize(13).TextColor(t.TextMuted)
		}
		if a.missingKey(cc) {
			fill, _, _, ink := dangerFace(t)
			ui.Text(c, "!").Label("缺少密钥").Bold().FontSize(11).TextColor(ink).Background(fill).Padding(0, 6).Radius(8).Tooltip("缺少密钥")
		}
		if color, ok := a.hostStatus(c, cc.ID); ok {
			dot(c, color)
		}
	})
}

// credentialTag marks a login whose user comes from credential cr.
func credentialTag(c *ui.Context, cr model.Credential) {
	t := c.Theme()
	why := "用户名来自凭据「" + cr.Name + "」"
	ui.Text(c, "凭据").Label(why).FontSize(10).TextColor(t.TextMuted).Padding(0, 4).Radius(4).Border(1, t.Border).Shrink(0).Tooltip(why)
}

// hostCard shows the host chosen among the tiles, or what is picked when that is more than one.
func (a *App) hostCard(c *ui.Context) {
	t := c.Theme()
	if picked := a.pickedHosts(a.shownHosts()); len(picked) >= 2 {
		pickedCard(c, picked)
		return
	}
	cc, ok := a.host(a.hosts.selected)
	if !ok || cc.Deleted {
		ui.Text(c, "连接管理器").FontSize(20).Bold()
		muted(c, "点击查看详情，双击连接。按住 "+modifierName()+" 或 Shift 可多选主机，再批量操作")
		return
	}
	r := a.resolved(cc)
	ro := a.readOnly(cc.ScopeID())
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, cc.Name).FontSize(20).Bold().MinWidth(0)
		if ro {
			readOnlyTag(c)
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
	if viaCredential {
		login = "凭据「" + cr.Name + "」· " + login
	}
	for _, kv := range [][2]string{
		{"认证", login},
		{"代理", a.proxyName(cc.ProxyID)},
		{"空间", a.scopeName(cc.ScopeID())},
		{"分组", orDefault(a.folderPath(cc.FolderID), "未分组")},
		{"标签", strings.Join(cc.Tags, ", ")},
		{"备注", cc.Notes},
	} {
		if kv[1] == "" {
			continue
		}
		ui.Row(c).FillWidth().Gap(12).Children(func() {
			muted(c, kv[0]).Width(48)
			text := ui.Text(c, kv[1]).FontSize(13).Grow(1).MinWidth(0)
			if kv[0] == "认证" && a.missingKey(cc) {
				text.TextColor(t.Danger)
			}
		})
	}
	ui.Row(c).Gap(8).Padding(8, 0, 0, 0).Children(func() {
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
		iconButton(c, "更多操作", "more").PopoverMenuButton(func(m *ui.Menu) { a.hostMenuItems(m, cc) }, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomStart, Self: ui.AnchorTopStart})
	})
}

// copyLogin is the card's login, copied with a click.
func (a *App) copyLogin(c *ui.Context, addr string) {
	t := c.Theme()
	b := ui.ButtonBase(c).Label("复制地址 "+addr).Tooltip("点击复制").Padding(2, 4).Margin(0, 0, 0, -4).Gap(6).Radius(4).AlignItems(ui.Center).Shrink(1).MinWidth(0)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Text(c, addr).Font("monospace").TextColor(t.TextMuted).MinWidth(0) // a long address wraps, whole
		if a.hosts.copiedLogin == addr && time.Since(a.hosts.copied) < 1500*time.Millisecond {
			c.After(1500 * time.Millisecond)
			ui.Text(c, "已复制").FontSize(11).TextColor(accentInk(t)).SingleLine().Shrink(0)
		}
	})
	if b.Clicked() {
		a.P.CopyText(addr)
		a.hosts.copied, a.hosts.copiedLogin = time.Now(), addr
	}
}

// pickedCard sums up the hosts picked for a batch: their names in one line, as the tiles show each.
func pickedCard(c *ui.Context, picked []model.Connection) {
	const shown = 8
	ui.Text(c, fmt.Sprintf("已选 %d 个主机", len(picked))).FontSize(20).Bold()
	var names []string
	for _, cc := range picked[:min(len(picked), shown)] {
		names = append(names, cc.Name)
	}
	line := strings.Join(names, "、")
	if len(picked) > shown {
		line += fmt.Sprintf(" 等 %d 个", len(picked))
	}
	ui.Text(c, line).FontSize(13)
	muted(c, "批量操作在上方工具条。按住 "+modifierName()+" 点击主机可取消选择")
}

// modifierName is the key that adds to a choice: ⌘ on macOS, Ctrl elsewhere.
func modifierName() string { return strings.TrimSuffix(shortcutLabel(""), "+") }
