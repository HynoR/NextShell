package appui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

// The manager's tree: folders and hosts together, as the data behind ui.Outline. It is built once per
// reload, not per frame, so that hundreds of hosts cost a frame no more than the rows in view.

// treeNode is a row of the tree: a host, a folder, or a scope (本机 or a sync space) by its ID.
type treeNode struct {
	kind byte
	id   string
}

const (
	hostNode   = 'h'
	folderNode = 'f'
	scopeNode  = 's'
)

type hostTree struct {
	kids   map[treeNode][]treeNode // folders first, then hosts; no entry for what holds nothing
	parent map[treeNode]treeNode
	count  map[treeNode]int // hosts below a folder or scope, at any depth
	scopes []string         // 本机 first, then the spaces, then scopes no space names any more
	hosts  map[string]model.Connection
	names  map[string]model.Folder
}

// hostSort is the order of the hosts of a folder: by name, or by address.
type hostSort struct{ byAddress, descending bool }

func newHostTree(d Snapshot, by hostSort) hostTree {
	t := hostTree{kids: map[treeNode][]treeNode{}, parent: map[treeNode]treeNode{}, count: map[treeNode]int{}, hosts: map[string]model.Connection{}, names: map[string]model.Folder{}}
	t.scopes = []string{model.LocalScope}
	for _, sp := range d.Spaces {
		t.scopes = append(t.scopes, sp.ID)
	}
	addScope := func(id string) {
		if !slices.Contains(t.scopes, id) {
			t.scopes = append(t.scopes, id)
		}
	}
	below := map[treeNode][]model.Folder{}
	for _, f := range d.Folders {
		t.names[f.ID] = f
		addScope(f.ScopeID())
	}
	for _, f := range d.Folders {
		up := treeNode{scopeNode, f.ScopeID()}
		if p, ok := t.names[f.ParentID]; ok && p.ScopeID() == f.ScopeID() {
			up = treeNode{folderNode, p.ID}
		}
		below[up] = append(below[up], f)
	}
	var place func(up treeNode, f model.Folder)
	place = func(up treeNode, f model.Folder) {
		n := treeNode{folderNode, f.ID}
		if _, done := t.parent[n]; done {
			return
		}
		t.parent[n] = up
		t.kids[up] = append(t.kids[up], n)
		for _, k := range below[n] {
			place(n, k)
		}
	}
	for _, s := range t.scopes {
		for _, f := range below[treeNode{scopeNode, s}] {
			place(treeNode{scopeNode, s}, f)
		}
	}
	// Folders a sync put in a cycle are never reached from the top: the first of them is shown there, so
	// that it and its hosts stay in sight and can be moved back.
	for _, f := range d.Folders {
		place(treeNode{scopeNode, f.ScopeID()}, f)
	}
	hosts := slices.DeleteFunc(slices.Clone(d.Connections), func(cc model.Connection) bool { return cc.Deleted })
	slices.SortStableFunc(hosts, func(a, b model.Connection) int {
		r := naturalCompare(a.Name, b.Name)
		if by.byAddress {
			r = cmp.Or(naturalCompare(a.Host, b.Host), cmp.Compare(a.Port, b.Port), r)
		}
		if by.descending {
			return -r
		}
		return r
	})
	for _, cc := range hosts {
		addScope(cc.ScopeID())
		up := treeNode{scopeNode, cc.ScopeID()}
		if f, ok := t.names[cc.FolderID]; ok && f.ScopeID() == cc.ScopeID() {
			up = treeNode{folderNode, f.ID}
		}
		n := treeNode{hostNode, cc.ID}
		t.hosts[cc.ID] = cc
		t.parent[n] = up
		t.kids[up] = append(t.kids[up], n)
		for at, ok := up, true; ok; at, ok = t.parent[at] {
			t.count[at]++
		}
	}
	return t
}

// scope is the scope of a node.
func (t *hostTree) scope(n treeNode) string {
	switch n.kind {
	case hostNode:
		cc := t.hosts[n.id]
		return cc.ScopeID()
	case folderNode:
		return t.names[n.id].ScopeID()
	}
	return n.id
}

// has reports whether n is still there.
func (t *hostTree) has(n treeNode) bool {
	switch n.kind {
	case hostNode:
		_, ok := t.hosts[n.id]
		return ok
	case folderNode:
		_, ok := t.names[n.id]
		return ok
	}
	return slices.Contains(t.scopes, n.id)
}

// under reports whether n is top, or inside it.
func (t *hostTree) under(n, top treeNode) bool {
	for ok := true; ok; n, ok = t.parent[n] {
		if n == top {
			return true
		}
	}
	return false
}

// hostIDs are the hosts among nodes and in the folders and scopes among them, each once, in tree order.
func (t *hostTree) hostIDs(nodes []treeNode) []string {
	var out []string
	seen := map[treeNode]bool{}
	var walk func(n treeNode)
	walk = func(n treeNode) {
		if seen[n] {
			return
		}
		seen[n] = true
		if n.kind == hostNode {
			out = append(out, n.id)
		}
		for _, k := range t.kids[n] {
			walk(k)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return out
}

// outermost drops the nodes that are inside another of nodes: moving or deleting a folder takes them along.
func (t *hostTree) outermost(nodes []treeNode) []treeNode {
	var out []treeNode
	for _, n := range nodes {
		if !slices.ContainsFunc(nodes, func(o treeNode) bool { return o != n && t.under(n, o) }) {
			out = append(out, n)
		}
	}
	return out
}

// Locations of the manager's left column, besides "" (全部主机), recentFolder and spaceRoot+ID.
const (
	favoriteFolder = "\x00favorites"
	localFolder    = "\x00local"
	pagePrefix     = "\x00page:" // a managerKeys… page
	syncLocation   = "\x00sync"  // opens the sync settings
)

// treeRoots are the tree's top rows for the chosen location.
func (a *App) treeRoots() []treeNode {
	h := &a.hosts
	t := &h.tree
	switch {
	case h.searching():
	case h.folder == recentFolder:
		return nodesOf(a.hostsByID(h.recent))
	case h.folder == favoriteFolder:
		var out []model.Connection
		for _, cc := range a.Data.Connections {
			if cc.Favorite && !cc.Deleted {
				out = append(out, cc)
			}
		}
		return nodesOf(out)
	case h.folder == localFolder:
		return t.kids[treeNode{scopeNode, model.LocalScope}]
	case h.folder != "":
		id, _ := cutSpace(h.folder)
		return t.kids[treeNode{scopeNode, id}]
	}
	if len(t.scopes) == 1 {
		return t.kids[treeNode{scopeNode, model.LocalScope}]
	}
	var out []treeNode
	for _, s := range t.scopes {
		out = append(out, treeNode{scopeNode, s})
	}
	return out
}

func nodesOf(hosts []model.Connection) []treeNode {
	out := make([]treeNode, len(hosts))
	for i, cc := range hosts {
		out[i] = treeNode{hostNode, cc.ID}
	}
	return out
}

func (h *hostsState) searching() bool { return strings.TrimSpace(h.filter) != "" }

// flat reports a location that lists hosts without their folders.
func (h *hostsState) flat() bool {
	return !h.searching() && (h.folder == recentFolder || h.folder == favoriteFolder)
}

// rows is the outline the manager shows: the search's while there is one, so that what a search opens
// and closes leaves the user's own tree as it was.
func (h *hostsState) rows() *ui.OutlineState[treeNode] {
	if h.searching() {
		return &h.found
	}
	return &h.outline
}

// search finds the hosts that match and the folders named so, and opens the way to each.
func (a *App) search() {
	h := &a.hosts
	if !h.searching() {
		was := h.foundFor != ""
		h.foundFor = ""
		if was && h.tree.has(h.selected) && h.picked.Has(h.selected) && a.inLocation(h.selected) {
			a.showNode(h.selected) // what the search was for stays in sight, where it belongs
		}
		return
	}
	if h.foundFor == h.filter && !h.stale {
		return
	}
	again, had := h.foundFor == h.filter, h.shown // the data changed under the same search
	h.foundFor, h.stale = h.filter, false
	t := &h.tree
	if !again {
		h.found = ui.OutlineState[treeNode]{}
	}
	h.shown, h.whole, h.hits = map[treeNode]bool{}, map[treeNode]bool{}, map[treeNode]int{}
	reveal := func(n treeNode) {
		h.shown[n] = true
		for up, ok := t.parent[n]; ok; up, ok = t.parent[up] {
			h.shown[up] = true
			if !again || !had[up] { // one the user closed stays so
				h.found.Open.Add(up)
			}
		}
	}
	for id, cc := range t.hosts {
		if a.matches(cc) {
			reveal(treeNode{hostNode, id})
		}
	}
	// A folder found by its name shows all it holds, for the user to open.
	var all func(n treeNode)
	all = func(n treeNode) {
		h.shown[n] = true
		h.whole[n] = n.kind != hostNode
		for _, k := range t.kids[n] {
			all(k)
		}
	}
	q := strings.ToLower(strings.TrimSpace(h.filter))
	for id, f := range t.names {
		if n := (treeNode{folderNode, id}); strings.Contains(strings.ToLower(f.Name), q) {
			reveal(n)
			all(n)
		}
	}
	for id := range t.hosts {
		if n := (treeNode{hostNode, id}); h.shown[n] {
			for up, ok := t.parent[n]; ok; up, ok = t.parent[up] {
				h.hits[up]++
			}
		}
	}
}

// onlyFound leaves out, of several rows of a search, the folders that only lead to what was found: a range
// or Cmd+A takes them along, and acting on them would reach hosts the search does not show.
func (h *hostsState) onlyFound(nodes []treeNode) []treeNode {
	if !h.searching() || len(nodes) < 2 {
		return nodes
	}
	return slices.DeleteFunc(nodes, func(n treeNode) bool { return n.kind != hostNode && !h.whole[n] })
}

// countIn is the number shown beside a folder or scope: its hosts, in a search those found.
func (h *hostsState) countIn(n treeNode) int {
	if h.searching() {
		return h.hits[n]
	}
	return h.tree.count[n]
}

// treeKids are the children of n the outline shows.
func (a *App) treeKids(n treeNode) []treeNode {
	h := &a.hosts
	kids := h.tree.kids[n]
	if !h.searching() {
		return kids
	}
	var out []treeNode
	for _, k := range kids {
		if h.shown[k] {
			out = append(out, k)
		}
	}
	return out
}

// foldFrom is the number of hosts from which folders start closed, so that the manager opens on the
// folders' names rather than on a list many screens long.
const foldFrom = 50

// keepOpen opens or closes folders the tree has not shown before, as the profile says or by foldFrom, and
// saves which are open once the user changed that.
func (a *App) keepOpen() {
	h := &a.hosts
	if h.folds == nil {
		h.folds, h.known = map[treeNode]bool{}, map[treeNode]bool{}
		for line := range strings.SplitSeq(a.P.UIState("treeFolds"), "\n") {
			if len(line) > 2 {
				h.folds[treeNode{line[0], line[2:]}] = line[1] == '+'
			}
		}
	}
	changed := false
	each := func(n treeNode) {
		if !h.known[n] {
			h.known[n] = true
			if _, kept := h.folds[n]; !kept {
				h.folds[n] = n.kind == scopeNode || len(h.tree.hosts) < foldFrom
			}
			if h.folds[n] {
				h.outline.Open.Add(n)
			}
			return
		}
		if open := h.outline.Open.Has(n); open != h.folds[n] {
			h.folds[n] = open
			changed = true
		}
	}
	for _, s := range h.tree.scopes {
		each(treeNode{scopeNode, s})
	}
	for id := range h.tree.names {
		each(treeNode{folderNode, id})
	}
	if !changed {
		return
	}
	var lines []string
	for n, open := range h.folds {
		if h.tree.has(n) {
			mark := "-"
			if open {
				mark = "+"
			}
			lines = append(lines, string(n.kind)+mark+n.id)
		}
	}
	slices.Sort(lines)
	a.report(a.P.SaveUIState("treeFolds", strings.Join(lines, "\n")), "")
}

// Choosing rows.

// pickedNodes are the rows picked that still show, in their order.
func (a *App) pickedNodes() []treeNode {
	h := &a.hosts
	if h.picked.Len() == 0 {
		return nil
	}
	roots := map[treeNode]bool{}
	for _, n := range a.treeRoots() {
		roots[n] = true
	}
	rows := h.rows()
	var out []treeNode
	for i := range rows.Rows() {
		if n := rows.Item(i); h.picked.Has(n) && h.tree.has(n) && h.shows(n, roots) {
			out = append(out, n)
		}
	}
	return h.onlyFound(out)
}

// shows reports whether the tree of roots has a row for n now. The outline's own rows are those it last
// built, which may be another place's or from before the data changed.
func (h *hostsState) shows(n treeNode, roots map[treeNode]bool) bool {
	if h.searching() && !h.shown[n] {
		return false
	}
	for !roots[n] {
		up, ok := h.tree.parent[n]
		if !ok || !h.rows().Open.Has(up) {
			return false
		}
		n = up
	}
	return true
}

// shownNode is the node the card shows and 新建 goes by: the one last chosen, or when that is hidden the
// first still in sight.
func (a *App) shownNode() (treeNode, bool) {
	h := &a.hosts
	if h.reveal != (treeNode{}) && h.tree.has(h.reveal) {
		return h.reveal, true
	}
	picked := a.pickedNodes()
	if len(picked) == 0 {
		return treeNode{}, false
	}
	if slices.Contains(picked, h.selected) {
		return h.selected, true
	}
	return picked[0], true
}

// chooseNode shows n in the right column, which closes the form there. With unsaved edits in it, the tree
// keeps the choice it had until the user agrees to drop them.
func (a *App) chooseNode(n treeNode) {
	h := &a.hosts
	if !h.editor.dirty() {
		h.selected, h.editor.open = n, false
		return
	}
	picked := slices.Collect(h.picked.All())
	a.pickOnly(h.selected)
	a.confirmDiscard(func() {
		h.selected, h.editor.open = n, false
		a.pickOnly(n)
		for _, k := range picked {
			h.picked.Add(k)
		}
	})
}

// pickOnly makes n the one row chosen, or none when the tree does not show it.
func (a *App) pickOnly(n treeNode) {
	h := &a.hosts
	h.picked.Clear()
	h.chosen, h.cursor = -1, n
	rows := h.rows()
	for i := range rows.Rows() {
		if rows.Item(i) == n {
			h.chosen = i
			h.picked.Add(n)
			return
		}
	}
}

// unpick leaves no row chosen, which closes the right column.
func (a *App) unpick() {
	h := &a.hosts
	h.picked.Clear()
	h.chosen, h.selected, h.cursor = -1, treeNode{}, treeNode{}
}

// showNode opens the folders around n and, once the tree is built with them, chooses it and scrolls to it.
func (a *App) showNode(n treeNode) {
	h := &a.hosts
	open := func() {
		for up, ok := h.tree.parent[n]; ok; up, ok = h.tree.parent[up] {
			h.rows().Open.Add(up)
		}
	}
	a.keepOpen() // so that a folder seen for the first time does not count as closed by the user
	a.search()
	open()
	top := func() bool { return h.searching() && h.shown[n] || !h.searching() && a.inLocation(n) }
	if !top() {
		h.filter, h.folder = "", ""
		open()
	}
	h.selected = n
	h.reveal = n
}

// inLocation reports whether the chosen location holds n.
func (a *App) inLocation(n treeNode) bool {
	for _, r := range a.treeRoots() {
		if a.hosts.tree.under(n, r) {
			return true
		}
	}
	return false
}

// Moving rows.

// treeDrag is rows of the tree being dragged, of one scope.
type treeDrag struct {
	nodes []treeNode
	scope string
	mixed bool // rows of several scopes, which nothing takes together
}

func (a *App) dragRows(rows []int) any {
	h := &a.hosts
	out := h.rows()
	var d treeDrag
	for _, i := range rows {
		n := out.Item(i)
		scope := h.tree.scope(n)
		if n.kind == scopeNode || !h.tree.has(n) || a.readOnly(scope) {
			return nil
		}
		d.mixed = d.mixed || d.scope != "" && d.scope != scope
		d.scope = scope
		d.nodes = append(d.nodes, n)
	}
	if len(d.nodes) == 0 {
		return nil
	}
	d.nodes = h.tree.outermost(h.onlyFound(d.nodes))
	if len(d.nodes) == 0 {
		return nil
	}
	return d
}

// into is where a drop on n goes: the folder or scope itself, or the folder around a host.
func (a *App) into(n treeNode) treeNode {
	if n.kind == hostNode {
		return a.hosts.tree.parent[n]
	}
	return n
}

// takes reports whether dropping d into n would change anything there.
func (a *App) takes(d treeDrag, n treeNode) bool {
	t := &a.hosts.tree
	if a.readOnly(t.scope(n)) {
		return false
	}
	if d.mixed || d.scope != t.scope(n) { // moveNodes says what becomes of it
		return true
	}
	return !slices.ContainsFunc(d.nodes, func(k treeNode) bool { return t.under(n, k) }) &&
		slices.ContainsFunc(d.nodes, func(k treeNode) bool { return t.parent[k] != n })
}

// dropTarget makes e take rows dragged onto it, into node n, and reports whether some are over it.
func (a *App) dropTarget(e ui.Element, n treeNode) bool {
	over := false
	if d, ok := ui.DragOver[treeDrag](e); ok {
		over = a.takes(d, n)
	}
	if d, ok := ui.Drop[treeDrag](e); ok && a.takes(d, n) {
		a.later(func() { a.moveNodes(d.nodes, n) })
	}
	return over
}

// moveNodes moves hosts and folders into folder or scope n, and within a scope offers to undo it: a drag is
// easily let go in the wrong place.
func (a *App) moveNodes(nodes []treeNode, n treeNode) {
	t := &a.hosts.tree
	nodes = slices.DeleteFunc(t.outermost(nodes), func(k treeNode) bool { return !t.has(k) || t.parent[k] == n })
	if len(nodes) == 0 {
		return
	}
	origin, one, ro := a.scopeOf(nodes)
	scope := t.scope(n)
	switch {
	case !one:
		a.toast("所选内容不在同一个位置，请分开移动")
		return
	case ro || a.readOnly(scope): // changed since the menu opened
		a.toast("这个空间只能查看")
		return
	case origin != scope:
		a.moveAcross(nodes, n)
		return
	}
	from := map[treeNode][]treeNode{}
	for _, k := range nodes {
		from[t.parent[k]] = append(from[t.parent[k]], k)
	}
	name := a.nodeName(nodes[0])
	if len(nodes) > 1 {
		name = fmt.Sprintf("%d 项", len(nodes))
	}
	if e := a.move(nodes, n); e != nil {
		a.fail(e)
		return
	}
	a.hosts.outline.Open.Add(n)
	a.reload()
	a.log("已移动 " + name + " 到 " + a.nodeName(n))
	a.addToast(ui.Toast{Title: "已移动 " + clip(name, 30) + " 到「" + clip(a.nodeName(n), 20) + "」", Action: "撤销", OnAction: func() {
		for up, ks := range from { // one that fails leaves the others to go back
			if !a.hosts.tree.has(up) {
				up = treeNode{scopeNode, scope} // deleted meanwhile
			}
			if e := a.move(slices.DeleteFunc(ks, func(k treeNode) bool { return !a.hosts.tree.has(k) }), up); e != nil {
				a.fail(e)
			}
		}
		a.reload()
	}})
}

func (a *App) move(nodes []treeNode, n treeNode) error {
	var hosts, folders []string
	for _, k := range nodes {
		if k.kind == hostNode {
			hosts = append(hosts, k.id)
		} else {
			folders = append(folders, k.id)
		}
	}
	into := ""
	if n.kind == folderNode {
		into = n.id
	}
	return a.P.MoveItems(hosts, folders, into)
}

func (a *App) nodeName(n treeNode) string {
	t := &a.hosts.tree
	switch n.kind {
	case hostNode:
		return t.hosts[n.id].Name
	case folderNode:
		return t.names[n.id].Name
	}
	return a.scopeName(n.id)
}

// springOpen opens a closed folder that rows are held over, as Finder does, so that they reach one inside.
func (a *App) springOpen(c *ui.Context, n treeNode, over bool) {
	const hold = 700 * time.Millisecond
	h := &a.hosts
	switch {
	case !over:
		if h.spring == n {
			h.spring = treeNode{}
		}
	case h.spring != n:
		h.spring, h.springAt = n, time.Now()
		c.After(hold)
	case time.Since(h.springAt) >= hold:
		h.rows().Open.Add(n)
		c.Invalidate() // its rows come with the next frame, also while the pointer rests
	default:
		c.After(hold - time.Since(h.springAt))
	}
}

// deleteNodes moves hosts to the recycle bin; with folders among them it asks first, as those do not come back.
func (a *App) deleteNodes(nodes []treeNode) {
	t := &a.hosts.tree
	nodes = t.outermost(nodes)
	var folders, loose []string
	for _, n := range nodes {
		if n.kind == folderNode {
			folders = append(folders, n.id)
		} else if n.kind == hostNode {
			loose = append(loose, n.id)
		}
	}
	if len(folders) == 0 {
		a.trashHosts(a.hostsByID(loose))
		return
	}
	title := "删除文件夹「" + t.names[folders[0]].Name + "」？"
	if len(folders) > 1 {
		title = fmt.Sprintf("删除 %d 个文件夹？", len(folders))
	}
	message := "文件夹里没有主机，删除后无法恢复。"
	if n := len(t.hostIDs(nodes)); n > 0 {
		message = fmt.Sprintf("%d 个主机会移入回收站，恢复后回到顶层。文件夹和子文件夹直接删除，无法恢复。", n)
	}
	if t.scope(nodes[0]) != model.LocalScope {
		message += "其他设备和能看到这个空间的人也会同步删除。"
	}
	remove := func() {
		if e := a.P.DeleteFolders(folders); e != nil {
			a.fail(e)
			return
		}
		a.unpick()
		if len(loose) > 0 {
			a.trashHosts(a.hostsByID(loose)) // read now: a sync may have changed them behind the dialog
		}
		a.reload()
		a.toast("已删除文件夹")
	}
	a.leaveForm(t.hostIDs(nodes), func() { a.later(func() { a.confirmDanger(title, message, "删除文件夹", remove) }) })
}
