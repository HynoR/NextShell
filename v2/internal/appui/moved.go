package appui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Moves between 本机 and the sync spaces. The records get new IDs there (see storage.MoveToScope), so what
// this window remembers by ID follows them.

// moveAcross moves nodes, all of one scope, into folder or scope n of another. It asks first when others
// lose or gain them by it, or when it puts many on the server.
func (a *App) moveAcross(nodes []treeNode, n treeNode) {
	t := &a.hosts.tree
	from, to := t.scope(nodes[0]), t.scope(n)
	what, where := a.nodesName(nodes), a.scopeName(to)
	run := func() { a.moveToScope(nodes, n, what) }
	var why []string
	if sp, ok := a.space(from); ok {
		why = append(why, leaving(sp, "它们"))
	}
	sp, ok := a.space(to)
	hosts := len(t.hostIDs(nodes))
	switch {
	case ok && !sp.Personal:
		why = append(why, "能看到「"+where+"」的人都会得到这些主机，以及保存的密码和密钥。")
	case ok && (hosts > askFrom || len(why) > 0):
		why = append(why, "用到的密钥、密码和代理会一起移动，并保存到同步服务器。服务器能读取这些数据。")
	}
	if len(why) == 0 {
		run()
		return
	}
	a.confirm("移到「"+where+"」？", what+"会移到「"+where+"」。"+strings.Join(why, ""), "移动", run)
}

// leaving says who loses what is moved out of sp; it is the word for that.
func leaving(sp storage.SyncSpace, it string) string {
	if sp.Personal {
		return "移动后，" + it + "会从你的其他设备上消失。"
	}
	return "移动后，能看到「" + spaceName(sp) + "」的人都会失去" + it + "。"
}

// moveSnippet moves v to scope to. It asks first when others lose or gain it by it, as for hosts.
func (a *App) moveSnippet(v model.Command, to string) {
	what, where := "片段「"+clip(v.Name, 30)+"」", a.scopeName(to)
	run := func() {
		id, e := a.P.MoveCommand(to, v.ID)
		if e != nil {
			a.fail(e)
			a.reload()
			return
		}
		if a.snippets.selected == v.ID {
			a.snippets.selected = id
		}
		if b := a.cmdbar.snippet; b != nil && b.ID == v.ID {
			b.ID = id
		}
		a.reload()
		a.toast("已移动" + what + "到「" + clip(where, 20) + "」")
	}
	why := ""
	if sp, ok := a.space(v.ScopeID()); ok {
		why = leaving(sp, "它")
	}
	if sp, ok := a.space(to); ok && !sp.Personal {
		why += "能看到「" + where + "」的人都会得到这个片段。"
	}
	if why == "" {
		run()
		return
	}
	a.confirm("移到「"+where+"」？", what+"会移到「"+where+"」。"+why, "移动", run)
}

// askFrom is the number of hosts from which a move into the personal space asks first.
const askFrom = 20

// moveAllToPersonal moves everything 本机 has into the personal space, once the user agrees.
func (a *App) moveAllToPersonal() {
	t := &a.hosts.tree
	local := treeNode{scopeNode, model.LocalScope}
	sp, ok := a.personalSpace()
	if !ok || t.count[local] == 0 {
		return
	}
	folders := 0
	for _, f := range t.names {
		if f.ScopeID() == model.LocalScope {
			folders++
		}
	}
	what := countText(t.count[local], folders)
	a.confirm("全部移到个人空间？", what+"会从「本机」移到「个人空间」，同步到你登录了同一账号的其他设备。\n\n用到的密钥、密码和代理会一起移动，并保存到同步服务器。服务器能读取这些数据。", "全部移动", func() {
		nodes := slices.Clone(t.kids[local]) // as it is now: a sync may have changed it behind the dialog
		if len(nodes) > 0 {
			a.moveToScope(nodes, treeNode{scopeNode, sp.ID}, what)
		}
	})
}

func (a *App) moveToScope(nodes []treeNode, n treeNode, what string) {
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
	where := a.nodeName(n)
	m, e := a.P.MoveToScope(a.hosts.tree.scope(n), into, hosts, folders)
	if e != nil {
		a.fail(e)
		a.reload() // what changed behind the choice, if that is why
		return
	}
	a.hosts.outline.Open.Add(n)
	a.renamed(m.IDs)
	// No undo: what was moved may have merged with what was there, and other devices see it already.
	a.toast("已移动" + gap(what) + "到「" + clip(where, 20) + "」" + mergedText(m))
}

// mergedText says why fewer hosts arrived than were moved.
func mergedText(m storage.Moved) string {
	if m.Merged == 0 {
		return ""
	}
	return fmt.Sprintf("，其中 %d 个那里已有，没有重复添加", m.Merged)
}

// gap sets what off from the character before it when it starts with a number.
func gap(what string) string {
	if what != "" && what[0] >= '0' && what[0] <= '9' {
		return " " + what
	}
	return what
}

func countText(hosts, folders int) string {
	switch {
	case folders == 0:
		return fmt.Sprintf("%d 个主机", hosts)
	case hosts == 0:
		return fmt.Sprintf("%d 个文件夹", folders)
	}
	return fmt.Sprintf("%d 个主机和 %d 个文件夹", hosts, folders)
}

// nodesName names what is moved: the one by its name, several by their number.
func (a *App) nodesName(nodes []treeNode) string {
	t := &a.hosts.tree
	if len(nodes) == 1 {
		name := "「" + clip(a.nodeName(nodes[0]), 30) + "」"
		if nodes[0].kind == hostNode {
			return "主机" + name
		}
		return fmt.Sprintf("文件夹%s（%d 个主机）", name, t.count[nodes[0]])
	}
	folders := 0
	var walk func(n treeNode)
	walk = func(n treeNode) {
		if n.kind == folderNode {
			folders++
		}
		for _, k := range t.kids[n] {
			walk(k)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return countText(len(t.hostIDs(nodes)), folders)
}

func (a *App) personalSpace() (storage.SyncSpace, bool) {
	return find(a.Data.Spaces, func(sp storage.SyncSpace) bool { return sp.Personal && sp.Writable })
}

// renamed reloads the data and gives everything that remembers records by ID the ones they have now.
func (a *App) renamed(ids map[string]string) {
	if len(ids) == 0 {
		a.reload()
		return
	}
	now := func(id string) string {
		if v := ids[id]; v != "" {
			return v
		}
		return id
	}
	node := func(n treeNode) treeNode { return treeNode{n.kind, now(n.id)} }
	flags := func(m map[string]bool) {
		for _, id := range keysIn(m, ids) {
			m[ids[id]] = m[ids[id]] || m[id]
			delete(m, id)
		}
	}

	// The profile's own notes: recent hosts, the tabs of the last run, the last login used, the open folders.
	for _, key := range []string{"recent", "tabs", "lastAuth", "treeFolds"} {
		old := a.P.UIState(key)
		lines := strings.Split(old, "\n")
		for i, line := range lines {
			if key == "treeFolds" && len(line) > 2 {
				lines[i] = line[:2] + now(line[2:])
			} else {
				lines[i] = now(line)
			}
		}
		if s := strings.Join(lines, "\n"); s != old {
			a.report(a.P.SaveUIState(key, s), "")
		}
	}

	h := &a.hosts
	var recent []string
	for _, id := range h.recent {
		if id = now(id); !slices.Contains(recent, id) { // two that merged are one
			recent = append(recent, id)
		}
	}
	h.recent = recent
	flags(h.connecting)
	flags(h.failed)
	if h.run != nil {
		flags(h.run.waiting)
		for i, id := range h.run.order {
			h.run.order[i] = now(id)
		}
		for i := range h.run.failed {
			h.run.failed[i].id = now(h.run.failed[i].id)
		}
	}
	for i := range a.attempts {
		a.attempts[i].key = now(a.attempts[i].key)
	}
	if r := a.tabs.restore; r != nil {
		for i, id := range r.waiting {
			r.waiting[i] = now(id)
		}
	}
	flags(h.records.trashPicked)
	for i, id := range h.batch.ids {
		h.batch.ids[i] = now(id)
	}
	for _, m := range []map[treeNode]bool{h.folds, h.known} {
		for n, v := range m {
			if k := node(n); k != n {
				if _, there := m[k]; !there { // a folder merged into keeps its own
					m[k] = v
				}
				delete(m, n)
			}
		}
	}
	for _, sel := range []*ui.Selection[treeNode]{&h.outline.Open, &h.found.Open, &h.picked} {
		for _, n := range slices.Collect(sel.All()) {
			if k := node(n); k != n {
				sel.Remove(n)
				sel.Add(k)
			}
		}
	}
	h.selected, h.cursor, h.reveal = node(h.selected), node(h.cursor), node(h.reveal)
	for old, v := range a.monitor.hosts {
		if k := now(old); k != old {
			a.monitor.hosts[k] = v
			delete(a.monitor.hosts, old)
		}
	}

	a.reload()
	follow := func(cc model.Connection) model.Connection { return a.follow(cc, now) }
	for _, s := range a.Tabs {
		s.Connection = follow(s.Connection)
	}
	h.retry.host = follow(h.retry.host)
	if e := &h.editor; e.open {
		e.edit = follow(e.edit)
		if e.orig != nil {
			e.orig.edit = follow(e.orig.edit)
		}
	}
}

// follow is cc, a copy made before records moved, as it has to be now to connect or be saved: with the
// new IDs and scope, and for a key, credential or proxy that stayed behind the one the host has there.
func (a *App) follow(cc model.Connection, now func(string) string) model.Connection {
	id, folder := cc.ID, cc.FolderID
	cc = cc.Renamed(now)
	live, ok := a.host(cc.ID)
	switch {
	case ok && cc.ID != id:
		cc.Meta = live.Meta
	case cc.ID == "" && cc.FolderID != folder: // a new host, for a folder that moved
		cc.Meta.Scope = a.hosts.tree.names[cc.FolderID].ScopeID()
	default:
		return cc
	}
	scope := cc.ScopeID()
	if k, there := a.key(cc.KeyID); there && k.ScopeID() != scope {
		cc.KeyID = live.KeyID
	}
	if cr, there := a.credential(cc.CredentialID); there && cr.ScopeID() != scope {
		cc.CredentialID = live.CredentialID
	}
	if p, there := find(a.Data.Proxies, func(p model.Proxy) bool { return p.ID == cc.ProxyID }); there && p.ScopeID() != scope {
		cc.ProxyID = live.ProxyID
	}
	return cc
}

// keysIn are the keys of m that ids renames.
func keysIn(m map[string]bool, ids map[string]string) []string {
	var out []string
	for id := range m {
		if ids[id] != "" {
			out = append(out, id)
		}
	}
	return out
}
