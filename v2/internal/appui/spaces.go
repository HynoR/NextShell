package appui

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Sync spaces: hosts, folders and the rest carry their space's ID as scope. The device's own records
// are model.LocalScope. A member sees shared spaces read-only: they can connect, or copy to 本机. Between the
// writable ones and 本机 hosts are moved (moved.go) or copied.

// spaceRoot is the manager tree's value for "everything in a space".
const spaceRoot = "space:"

func spaceName(sp storage.SyncSpace) string {
	if sp.Personal {
		return "个人空间"
	}
	return sp.Name
}

func spaceIcon(sp storage.SyncSpace) string {
	if sp.Personal {
		return "lock"
	}
	return "users"
}

func (a *App) space(id string) (storage.SyncSpace, bool) {
	return find(a.Data.Spaces, func(sp storage.SyncSpace) bool { return sp.ID == id })
}

// readOnly reports whether records of scope may only be read here.
func (a *App) readOnly(scope string) bool {
	sp, ok := a.space(scope)
	return ok && !sp.Writable
}

// target is where 新建 puts a record: the folder or space chosen in the tree, or the folder around the host
// chosen, else the place chosen on the left.
func (a *App) target() (scope, folder string) {
	h := &a.hosts
	n, ok := a.shownNode()
	if !ok {
		n, _ = a.homeNode()
	}
	if n = a.into(n); n.kind == folderNode {
		folder = n.id
	}
	return h.tree.scope(n), folder
}

func cutSpace(v string) (string, bool) {
	id, ok := strings.CutPrefix(v, spaceRoot)
	return id, ok && id != ""
}

// inPickScope keeps the pickers of a form to its record's scope: a record may only refer to records of
// its own (the store refuses the rest). pickScope is set while such a form builds.
func (a *App) inPickScope(m model.Meta) bool {
	return a.pickScope == "" || m.ScopeID() == a.pickScope
}

// mixedScopes is the pickScope of hosts that are not all of one scope: no record is in it.
const mixedScopes = "\x00mixed"

// commonScope is the scope the hosts cs share, or mixedScopes.
func commonScope(cs []model.Connection) string {
	for _, cc := range cs {
		if cc.ScopeID() != cs[0].ScopeID() {
			return mixedScopes
		}
	}
	if len(cs) == 0 {
		return model.LocalScope
	}
	return cs[0].ScopeID()
}

// scopeName names a scope for the host card: 本机, or the space.
func (a *App) scopeName(scope string) string {
	if sp, ok := a.space(scope); ok {
		return spaceName(sp)
	}
	return "本机"
}

// copyMenu offers to copy hosts into the device's own or another writable space. Those already there are
// left out.
func (a *App) copyMenu(m *ui.Menu, hosts []string) {
	if len(a.Data.Spaces) == 0 || len(hosts) == 0 {
		return
	}
	m.Submenu("复制到", func(m *ui.Menu) {
		offer := func(name, scope string) {
			if from := a.notIn(scope, hosts); len(from) > 0 && m.Item(name).ID(scope).Chosen() {
				a.later(func() { a.copyHosts(scope, from) })
			}
		}
		offer("本机", model.LocalScope)
		for _, sp := range a.Data.Spaces {
			if sp.Writable {
				offer(spaceName(sp), sp.ID)
			}
		}
	})
}

// notIn are the hosts that are not in scope.
func (a *App) notIn(scope string, hosts []string) []string {
	return slices.DeleteFunc(slices.Clone(hosts), func(id string) bool {
		cc := a.hosts.tree.hosts[id]
		return cc.ScopeID() == scope
	})
}

func (a *App) copyHosts(dst string, ids []string) {
	e := a.P.SyncCopy(dst, ids)
	a.report(e, "已复制到"+a.scopeName(dst))
	a.reload()
}

// spaceMenu is a writable space's context menu on the left.
func (a *App) spaceMenu(e ui.Element, sp storage.SyncSpace) {
	e.ContextMenu(func(m *ui.Menu) { a.scopeMenu(m, sp.ID) })
}

func (a *App) scopeMenu(m *ui.Menu, scope string) {
	if m.Item("在此新建主机…").Chosen() {
		a.later(func() { a.newHostIn(scope, "") })
	}
	if m.Item("新建文件夹…").Chosen() {
		a.later(func() { a.editFolder(model.Folder{Meta: model.Meta{Scope: scope}}) })
	}
}
