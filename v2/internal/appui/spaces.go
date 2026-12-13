package appui

import (
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Sync spaces: hosts, folders and the rest carry their space's ID as scope. The device's own records
// are model.LocalScope. A member sees shared spaces read-only: they can connect, or copy to 本机.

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
	for _, sp := range a.Data.Spaces {
		if sp.ID == id {
			return sp, true
		}
	}
	return storage.SyncSpace{}, false
}

// readOnly reports whether records of scope may only be read here.
func (a *App) readOnly(scope string) bool {
	sp, ok := a.space(scope)
	return ok && !sp.Writable
}

// scopeOf is the scope of a folder ("" for the root of 本机).
func (a *App) folderScope(folder string) string {
	for _, f := range a.Data.Folders {
		if f.ID == folder {
			return f.ScopeID()
		}
	}
	return model.LocalScope
}

// chosenScope is the scope the manager's tree has chosen: a space's root or a folder's scope.
func (a *App) chosenScope() string {
	if id, ok := cutSpace(a.hosts.folder); ok {
		return id
	}
	if a.hosts.folder == "" || a.hosts.folder == recentFolder {
		return model.LocalScope
	}
	return a.folderScope(a.hosts.folder)
}

func cutSpace(v string) (string, bool) {
	if len(v) > len(spaceRoot) && v[:len(spaceRoot)] == spaceRoot {
		return v[len(spaceRoot):], true
	}
	return "", false
}

func (a *App) spaceCount(id string) int {
	n := 0
	for _, cc := range a.Data.Connections {
		if !cc.Deleted && cc.ScopeID() == id {
			n++
		}
	}
	return n
}

func readOnlyTag(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, "只读").FontSize(11).TextColor(t.TextMuted).Padding(0, 6).Radius(8).Border(1, t.Border).Tooltip("共享空间只有管理员能修改，你可以连接其中的主机")
}

// inPickScope keeps the pickers of a form to its record's scope: a record may only refer to records of
// its own (the store refuses the rest). pickScope is set while such a form builds.
func (a *App) inPickScope(m model.Meta) bool {
	return a.pickScope == "" || m.ScopeID() == a.pickScope
}

// scopeName names a scope for the host card: 本机, or the space.
func (a *App) scopeName(scope string) string {
	if sp, ok := a.space(scope); ok {
		return spaceName(sp)
	}
	return "本机"
}

// copyMenu offers to copy host cc into the device's own hosts or another writable space.
func (a *App) copyMenu(m *ui.Menu, cc model.Connection) {
	if len(a.Data.Spaces) == 0 {
		return
	}
	m.Submenu("复制到", func(m *ui.Menu) {
		if cc.ScopeID() != model.LocalScope && m.Item("本机").Chosen() {
			a.later(func() { a.copyHosts(model.LocalScope, []string{cc.ID}) })
		}
		for _, sp := range a.Data.Spaces {
			if !sp.Writable || sp.ID == cc.ScopeID() {
				continue
			}
			if m.Item(spaceName(sp)).ID(sp.ID).Chosen() {
				a.later(func() { a.copyHosts(sp.ID, []string{cc.ID}) })
			}
		}
	})
}

func (a *App) copyHosts(dst string, ids []string) {
	e := a.P.SyncCopy(dst, ids)
	a.report(e, "已复制到"+a.scopeName(dst))
	a.reload()
}

// spaceMenu is a writable space's context menu in the tree.
func (a *App) spaceMenu(e ui.Element, sp storage.SyncSpace) {
	e.ContextMenu(func(m *ui.Menu) {
		if m.Item("在此新建主机…").Chosen() {
			a.later(func() { a.newHost(spaceRoot + sp.ID) })
		}
		if m.Item("新建分组…").Chosen() {
			a.later(func() { a.editFolder(model.Folder{Meta: model.Meta{Scope: sp.ID}}) })
		}
	})
}
