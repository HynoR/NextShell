package appui

import (
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
)

// titlebar is the window's hidden title bar: quick connect in the middle, the
// auto-approve warning, sync, and the connection manager and settings.
func (a *App) titlebar(c *ui.Context) {
	t := c.Theme()
	home := a.atHome()
	kit.WindowBar(c, a.frame(t)).Children(func() {
		ui.Spacer(c).Grow(1).Basis(0).MinWidth(0).FillHeight().KeepFocus()
		var search ui.Element
		if home {
			search = a.homeField(c)
		} else {
			a.welcome.quick, a.welcome.pick = "", ""
			search = kit.FieldButton(c, "快速连接主机").Width(380).MinWidth(180).Shrink(1)
			search.Children(func() {
				ui.Icon(c, kit.Icons["search"]).FontSize(kit.IconSmall).TextColor(t.TextMuted)
				ui.Text(c, "快速连接主机…").FontSize(kit.FontSmall).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine()
				ui.Text(c, appShortcutLabel("K")).FontSize(kit.FontCaption).TextColor(t.TextMuted).Padding(1, 5).Radius(kit.RadiusSmall).Border(1, t.Border)
			})
			if search.Clicked() {
				a.palette.show()
			}
		}
		a.paletteView(c, search)
		ui.Row(c).Grow(1).Basis(0).MinWidth(0).Gap(6).FillHeight().KeepFocus().Justify(ui.End).AlignItems(ui.Center).Children(func() {
			a.autoApprovePill(c)
			a.syncIcon(c)
			if kit.TitleButton(c, "主机", "server").Clicked() {
				a.openManager()
			}
			if kit.TitleButton(c, "设置", "settings").Clicked() {
				a.openSettings("")
			}
		})
	})
}

// autoApprovePill warns while agent calls run without approval; it never hides then.
func (a *App) autoApprovePill(c *ui.Context) {
	auto := a.P.AgentAutoApproval()
	if !auto.On {
		return
	}
	t := c.Theme()
	c.After(30 * time.Second)
	tip := "Agent 的修改类操作自动批准，高风险命令仍需手动批准。自动批准会在重启 NextShell 后关闭\n点击打开 Agent 设置，右键可立即关闭"
	if auto.Always {
		tip = "Agent 的修改类操作自动批准，高风险命令仍需手动批准。已设为「始终」，每次启动 NextShell 都会开启\n点击打开 Agent 设置，右键可立即关闭"
	}
	b := kit.TintButton(c, "自动批准中", "⚠ 自动批准中 · "+autoApproveLabel(auto), t.Warning).Tooltip(tip).Height(24).Padding(0, 8).Shrink(0)
	b.ContextMenu(func(m *ui.Menu) { // turned off where it warns, without the settings window
		if m.Item("立即关闭自动批准").Chosen() {
			a.report(a.P.AgentAutoApprove(0), "已关闭自动批准")
		}
		if m.Item("Agent 设置…").Chosen() {
			a.later(func() { a.openSettings("Agent") })
		}
	})
	if b.Clicked() {
		a.openSettings("Agent")
	}
}

// syncIcon shows the cloud sync state as an icon; its label says the state.
func (a *App) syncIcon(c *ui.Context) {
	label, bad := a.syncLabel()
	if label == "" {
		return
	}
	b := kit.IconButtonTip(c, label, "云同步："+label, "cloud")
	if bad {
		b.TextColor(syncTone(c.Theme(), label))
	}
	if b.Clicked() {
		a.openSettings("云同步")
	}
}

// syncLabel reads the profile at most every two seconds: the title bar builds every frame.
func (a *App) syncLabel() (string, bool) {
	if time.Since(a.sync.at) > 2*time.Second {
		o := a.P.SyncOverview()
		a.sync.label, a.sync.detail, a.sync.at = syncState(o), o.Error, time.Now()
		if o.Error == "" && o.LastSync != "" {
			a.sync.detail = "上次同步 " + o.LastSync
		}
	}
	return a.sync.label, a.sync.label == "同步冲突" || a.sync.label == "同步出错" || a.sync.label == syncLost
}

const (
	syncRunning = "同步中"
	syncLost    = "需重新登录" // the one word for a sign-in that ran out, wherever the sync shows
)

// syncTone is the color of a sync state that needs a look, the same in the title bar, the manager and the
// settings: a sign-in to renew or a conflict is a warning, a failure is danger.
func syncTone(t *ui.Theme, label string) ui.Color {
	if label == "同步出错" {
		return t.Danger
	}
	return t.Warning
}

func syncState(o SyncOverview) string {
	switch {
	case !o.SignedIn:
		return ""
	case o.State == "signed_out":
		return syncLost
	case o.State == "error":
		return "同步出错"
	case o.ConflictCopies > 0:
		return "同步冲突"
	case o.State == "syncing":
		return syncRunning
	}
	return "已同步"
}
