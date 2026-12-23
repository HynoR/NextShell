package appui

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// The recycle bin: a page of the connection manager, a table like its keys, proxies and credentials.

// deletedHosts are the hosts in the recycle bin, and those of them picked. A space's bin comes with its sync:
// what is in one that may only be read shows, but cannot be picked.
func (a *App) deletedHosts() (deleted, picked []model.Connection) {
	if a.hosts.records.trashPicked == nil {
		a.hosts.records.trashPicked = map[string]bool{}
	}
	for _, cc := range a.Data.Connections {
		if cc.Deleted {
			deleted = append(deleted, cc)
			if a.hosts.records.trashPicked[cc.ID] && !a.readOnly(cc.ScopeID()) {
				picked = append(picked, cc)
			}
		}
	}
	return deleted, picked
}

// trashActions are what can be done with the whole bin: choose all, bring the picked hosts back, empty it.
func (a *App) trashActions(c *ui.Context, deleted, picked []model.Connection) {
	selectAll(c, deleted, a.hosts.records.trashPicked)
	ui.Spacer(c).Grow(1)
	if len(picked) > 0 && ui.Button(c, fmt.Sprintf("恢复所选 %d 个", len(picked))).Clicked() {
		for i := range picked {
			picked[i].Deleted = false
		}
		e := a.P.SaveConnections(picked, nil)
		if e == nil {
			for _, cc := range picked {
				delete(a.hosts.records.trashPicked, cc.ID)
			}
		}
		a.report(e, fmt.Sprintf("已恢复 %d 个主机", len(picked)))
		a.reload()
	}
	a.emptyTrashButton(c, deleted)
}

// trashToolbar is the recycle bin's toolbar, in the manager's title strip.
func (a *App) trashToolbar(c *ui.Context) {
	if deleted, picked := a.deletedHosts(); len(deleted) > 0 {
		a.trashActions(c, deleted, picked)
	}
}

// trashPage is the manager's recycle bin: a table of the deleted hosts, as the other pages' records.
func (a *App) trashPage(c *ui.Context) {
	t := c.Theme()
	r := &a.hosts.records
	deleted, _ := a.deletedHosts()
	ui.Column(c).Grow(1).FillWidth().MinHeight(0).Background(a.content(t)).Children(func() {
		if len(deleted) == 0 {
			kit.EmptyStateWith(c, "trash", "回收站为空", "删除的主机会先放在这里", nil)
			return
		}
		r.trashList.Key = func(i int) any { return deleted[i].ID }
		r.trashList.Label = func(i int) string { return deleted[i].Name }
		cols := []ui.TableColumn{{ID: "pick", Width: 36, Fixed: true}, {Title: "名称"}, {Title: "登录"}, {ID: "actions", Width: 170, Align: ui.End, Fixed: true}}
		ui.Table(c.Key("trash"), &r.trashList, cols, len(deleted), func(row, col int) {
			cc := deleted[row]
			switch col {
			case 0:
				ro := a.readOnly(cc.ScopeID())
				on := a.hosts.records.trashPicked[cc.ID] && !ro
				if ui.Checkbox(c, &on, "").Label("选择 " + cc.Name).Disabled(ro).Changed() {
					a.hosts.records.trashPicked[cc.ID] = on
				}
			case 1:
				ui.Text(c, cc.Name).SingleLine()
			case 2:
				kit.Faint(c, a.login(cc), false) // who it connects as: its credential's user, not the host's own
			default:
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() { a.trashRowActions(c, cc) })
			}
		}).Grow(1).FillWidth()
	})
}

// trashRowActions bring one deleted host back, or delete it for good.
func (a *App) trashRowActions(c *ui.Context, cc model.Connection) {
	if kit.Ghost(c, "恢复", "").Clicked() {
		cc.Deleted = false
		a.report(a.P.SaveConnection(cc, nil), "已恢复："+cc.Name)
		a.reload()
	}
	if kit.DangerGhost(c, "永久删除").Clicked() {
		a.confirmDanger("永久删除「"+cc.Name+"」？", "永久删除该主机及其保存的密码，无法恢复。", "永久删除", func() {
			a.report(a.P.Delete("connection", cc.ID), "已永久删除")
			a.reload()
		})
	}
}

// emptyTrashButton deletes every host in the bin for good, after asking. Those of a space that may only be read
// stay: one of them would refuse the whole batch.
func (a *App) emptyTrashButton(c *ui.Context, deleted []model.Connection) {
	deleted = slices.DeleteFunc(slices.Clone(deleted), func(cc model.Connection) bool { return a.readOnly(cc.ScopeID()) })
	if len(deleted) == 0 {
		return
	}
	if kit.DangerSecondary(c, fmt.Sprintf("清空回收站（%d）", len(deleted))).Clicked() {
		a.confirmDanger("清空回收站？", fmt.Sprintf("永久删除 %d 个主机及其保存的密码，无法恢复。", len(deleted)), fmt.Sprintf("删除 %d 个主机", len(deleted)), func() {
			a.report(a.P.DeleteConnections(hostIDs(deleted)), fmt.Sprintf("已永久删除 %d 个主机", len(deleted)))
			a.reload()
		})
	}
}
