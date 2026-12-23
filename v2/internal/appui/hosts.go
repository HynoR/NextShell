package appui

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

type hostsState struct {
	selected treeNode // what the manager shows the card of
	filter   string
	// connecting are the hosts a new tab is on its way to (the reconnects are tabsState's), failed those whose
	// last attempt of any kind failed.
	connecting, failed map[string]bool
	recent             []string
	run                *connectRun // what is being connected and reconnected together, nil without any

	page   int    // the manager's page: managerHosts, managerKeys, …
	folder string // the place chosen on the left: "" for all hosts, recentFolder, favoriteFolder, localFolder or a space

	tree    hostTree
	sort    hostSort
	outline ui.OutlineState[treeNode]
	chosen  int // the outline's row the keys move from, and cursor the node there
	cursor  treeNode
	picked  ui.Selection[treeNode]
	row     ui.OutlineRow // the row being built
	reveal  treeNode      // chosen and scrolled to once the tree is built (showNode)
	// folds is what the profile keeps, whether each folder is open, and known those shown before.
	folds, known map[treeNode]bool
	// found is the outline of a search: shown are its rows, whole the folders among them shown with all
	// they hold, hits the matches below each; made for foundFor unless stale.
	found    ui.OutlineState[treeNode]
	shown    map[treeNode]bool
	whole    map[treeNode]bool
	hits     map[treeNode]int
	foundFor string
	stale    bool
	// dropInto is the folder that rows dragged would go to, spring the closed one they are held over.
	dropInto, spring treeNode
	springAt         time.Time
	// justChose is set in the frame a row was chosen; the right column opens after sideAfter.
	justChose bool
	sideAfter time.Time

	// bannerOff: the user has 本机's banner not shown again, as the profile says once bannerRead.
	bannerOff, bannerRead bool

	// copied is when the card's address, copiedLogin, was last copied.
	copied      time.Time
	copiedLogin string

	editor  hostEditor
	checks  kit.Checks // the host form's
	folders folderEditor
	batch   batchAuth
	retry   authRetry
	records recordsState
	keys    hostKeysState
}

const (
	managerHosts = iota
	managerKeys
	managerProxies
	managerCredentials
	managerHostKeys
	managerTrash
)

// recentFolder is the place 最近连接.
const recentFolder = "\x00recent"

// hostEditor is the 新建 / 编辑主机 form in the manager's right column.
type hostEditor struct {
	open                       bool
	edit                       model.Connection
	port, tags, password, err  string
	keepalive                  string
	keepaliveMode              string
	replaceSecret, inheritOrig bool
	more                       [4]bool     // the open sections: 安全, 网络, 终端, 标签与备注
	enter                      bool        // Enter was pressed in a field this frame
	orig                       *hostEditor // the form as it first showed, to tell whether it changed
}

// form is what the user can change in the editor, without its own bookkeeping.
func (e hostEditor) form() hostEditor {
	e.open, e.err, e.more, e.enter, e.orig = false, "", [4]bool{}, false, nil
	return e
}

// dirty reports whether the open form holds edits that are not saved.
func (e *hostEditor) dirty() bool {
	return e.open && e.orig != nil && !reflect.DeepEqual(e.form(), *e.orig)
}

const (
	keepaliveGlobal = "跟随全局设置"
	keepaliveCustom = "自定义间隔"
	keepaliveOff    = "关闭"
)

type folderEditor struct {
	checks kit.Checks
	open   bool
	folder model.Folder
	err    string
}

// batchAuth binds a credential, an authentication or a proxy to several hosts at once.
type batchAuth struct {
	list                         ui.ListState // the preview's
	open                         bool
	title                        string
	ids                          []string
	credential, auth, key, proxy string
	pass, err                    string // err: the save that failed
}

// keep is a batch field's default: leave each host's value alone.
const keep = "\x00keep"

// authRetry is the dialog after a host's login failed: another user, method, key or credential, saved
// to the host before the next attempt.
type authRetry struct {
	open     bool
	host     model.Connection
	message  string
	password string
	err      string // the save that failed
}

func (h *hostsState) init() {
	h.connecting = map[string]bool{}
	h.failed = map[string]bool{}
	h.chosen = -1
	h.records.init()
}

func (a *App) connect(cc model.Connection) {
	a.markConnecting(cc)
	if cc.ID != "" {
		a.remember([]string{cc.ID})
	}
	a.launched(cc, "")
	a.P.Connect(cc)
	if a.view == managerWindow { // the session opens in the main window
		a.raiseMain()
	}
}

// markConnecting shows cc as 连接中 until its session or a failure arrives; an unsaved host has nothing to show it.
func (a *App) markConnecting(cc model.Connection) {
	if cc.ID != "" {
		a.hosts.connecting[cc.ID] = true
		delete(a.hosts.failed, cc.ID)
		a.hosts.run.retried(cc.ID)
	}
}

// connectingTo reports whether anything is connecting to saved host id: a new tab, or an ended one again.
func (a *App) connectingTo(id string) bool {
	return a.hosts.connecting[id] || slices.ContainsFunc(a.Tabs, func(s *Session) bool { return s.Connection.ID == id && !s.Local && a.tabs.reconnecting[s.ID] })
}

// remember puts ids on top of the recent hosts.
func (a *App) remember(ids []string) {
	h := &a.hosts
	h.recent = append(slices.Clone(ids), slices.DeleteFunc(slices.Clone(h.recent), func(id string) bool { return slices.Contains(ids, id) })...)
	h.recent = h.recent[:min(len(h.recent), 20)]
	a.report(a.P.SaveUIState("recent", strings.Join(h.recent, "\n")), "")
}

// connectedHosts returns up to n hosts really connected to, newest first (the persisted recent list).
func (h *hostsState) connectedHosts(a *App, n int) []model.Connection {
	out := a.hostsByID(h.recent)
	return out[:min(n, len(out))]
}

// recentHosts returns the hosts connected to recently (kept across runs), then favorites, then the rest.
func (h *hostsState) recentHosts(a *App, n int) []model.Connection {
	var out []model.Connection
	seen := map[string]bool{}
	add := func(c model.Connection) {
		if len(out) < n && !c.Deleted && !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c)
		}
	}
	for _, id := range h.recent {
		if c, ok := a.host(id); ok {
			add(c)
		}
	}
	for _, c := range a.Data.Connections {
		if c.Favorite {
			add(c)
		}
	}
	for _, c := range a.Data.Connections {
		add(c)
	}
	return out
}

// find returns the first element of s that match accepts, or the zero value and false.
func find[T any](s []T, match func(T) bool) (T, bool) {
	if i := slices.IndexFunc(s, match); i >= 0 {
		return s[i], true
	}
	var zero T
	return zero, false
}
func (a *App) host(id string) (model.Connection, bool) {
	return find(a.Data.Connections, func(c model.Connection) bool { return c.ID == id })
}
func (a *App) credential(id string) (model.Credential, bool) {
	return find(a.Data.Credentials, func(c model.Credential) bool { return c.ID == id })
}
func (a *App) key(id string) (model.Key, bool) {
	return find(a.Data.Keys, func(k model.Key) bool { return k.ID == id && a.inPickScope(k.Meta) })
}

// hostColor is the bar that marks cc on its tab and tile.
func hostColor(cc model.Connection) ui.Color {
	return kit.HostPaint(cc.Color, orDefault(cc.ID, cc.User+"@"+cc.Address()))
}

// hostColor is hostColor of the host as saved now: a tab's copy is from when it connected.
func (a *App) hostColor(cc model.Connection) ui.Color {
	if h, ok := a.host(cc.ID); ok && cc.ID != "" {
		cc = h
	}
	return hostColor(cc)
}

// resolved is cc with the user and authentication it connects with: its credential's, if it uses one.
func (a *App) resolved(cc model.Connection) model.Connection {
	if cr, ok := a.credential(cc.CredentialID); ok {
		return cc.WithCredential(cr)
	}
	return cc
}

// login is "user@host:port" as cc connects.
func (a *App) login(cc model.Connection) string { return a.resolved(cc).User + "@" + cc.Address() }

// missingKey reports a key-auth host without a key it can use: the red mark of its tile.
func (a *App) missingKey(cc model.Connection) bool {
	r := a.resolved(cc)
	if r.Auth != "key" {
		return false
	}
	_, ok := a.key(r.KeyID)
	return !ok
}

// hostStatus is the color of a host's dot, or false for none.
func (a *App) hostStatus(c *ui.Context, id string) (ui.Color, bool) {
	t := c.Theme()
	if a.connectingTo(id) {
		return t.Warning, true
	}
	if a.hosts.failed[id] {
		return t.Danger, true
	}
	seen := false
	for _, s := range a.Tabs {
		if s.Connection.ID == id {
			if !a.P.Exited(s.ID) {
				return t.Success, true
			}
			seen = true
		}
	}
	return t.TextMuted, seen
}

func (a *App) matches(c model.Connection) bool {
	q := strings.ToLower(strings.TrimSpace(a.hosts.filter))
	return q == "" || strings.Contains(strings.ToLower(c.Name+" "+c.Host+" "+a.resolved(c).User+" "+c.Notes+" "+strings.Join(c.Tags, " ")+" "+a.folderPath(c.FolderID)), q)
}

// nodeMenu is the context menu of a row: what can be done with all that is picked when it is part of that.
func (a *App) nodeMenu(m *ui.Menu, n treeNode) {
	t := &a.hosts.tree
	if picked := a.pickedNodes(); len(picked) >= 2 && a.hosts.picked.Has(n) {
		a.pickedMenu(m, picked)
		return
	}
	switch n.kind {
	case hostNode:
		a.hostMenuItems(m, t.hosts[n.id])
	case folderNode:
		hosts := t.hostIDs([]treeNode{n})
		found := hosts
		if h := &a.hosts; h.searching() { // those in sight, as the count beside the folder says
			found = slices.DeleteFunc(slices.Clone(hosts), func(id string) bool { return !h.shown[treeNode{hostNode, id}] })
		}
		a.connectItem(m, "连接全部", found)
		if a.readOnly(t.scope(n)) {
			a.readOnlyItems(m, hosts)
		} else {
			a.folderMenu(m, t.names[n.id])
		}
	default:
		if !a.readOnly(n.id) {
			a.scopeMenu(m, n.id)
		}
	}
}

func (a *App) pickedMenu(m *ui.Menu, picked []treeNode) {
	// A space's row among those picked, as a range over several spaces has, is no call to connect to all of it.
	a.connectItem(m, "连接", a.hosts.tree.hostIDs(slices.DeleteFunc(slices.Clone(picked), func(n treeNode) bool { return n.kind == scopeNode })))
	hosts := a.hosts.tree.hostIDs(picked)
	scope, one, ro := a.scopeOf(picked)
	if ro {
		a.readOnlyItems(m, hosts)
		return
	}
	a.copyMenu(m, hosts)
	whole := one && !slices.ContainsFunc(picked, func(n treeNode) bool { return n.kind == scopeNode })
	if whole {
		m.Submenu("移动到", func(m *ui.Menu) { a.moveItems(m, picked, scope) })
	}
	if m.Item("绑定认证…").Disabled(len(hosts) == 0).Chosen() {
		a.later(func() { a.openBatch("所选", hosts, "") })
	}
	if m.Item("导出…").Disabled(len(hosts) == 0).Chosen() {
		a.later(func() { a.openExport(hosts) })
	}
	m.Separator()
	if m.Item(trashLabel(picked)).Danger().Disabled(!whole && trashLabel(picked) != "移入回收站").Chosen() {
		a.later(func() { a.deleteNodes(picked) })
	}
}

// readOnlyItems is what else can be done with hosts of a space that may only be read.
func (a *App) readOnlyItems(m *ui.Menu, hosts []string) {
	a.copyMenu(m, hosts)
	if m.Item("导出…").Disabled(len(hosts) == 0).Chosen() {
		a.later(func() { a.openExport(hosts) })
	}
}

// hostMenuItems is what can be done to host cc: its row's context menu, and the card's 更多操作.
func (a *App) hostMenuItems(m *ui.Menu, cc model.Connection) {
	if m.Item("连接").Chosen() {
		a.later(func() { a.connect(cc) })
	}
	if m.Item("连接并打开 SFTP").Chosen() {
		a.later(func() { a.connect(cc); a.showBench(benchFiles) })
	}
	m.Separator()
	if a.readOnly(cc.ScopeID()) {
		// A shared space a member reads: connect, or take a copy of one's own.
		if m.Item("复制到本机").Chosen() {
			a.later(func() { a.copyHosts(model.LocalScope, []string{cc.ID}) })
		}
		if m.Item("复制地址").Chosen() {
			a.copy(a.login(cc), "地址")
		}
		return
	}
	if m.Item("编辑…").Chosen() {
		a.later(func() { a.editHost(cc) })
	}
	if m.Item("复制主机").Chosen() {
		a.later(func() {
			v, e := a.P.DuplicateConnection(cc.ID)
			a.report(e, "")
			if e == nil {
				a.reload()
				a.editHost(v)
			}
		})
	}
	if m.Item("收藏").Checked(cc.Favorite).Chosen() {
		a.later(func() {
			cc.Favorite = !cc.Favorite
			a.report(a.P.SaveConnection(cc, nil), "")
			a.reload()
		})
	}
	m.Submenu("移动到", func(m *ui.Menu) { a.moveItems(m, []treeNode{{hostNode, cc.ID}}, cc.ScopeID()) })
	if m.Item("绑定认证…").Chosen() {
		a.later(func() { a.openBatch("「"+cc.Name+"」", []string{cc.ID}, "") })
	}
	if m.Item("复制地址").Chosen() {
		a.copy(a.login(cc), "地址")
	}
	m.Separator()
	if m.Item("导出…").Chosen() {
		a.later(func() { a.openExport([]string{cc.ID}) })
	}
	a.copyMenu(m, []string{cc.ID})
	m.Separator()
	if m.Item("移入回收站").Danger().Chosen() {
		a.later(func() { a.trashHosts([]model.Connection{cc}) })
	}
}

// folderSiblings is the folders beside f, f among them, in order, and f's place among them.
func (a *App) folderSiblings(f model.Folder) ([]model.Folder, int) {
	t := &a.hosts.tree
	var out []model.Folder
	for _, n := range t.kids[t.parent[treeNode{folderNode, f.ID}]] {
		if n.kind == folderNode {
			out = append(out, t.names[n.id])
		}
	}
	return out, slices.IndexFunc(out, func(v model.Folder) bool { return v.ID == f.ID })
}

// shiftFolder moves f up (-1) or down (+1) among its siblings.
func (a *App) shiftFolder(f model.Folder, by int) {
	siblings, i := a.folderSiblings(f)
	if i < 0 || i+by < 0 || i+by >= len(siblings) {
		return
	}
	siblings[i], siblings[i+by] = siblings[i+by], siblings[i]
	for n, v := range siblings {
		if v.SortIndex != n {
			v.SortIndex = n
			if e := a.P.SaveFolder(v); e != nil {
				a.fail(e)
				break
			}
		}
	}
	a.reload()
}

func (a *App) trashHosts(cs []model.Connection) {
	a.leaveForm(hostIDs(cs), func() { a.trash(cs) })
}

// leaveForm runs next, which deletes hosts, after closing the form if it edits one of them: saving it
// later would bring the host back.
func (a *App) leaveForm(hosts []string, next func()) {
	e := &a.hosts.editor
	if !e.open || e.edit.ID == "" || !slices.Contains(hosts, e.edit.ID) {
		next()
		return
	}
	a.confirmDiscard(func() {
		e.open = false
		next()
	})
}

// followFolder keeps the folder of the host being edited as it is now: moved while its form is open, the
// host must not go back when the form is saved. A folder chosen in the form stays.
func (a *App) followFolder() {
	e := &a.hosts.editor
	cc, ok := a.hosts.tree.hosts[e.edit.ID]
	if !e.open || !ok || e.orig == nil || e.orig.edit.FolderID == cc.FolderID {
		return
	}
	if e.edit.FolderID == e.orig.edit.FolderID {
		e.edit.FolderID = cc.FolderID
	}
	e.orig.edit.FolderID = cc.FolderID
}

func (a *App) trash(cs []model.Connection) {
	if len(cs) == 0 {
		return
	}
	done := slices.Clone(cs)
	for i := range done {
		done[i].Deleted = true
	}
	if e := a.P.SaveConnections(done, nil); e != nil {
		a.fail(e)
		a.reload() // what changed behind the choice, if that is why
		return
	}
	for _, v := range done {
		a.hosts.picked.Remove(treeNode{hostNode, v.ID})
	}
	a.reload()
	title := "已移入回收站：" + done[0].Name
	if len(done) > 1 {
		title = fmt.Sprintf("已将 %d 个主机移入回收站", len(done))
	}
	a.addToast(ui.Toast{Title: title, Action: "撤销", OnAction: func() {
		for _, v := range done { // one that fails leaves the others to come back
			v.Deleted = false
			if !a.hosts.tree.has(treeNode{folderNode, v.FolderID}) {
				v.FolderID = "" // deleted meanwhile
			}
			if e := a.P.SaveConnection(v, nil); e != nil {
				a.fail(e)
			}
		}
		a.reload()
	}})
}

// folderMenu is the context menu of folder f.
func (a *App) folderMenu(m *ui.Menu, f model.Folder) {
	n := treeNode{folderNode, f.ID}
	if m.Item("在此新建主机…").Chosen() {
		a.later(func() { a.newHostIn(f.ScopeID(), f.ID) })
	}
	if m.Item("新建子文件夹…").Chosen() {
		a.later(func() { a.editFolder(model.Folder{ParentID: f.ID, Meta: model.Meta{Scope: f.Scope}}) })
	}
	if m.Item("重命名…").Chosen() {
		a.later(func() { a.editFolder(f) })
	}
	m.Submenu("移动到", func(m *ui.Menu) { a.moveItems(m, []treeNode{n}, f.ScopeID()) })
	siblings, i := a.folderSiblings(f)
	if m.Item("上移").Disabled(i <= 0).Chosen() {
		a.later(func() { a.shiftFolder(f, -1) })
	}
	if m.Item("下移").Disabled(i >= len(siblings)-1).Chosen() {
		a.later(func() { a.shiftFolder(f, 1) })
	}
	hosts := a.hosts.tree.hostIDs([]treeNode{n})
	a.copyMenu(m, hosts)
	if m.Item("绑定认证…").Disabled(len(hosts) == 0).Chosen() {
		a.later(func() { a.openBatch("「"+a.folderPath(f.ID)+"」及子文件夹", hosts, "") })
	}
	m.Separator()
	if m.Item("删除文件夹…").Danger().Chosen() {
		a.later(func() { a.deleteNodes([]treeNode{n}) })
	}
}
func hostIDs(cs []model.Connection) []string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	return ids
}

// Host editor.

// newHostIn and editHost open the form in the connection manager, after asking about the edits of the
// form that is open. A new host starts with the authentication the last saved one used.
func (a *App) newHostIn(scope, folder string) {
	c := model.Connection{Auth: "password", Encoding: "utf-8", Port: 22, FolderID: folder, Monitor: true, Meta: model.Meta{Scope: scope}}
	if a.P != nil {
		last := strings.Split(a.P.UIState("lastAuth"), "\n")
		if len(last) == 3 && slices.Contains(authKinds, last[0]) {
			c.Auth = last[0]
			if k, ok := a.key(last[1]); ok && k.ScopeID() == scope {
				c.KeyID = last[1]
			}
			if cr, ok := a.credential(last[2]); ok && cr.ScopeID() == scope {
				c.CredentialID = last[2]
			}
			if c.Auth == "key" && c.KeyID == "" {
				c.Auth = "password"
			}
		}
	}
	a.showHostForm(hostEditor{open: true, edit: c, port: "22", keepaliveMode: keepaliveGlobal, keepalive: strconv.Itoa(model.DefaultKeepaliveSeconds), inheritOrig: true}, "")
}
func (a *App) editHost(c model.Connection) {
	e := hostEditor{open: true, edit: c, port: strconv.Itoa(c.Port), tags: strings.Join(c.Tags, ", "), keepalive: strconv.Itoa(c.EffectiveKeepalive())}
	switch {
	case c.KeepaliveEnabled == nil && c.Keepalive == 0:
		e.keepaliveMode = keepaliveGlobal
		e.inheritOrig = true
	case c.EffectiveKeepalive() == 0:
		e.keepaliveMode = keepaliveOff
		e.keepalive = strconv.Itoa(model.DefaultKeepaliveSeconds)
	default:
		e.keepaliveMode = keepaliveCustom
	}
	a.showHostForm(e, c.ID)
}

// showHostForm shows e in the manager's host column, selecting host if there is one; with unsaved edits in
// the form that is open, it first asks whether to drop them.
func (a *App) showHostForm(e hostEditor, host string) {
	a.openManager()
	a.hosts.page = managerHosts
	a.confirmDiscard(func() {
		h := &a.hosts
		if host != "" { // the row of the host being edited is the chosen one, so choosing another is a change
			a.showNode(treeNode{hostNode, host})
		}
		h.editor = e
		h.checks.Reset()
	})
}

// confirmDiscard runs next at once, or, when the host form holds edits that are not saved, after the user
// agrees to drop them. The question shows in the manager, where the edits are.
func (a *App) confirmDiscard(next func()) {
	e := &a.hosts.editor
	if !e.dirty() {
		next()
		return
	}
	name := orDefault(strings.TrimSpace(e.edit.Name), "新主机")
	a.confirmDangerWith("放弃未保存的修改？", "「"+name+"」有未保存的修改，放弃后将丢失。", "放弃", "继续编辑", next)
	a.dialogs.pendingIn = managerWindow
}

// revealHost shows host id on the hosts page, chosen in the tree, as a record's 被引用 list asks. The place
// and search stay unless they hide it.
func (a *App) revealHost(id string) {
	a.hosts.page = managerHosts
	a.confirmDiscard(func() {
		a.hosts.editor.open = false
		a.showNode(treeNode{hostNode, id})
	})
}

// cancelHostEdit closes the host form, unless the user wants to keep editing.
func (a *App) cancelHostEdit() {
	a.confirmDiscard(func() { a.hosts.editor.open = false })
}

// ManagerMayClose guards closing the connection manager window: with unsaved edits it asks in the window
// and returns false; the host closes the window again through HideManager once they are dropped.
func (a *App) ManagerMayClose() bool {
	e := &a.hosts.editor
	// The window's dialogs go with it: an import failure arriving later is a toast then, where it shows.
	closed := func() { e.open, a.hosts.records.data.importOpen, a.hosts.records.data.exportOpen = false, false, false }
	if !e.dirty() {
		closed()
		return true
	}
	a.confirmDiscard(func() {
		closed()
		call(a.HideManager)
	})
	call(a.wakeManager)
	return false
}

// bindAuth clears the key of a host that no longer logs in with one, and ends the wait of an
// imported host for its key once it has one.
func bindAuth(cc *model.Connection) {
	switch {
	case cc.Auth != "key":
		cc.KeyID = ""
	case cc.KeyID != "":
		cc.BindKey(cc.KeyID)
	}
}

// draft turns the form's fields into a connection.
func (e *hostEditor) draft() (model.Connection, error) {
	cc := e.edit
	cc.Tags = nil
	seen := map[string]bool{}
	for _, tag := range strings.FieldsFunc(e.tags, func(r rune) bool { return strings.ContainsRune(",，、", r) }) {
		if tag = strings.TrimSpace(tag); tag != "" && !seen[tag] {
			cc.Tags = append(cc.Tags, tag)
			seen[tag] = true
		}
	}
	var err error
	if cc.Port, err = strconv.Atoi(strings.TrimSpace(e.port)); err != nil {
		return cc, fmt.Errorf("端口须为数字")
	}
	switch e.keepaliveMode {
	case keepaliveGlobal:
		if !e.inheritOrig {
			cc.KeepaliveEnabled, cc.KeepaliveIntervalSec, cc.Keepalive = nil, nil, 0
		}
	case keepaliveOff:
		off, zero := false, 0
		cc.KeepaliveEnabled, cc.KeepaliveIntervalSec, cc.Keepalive = &off, &zero, 0
	default:
		n, err := strconv.Atoi(strings.TrimSpace(e.keepalive))
		if err != nil || n < 1 || n > 3600 {
			return cc, fmt.Errorf("心跳间隔须为 1–3600 秒")
		}
		on := true
		cc.KeepaliveEnabled, cc.KeepaliveIntervalSec, cc.Keepalive = &on, &n, n
	}
	if strings.TrimSpace(cc.Name) == "" { // as FinalShell, a host may go by its address
		cc.Name = strings.TrimSpace(cc.Host)
	}
	bindAuth(&cc)
	return cc, cc.Validate()
}

// saveHost saves the form's host and reports whether it did.
func (a *App) saveHost() (model.Connection, bool) {
	e := &a.hosts.editor
	cc, err := e.draft()
	if err != nil {
		e.err = worded(err)
		return cc, false
	}
	fresh := cc.ID == ""
	if fresh {
		cc.ID = a.P.NewID()
	}
	var secret *string
	if cc.Auth == "password" && (fresh || e.replaceSecret || e.password != "") {
		secret = &e.password
	}
	if err := a.P.SaveConnection(cc, secret); err != nil {
		e.err = worded(err)
		return cc, false
	}
	a.report(a.P.SaveUIState("lastAuth", cc.Auth+"\n"+cc.KeyID+"\n"+cc.CredentialID), "")
	e.password = ""
	e.open = false
	a.reload()
	a.showNode(treeNode{hostNode, cc.ID})
	a.toast("已保存主机：" + cc.Name)
	return cc, true
}

// hostForm is the host editor, in the order of the 1.x form: the address, then who logs in and how,
// then the folded sections. All its fields are in one form, so they share one column of labels and their
// inputs start at the same edge; the column is as wide as the widest label showing, so no label is longer
// than four characters, and it keeps its width as the sections open. Its buttons are hostFooter's.
func (a *App) hostForm(c *ui.Context) {
	e := &a.hosts.editor
	a.pickScope = e.edit.ScopeID()
	defer func() { a.pickScope = "" }()
	t := c.Theme()
	e.enter = false
	title := "新建主机"
	if e.edit.ID != "" {
		title = "编辑主机"
	}
	kit.PageTitle(c, title)
	k := &a.hosts.checks
	k.Begin()
	ui.Form(c, func() {
		ui.Field(c, "名称", func() {
			if ui.TextInput(c, &e.edit.Name).Label("名称").Placeholder("留空则用地址").AutoFocus().Grow(1).Submitted() {
				e.enter = true
			}
		}).FillWidth()
		k.Mark(ui.Field(c, "地址", func() {
			kit.Submitted(k.Watch("地址", ui.TextInput(c, &e.edit.Host).Label("地址").Placeholder("IP 或域名").Grow(1)), []*bool{&e.enter})
		}).FillWidth(), "地址", required(e.edit.Host, "请输入地址"), false)
		k.Mark(kit.Field(c, "端口", &e.port, &e.enter), "端口", portProblem(e.port), strings.TrimSpace(e.port) != "")
		a.credentialPick(c, &e.edit.CredentialID)
		if cr, ok := a.credential(e.edit.CredentialID); ok {
			ui.Field(c, "用户名", func() { ui.Text(c, cr.User).TextColor(t.TextMuted) }).FillWidth()
			ui.Field(c, "认证", func() { ui.Text(c, authLabel(a, cr.Auth, cr.KeyID)).TextColor(t.TextMuted) }).Description("继承自所选凭据").FillWidth()
		} else {
			k.Field(c, "用户名", &e.edit.User, required(e.edit.User, "请输入用户名"), &e.enter)
			a.authFields(c, e)
		}
		a.folderPick(c, "文件夹", &e.edit.FolderID)
		kit.Disclosure(c, "安全", &e.more[0], func() {
			ui.Field(c, "已知主机", func() { ui.Switch(c, &e.edit.UseKnownHosts).Label("已知主机") }).Description("同时使用 ~/.ssh/known_hosts 校验").FillWidth()
			kit.Field(c, "主机指纹", &e.edit.Fingerprint, &e.enter).Description("可选，指定后仅信任该指纹（如 SHA256:…）")
		})
		kit.Disclosure(c, "网络", &e.more[1], func() {
			a.proxyPick(c, &e.edit.ProxyID, "")
			ui.Field(c, "心跳", func() {
				if ui.Select(c, &e.keepaliveMode, []string{keepaliveGlobal, keepaliveCustom, keepaliveOff}).Label("心跳").Grow(1).Changed() {
					e.inheritOrig = false
				}
			}).FillWidth()
			if e.keepaliveMode == keepaliveCustom {
				kit.Field(c, "间隔", &e.keepalive, &e.enter).Description("1–3600 秒")
			}
		})
		kit.Disclosure(c, "终端", &e.more[2], func() {
			kit.Choice(c, "字符编码", &e.edit.Encoding, []string{"utf-8", "gb18030", "gbk", "big5", "shift_jis"})
			kit.Pick(c, "退格键", "退格（^H）", &e.edit.Backspace, []string{"ascii-delete"}, []string{"删除（^?）"})
			kit.Pick(c, "删除键", "删除（ESC [3~）", &e.edit.DeleteMode, []string{"ascii-delete", "ascii-backspace"}, []string{"删除（^?）", "退格（^H）"})
			kit.Toggle(c, "状态监控", &e.edit.Monitor)
		})
		kit.Disclosure(c, "标签与备注", &e.more[3], func() {
			kit.Field(c, "标签", &e.tags, &e.enter).Description("用逗号分隔")
			kit.Toggle(c, "收藏", &e.edit.Favorite)
			kit.Swatches(c, "颜色", &e.edit.Color, append([]string{""}, kit.HostColors...), append([]string{"自动"}, kit.HostColorNames...), append([]string{""}, kit.HostColors...))
			ui.Field(c, "备注", func() { ui.TextArea(c, &e.edit.Notes).Label("备注").Height(60).Grow(1) }).FillWidth()
		})
	}).FillWidth().Gap(kit.FormGap)
	if e.orig == nil { // what the controls made of the values on their first frame is what the form opened with
		form := e.form()
		e.orig = &form
	}
}

// hostFooter is the form's buttons, below the scrolling fields: 保存 is also ⌘S and Enter in a field.
func (a *App) hostFooter(c *ui.Context) {
	e := &a.hosts.editor
	t := c.Theme()
	kit.DetailFooter(c).Children(func() {
		if e.err != "" {
			ui.Text(c, e.err).FontSize(kit.FontSmall).TextColor(t.Danger).FillWidth()
		}
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if ui.Button(c, "取消").Clicked() {
				a.cancelHostEdit()
			}
			k := &a.hosts.checks
			save := ui.Button(c, "保存主机").Disabled(!k.OK()).Clicked()
			if save || (e.enter || c.Shortcut(ui.Cmd, ui.KeyS)) && k.Try() {
				a.saveHost()
			}
			if kit.PrimaryButton(c, "保存并连接", !k.OK()).Clicked() {
				if cc, ok := a.saveHost(); ok {
					a.connect(cc)
				}
			}
		})
	})
}

var authKinds = []string{"password", "key", "agent", "keyboard"}

func authKind(c *ui.Context, auth *string) {
	names := []string{"密码", "密钥", "SSH Agent", "键盘交互"}
	chosen := names[max(0, slices.Index(authKinds, *auth))]
	kit.Choice(c, "认证方式", &chosen, names)
	*auth = authKinds[slices.Index(names, chosen)]
}

// authLabel names an authentication, with its key.
func authLabel(a *App, auth, keyID string) string {
	s := authNames[auth]
	if auth == "key" {
		if k, ok := a.key(keyID); ok {
			s += " · " + k.Name
		} else {
			s += " · 缺少密钥"
		}
	}
	return s
}

func (a *App) authFields(c *ui.Context, e *hostEditor) {
	authKind(c, &e.edit.Auth)
	switch e.edit.Auth {
	case "password":
		if a.passwordSaved("connection", e.edit.ID, e.replaceSecret, e.password) {
			savedSecret(c, "密码", &e.replaceSecret)
		} else {
			kit.Password(c, "密码", &e.password).Description("留空则在连接时询问")
		}
	case "key":
		a.keyPick(c, &e.edit.KeyID)
	case "agent":
		kit.Muted(c, "使用系统 SSH Agent 中的密钥")
	case "keyboard":
		kit.Muted(c, "连接时按服务器提示输入认证信息")
	}
}

// passwordSaved reports whether a form shows the password of record kind:id as saved (savedSecret), not a box
// to type one in: there is one, and the user is not replacing it.
func (a *App) passwordSaved(kind, id string, replace bool, typed string) bool {
	return a.Data.Passwords[kind+":"+id] && !replace && typed == ""
}

// savedSecret is the field of a password already saved, which is not shown: 已保存, and 修改 to type a new one.
// The host form, the proxy and the credential dialogs all show it so.
func savedSecret(c *ui.Context, label string, replace *bool) {
	ui.Field(c, label, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			kit.Muted(c, "已保存")
			if ui.Button(c, "修改").Label("修改" + label).Clicked() {
				*replace = true
			}
		})
	}).FillWidth()
}

// keyPick chooses a key, with 新建 / 生成 beside it: the key made there is chosen.
func (a *App) keyPick(c *ui.Context, id *string) ui.Element {
	var ids, names []string
	for _, k := range a.Data.Keys {
		if !a.inPickScope(k.Meta) {
			continue
		}
		ids = append(ids, k.ID)
		names = append(names, k.Name)
	}
	return ui.Field(c, "密钥", func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			kit.PickInline(c, "密钥", "（未选择）", id, ids, names)
			if ui.Button(c, "新建 / 生成…").Clicked() {
				a.openKeyDialog(id)
			}
		})
	}).FillWidth()
}

// proxyPick chooses a proxy, with 新建代理 beside it; keepLabel, when set, names a first choice that
// leaves each host's proxy alone.
func (a *App) proxyPick(c *ui.Context, id *string, keepLabel string) {
	ids, names := []string{}, []string{}
	for _, p := range a.Data.Proxies {
		if !a.inPickScope(p.Meta) {
			continue
		}
		ids = append(ids, p.ID)
		names = append(names, p.Name)
	}
	ui.Field(c, "代理", func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			if keepLabel == "" {
				kit.PickInline(c, "代理", "不使用代理", id, ids, names)
			} else {
				keepChoice(id, func(v *string) {
					kit.PickInline(c, "代理", keepLabel, v, append([]string{none}, ids...), append([]string{"不使用代理"}, names...))
				})
			}
			if ui.Button(c, "新建代理…").Disabled(a.pickScope == mixedScopes).Clicked() {
				a.openProxyDialog(model.Proxy{Meta: model.Meta{Scope: a.pickScope}, Kind: "socks5"}, id)
			}
		})
	}).FillWidth()
}

// none stands for an empty ID in a choice whose empty value is keep.
const none = "\x00none"

// keepChoice runs fn on *id with keep as the empty choice, and "" as none.
func keepChoice(id *string, fn func(v *string)) {
	v := *id
	switch v {
	case keep:
		v = ""
	case "":
		v = none
	}
	fn(&v)
	switch v {
	case "":
		*id = keep
	case none:
		*id = ""
	default:
		*id = v
	}
}

// credentialPick chooses the credential a host uses, or none, with 新建凭据 beside it.
func (a *App) credentialPick(c *ui.Context, id *string) {
	var ids, names []string
	for _, cr := range a.Data.Credentials {
		if !a.inPickScope(cr.Meta) {
			continue
		}
		ids = append(ids, cr.ID)
		names = append(names, cr.Name)
	}
	ui.Field(c, "使用凭据", func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			kit.PickInline(c, "使用凭据", "不使用凭据", id, ids, names)
			if ui.Button(c, "新建凭据…").Clicked() {
				a.openCredentialDialog(model.Credential{Meta: model.Meta{Scope: a.pickScope}, Auth: "password"}, id)
			}
		})
	}).FillWidth()
}

// Folder dialog.

func (a *App) editFolder(f model.Folder) {
	a.openManager()
	a.hosts.page = managerHosts
	a.hosts.folders = folderEditor{open: true, folder: f}
}
func (a *App) folderDialog(c *ui.Context) {
	e := &a.hosts.folders
	if !e.open {
		return
	}
	enter := false
	a.pickScope = e.folder.ScopeID()
	defer func() { a.pickScope = "" }()
	title := "新建文件夹"
	if e.folder.ID != "" {
		title = "编辑文件夹"
	}
	k := &e.checks
	k.Begin()
	kit.FormDialog(c, &e.open, kit.DialogNarrow, title, func() {
		ui.Form(c, func() {
			k.Mark(ui.Field(c, "名称", func() {
				enter = k.Watch("名称", ui.TextInput(c, &e.folder.Name).Label("文件夹名称").AutoFocus().Grow(1)).Submitted()
			}).FillWidth(), "名称", required(e.folder.Name, "请输入名称"), false)
			a.folderPick(c, "上级文件夹", &e.folder.ParentID)
		}).FillWidth().Gap(kit.FormGap)
		if kit.DialogButtons(c, &e.open, e.err, "保存文件夹", !k.OK()) || (enter || c.Shortcut(ui.Cmd, ui.KeyS)) && k.Try() {
			a.saveFolder()
		}
	})
}
func (a *App) saveFolder() {
	e := &a.hosts.folders
	f := e.folder
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" {
		e.err = "名称不能为空"
		return
	}
	if t := &a.hosts.tree; f.ID != "" && f.ParentID != "" && f.ParentID != t.names[f.ID].ParentID && t.under(treeNode{folderNode, f.ParentID}, treeNode{folderNode, f.ID}) {
		e.err = "不能移动到自己的子文件夹"
		return
	}
	if f.ID == "" {
		f.ID = a.P.NewID()
	}
	if err := a.P.SaveFolder(f); err != nil {
		e.err = worded(err)
		return
	}
	e.open = false
	fresh := !a.hosts.tree.has(treeNode{folderNode, f.ID})
	a.reload()
	if fresh && !a.hosts.editor.open {
		a.showNode(treeNode{folderNode, f.ID})
	}
}

// Batch binding.

// openBatch opens the batch dialog for the hosts ids, described by title; auth preselects a method.
func (a *App) openBatch(title string, ids []string, auth string) {
	a.openManager()
	if auth == "" {
		auth = keep
	}
	a.hosts.batch = batchAuth{open: true, title: title, ids: ids, credential: keep, auth: auth, proxy: keep}
}

// batched is cc after the batch dialog's changes: a credential, else an authentication of its own.
func (b *batchAuth) batched(cc model.Connection) model.Connection {
	if b.credential != keep {
		cc.CredentialID = b.credential
	}
	if b.auth != keep && (b.credential == keep || b.credential == "") {
		cc.Auth, cc.KeyID = b.auth, b.key
		bindAuth(&cc)
	}
	if b.proxy != keep {
		cc.ProxyID = b.proxy
	}
	return cc
}

// summary describes how cc logs in, for the batch preview.
func (a *App) summary(cc model.Connection) string {
	if cr, ok := a.credential(cc.CredentialID); ok {
		return "凭据 " + cr.Name
	}
	return authLabel(a, cc.Auth, cc.KeyID)
}

func (a *App) batchDialog(c *ui.Context) {
	b := &a.hosts.batch
	if !b.open {
		return
	}
	targets := a.hostsByID(b.ids)
	scope := commonScope(targets)
	t := c.Theme()
	kit.FittedDialog(c, &b.open, kit.DialogWide, "批量绑定认证", func() {
		kit.Muted(c, fmt.Sprintf("将应用到%s的 %d 个主机", b.title, len(targets)))
		ui.Scroll(c).FillWidth().Shrink(1).MinHeight(0).Children(func() {
			a.pickScope = scope // for the form alone: the preview names what the hosts of every space use
			defer func() { a.pickScope = "" }()
			ui.Form(c, func() {
				ids, names := []string{none}, []string{"不使用凭据"}
				for _, cr := range a.Data.Credentials {
					if !a.inPickScope(cr.Meta) {
						continue
					}
					ids = append(ids, cr.ID)
					names = append(names, cr.Name)
				}
				keepChoice(&b.credential, func(v *string) { kit.Pick(c, "使用凭据", "保持不变", v, ids, names) })
				if b.credential == keep || b.credential == "" {
					// The same Select as the host form's, with 保持不变 first.
					kinds := append([]string{keep}, authKinds...)
					names := []string{"保持不变", "密码", "密钥", "SSH Agent", "键盘交互"}
					if scope == mixedScopes { // no key serves them all
						kinds, names = slices.Delete(kinds, 2, 3), slices.Delete(names, 2, 3)
					}
					chosen := names[max(0, slices.Index(kinds, b.auth))]
					kit.Choice(c, "认证方式", &chosen, names)
					b.auth = kinds[slices.Index(names, chosen)]
					switch b.auth {
					case "password":
						kit.Password(c, "密码", &b.pass).Description("留空则保留各主机已保存的密码")
					case "key":
						// No key chosen: the field says so, and the button waits.
						a.keyPick(c, &b.key).Error(required(b.key, "请选择密钥"))
					}
				}
				a.proxyPick(c, &b.proxy, "保持不变")
			}).FillWidth().Gap(kit.FormGap)
		})
		kit.Muted(c, "预览")
		const rowH = 18
		height := float32(min(len(targets)*rowH, 180))
		ui.List(c, &b.list, len(targets), func(i int) {
			cc := targets[i]
			after := b.batched(cc)
			change := a.summary(cc)
			if now := a.summary(after); now != change {
				change += " → " + now
			}
			if after.ProxyID != cc.ProxyID {
				change += "，代理 → " + orDefault(a.proxyName(after.ProxyID), "不使用")
			}
			ui.Row(c).FillWidth().Height(rowH).Gap(8).Children(func() {
				ui.Text(c, cc.Name).FontSize(kit.FontSmall).Width(140).SingleLine()
				ui.Text(c, change).FontSize(kit.FontSmall).TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0)
			})
		}).Label("预览明细").FillWidth().Height(height).Shrink(3).MinHeight(min(height, 3*rowH))
		noKey := b.auth == "key" && b.key == "" && (b.credential == keep || b.credential == "")
		if kit.DialogButtons(c, &b.open, b.err, fmt.Sprintf("应用到 %d 个主机", len(targets)), len(targets) == 0 || noKey) {
			a.applyBatch(targets)
		}
	})
}
func (a *App) proxyName(id string) string {
	p, _ := find(a.Data.Proxies, func(p model.Proxy) bool { return p.ID == id })
	return p.Name
}
func (a *App) applyBatch(targets []model.Connection) {
	b := &a.hosts.batch
	changed := make([]model.Connection, len(targets))
	for i, cc := range targets {
		changed[i] = b.batched(cc)
	}
	var secret *string
	if b.auth == "password" && b.pass != "" && (b.credential == keep || b.credential == "") {
		secret = &b.pass
	}
	if e := a.P.SaveConnections(changed, secret); e != nil {
		b.err = worded(e)
		a.reload() // what changed behind the dialog, if that is why
		return
	}
	b.pass, b.err = "", ""
	b.open = false
	a.reload()
	a.toast(fmt.Sprintf("已更新 %d 个主机", len(targets)))
}
func (a *App) viaProxy(id string) bool {
	h, ok := a.host(id)
	return ok && h.ProxyID != ""
}

// Authentication retry.

// readOnlyHost reports whether host id is in a space that is only read here: the retry dialog could not save it.
func (a *App) readOnlyHost(id string) bool {
	cc, ok := a.host(id)
	return ok && a.readOnly(cc.ScopeID())
}

// retryAuth opens the retry dialog for host id after its login failed with message.
func (a *App) retryAuth(id, message string) {
	if cc, ok := a.host(id); ok && !cc.Deleted {
		a.hosts.retry = authRetry{open: true, host: cc, message: message}
	}
}

func (a *App) retryDialog(c *ui.Context) {
	r := &a.hosts.retry
	if !r.open {
		return
	}
	a.pickScope = r.host.ScopeID()
	defer func() { a.pickScope = "" }()
	t := c.Theme()
	kit.FormDialog(c, &r.open, kit.DialogWide, "登录失败："+r.host.Name, func() {
		enter := false
		title, _ := humanize(r.message)
		kit.Muted(c, title+"。修改会保存到这个主机。")
		ui.Form(c, func() {
			a.credentialPick(c, &r.host.CredentialID)
			if cr, ok := a.credential(r.host.CredentialID); ok {
				ui.Field(c, "用户名", func() { ui.Text(c, cr.User).TextColor(t.TextMuted) }).FillWidth()
				ui.Field(c, "认证", func() { ui.Text(c, authLabel(a, cr.Auth, cr.KeyID)).TextColor(t.TextMuted) }).Description("继承自所选凭据").FillWidth()
				return
			}
			kit.Field(c, "用户名", &r.host.User)
			authKind(c, &r.host.Auth)
			switch r.host.Auth {
			case "password":
				// The password box has the focus, and Enter in it saves and retries.
				ui.Field(c, "密码", func() {
					kit.Submitted(ui.TextInput(c, &r.password).Label("密码").Password().AutoFocus().Grow(1), []*bool{&enter})
				}).Description("留空则在连接时询问").FillWidth()
			case "key":
				a.keyPick(c, &r.host.KeyID)
			}
		}).FillWidth().Gap(kit.FormGap)
		if kit.DialogButtons(c, &r.open, r.err, "保存并重试", false) || enter || c.Shortcut(ui.Cmd, ui.KeyS) {
			a.saveRetry()
		}
	})
}
func (a *App) saveRetry() {
	r := &a.hosts.retry
	cc := r.host
	bindAuth(&cc)
	var secret *string
	if cc.CredentialID == "" && cc.Auth == "password" && r.password != "" {
		secret = &r.password
	}
	if e := a.P.SaveConnection(cc, secret); e != nil {
		r.err = worded(e)
		return
	}
	r.password, r.err = "", ""
	r.open = false
	a.reload()
	a.connect(cc)
}
