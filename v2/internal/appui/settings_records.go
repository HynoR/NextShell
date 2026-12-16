package appui

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// The recycle bin.

func (a *App) trashSettings(c *ui.Context) {
	t := c.Theme()
	var deleted []model.Connection
	for _, cc := range a.Data.Connections {
		if cc.Deleted {
			deleted = append(deleted, cc)
		}
	}
	if len(deleted) == 0 {
		a.section(c, "", "", func(k *settingsCard) {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Padding(36, 0).Gap(6).Children(func() {
				ui.Icon(c, kit.Icons["trash"]).FontSize(kit.IconLarge).TextColor(t.TextMuted)
				ui.Text(c, "回收站为空").FontSize(kit.FontStrong)
				kit.Muted(c, "删除的主机会先放在这里")
			})
		})
		return
	}
	if a.settings.trash == nil {
		a.settings.trash = map[string]bool{}
	}
	var picked []model.Connection
	for _, cc := range deleted {
		if a.settings.trash[cc.ID] {
			picked = append(picked, cc)
		}
	}
	a.section(c, "已删除的主机", "", func(k *settingsCard) {
		// The toolbar: choose all at its left, then what to do with the choice, which shows once there is one.
		ui.Row(c.Key("bar")).FillWidth().MinHeight(kit.RowMinH).Padding(kit.RowPadY, 0).Gap(10).AlignItems(ui.Center).Children(func() {
			selectAll(c, deleted, a.settings.trash)
			ui.Spacer(c)
			if len(picked) > 0 && ui.Button(c, fmt.Sprintf("恢复所选 %d 个", len(picked))).Clicked() {
				for _, cc := range picked {
					cc.Deleted = false
					if e := a.P.SaveConnection(cc, nil); e != nil {
						a.fail(e)
						break
					}
					delete(a.settings.trash, cc.ID)
				}
				a.toast(fmt.Sprintf("已恢复 %d 个主机", len(picked)))
				a.reload()
			}
			a.emptyTrashButton(c, deleted)
		})
		for _, cc := range deleted {
			k.item("trash-"+cc.ID, func() {
				on := a.settings.trash[cc.ID]
				if ui.Checkbox(c, &on, "").Label("选择 " + cc.Name).Changed() {
					a.settings.trash[cc.ID] = on
				}
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, cc.Name).FontSize(kit.FontBody).FontWeight(600).SingleLine()
					kit.Muted(c, a.login(cc)) // who it connects as: its credential's user, not the host's own
				})
				if kit.Ghost(c, "恢复", "").Clicked() {
					cc.Deleted = false
					a.report(a.P.SaveConnection(cc, nil), "已恢复："+cc.Name)
					a.reload()
				}
				if kit.DangerGhost(c, "永久删除").Clicked() {
					a.confirmDanger("永久删除「"+cc.Name+"」", "永久删除该主机及其保存的密码，无法恢复。", "永久删除", func() {
						a.report(a.P.Delete("connection", cc.ID), "已永久删除")
						a.reload()
					})
				}
			})
		}
	})
}
func (a *App) emptyTrashButton(c *ui.Context, deleted []model.Connection) {
	if kit.DangerSecondary(c, fmt.Sprintf("清空回收站（%d）", len(deleted))).Clicked() {
		a.confirmDanger("清空回收站", fmt.Sprintf("永久删除 %d 个主机及其保存的密码，无法恢复。", len(deleted)), fmt.Sprintf("删除 %d 个主机", len(deleted)), func() {
			for _, cc := range deleted {
				if e := a.P.Delete("connection", cc.ID); e != nil {
					a.fail(e)
					break
				}
			}
			a.reload()
		})
	}
}
