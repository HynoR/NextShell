package appui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Sync, Agent and the network tools.

type cloudState struct {
	server, pin, user, password, otp string
	needOTP, advanced                bool
	space                            string // the space hosts are copied into
	pinRead                          string // the server whose certificate filled pin: say to check it
	reading                          bool
}
type agentState struct {
	token, blacklist string
	showToken        bool
	auto             int  // the duration last chosen: 1 = 15 分钟, 2 = 1 小时
	confirmAlways    bool // the warning before 始终 is up
}

var autoApproveDurations = []time.Duration{0, 15 * time.Minute, time.Hour, agent.UntilExit, agent.Always}

// autoApproveLabel is "剩余 12 分钟", "直到退出" or "始终" while auto-approval is on.
func autoApproveLabel(v agent.AutoApproval) string {
	if v.Always {
		return "始终"
	}
	if v.UntilExit {
		return "直到退出"
	}
	m := max(1, int(math.Ceil(time.Until(v.Expires).Minutes())))
	if m >= 60 {
		return fmt.Sprintf("剩余 %d 小时 %d 分钟", m/60, m%60)
	}
	return fmt.Sprintf("剩余 %d 分钟", m)
}

// localHosts are this device's own hosts, which can be copied into a space.
func (a *App) localHosts() []model.Connection {
	var out []model.Connection
	for _, cc := range a.Data.Connections {
		if !cc.Deleted && cc.ScopeID() == model.LocalScope {
			out = append(out, cc)
		}
	}
	return out
}

// hostChecklist chooses hosts into the settings' selection: a checkbox, the name, and the address in a
// column of its own. Its first line chooses all, as the recycle bin's toolbar does.
func (a *App) hostChecklist(c *ui.Context, hosts []model.Connection) []string {
	s := &a.settings
	t := c.Theme()
	var ids []string
	ui.Column(c).FillWidth().Gap(2).Children(func() {
		ui.Row(c.Key("pick-all")).FillWidth().MinHeight(24).Gap(8).AlignItems(ui.Center).Children(func() {
			selectAll(c, hosts, s.hosts)
		})
		for _, cc := range hosts {
			on := s.hosts[cc.ID]
			ui.Row(c.Key("pick-" + cc.ID)).FillWidth().MinHeight(24).Gap(8).AlignItems(ui.Center).Children(func() {
				box := ui.Checkbox(c, &on, "")
				box.LabelledBy(ui.Text(c, cc.Name).FontSize(kit.FontBody).Width(160).Shrink(0).SingleLine().Tooltip(cc.Name))
				ui.Text(c, a.resolved(cc).User+"@"+cc.Host).FontSize(kit.FontSmall).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine()
			})
			s.hosts[cc.ID] = on
			if on {
				ids = append(ids, cc.ID)
			}
		}
	})
	return ids
}

// selectAll is the 全选 checkbox that chooses every one of hosts into sel, and the count beside it.
func selectAll(c *ui.Context, hosts []model.Connection, sel map[string]bool) {
	all := !slices.ContainsFunc(hosts, func(cc model.Connection) bool { return !sel[cc.ID] })
	if ui.Checkbox(c, &all, "").Label("全选").Changed() {
		for _, cc := range hosts {
			sel[cc.ID] = all
		}
	}
	ui.Text(c, fmt.Sprintf("共 %d 个主机", len(hosts))).FontSize(kit.FontSmall).TextColor(c.Theme().TextMuted)
}

func (a *App) cloudSettings(c *ui.Context) {
	s := &a.settings.cloud
	t := c.Theme()
	o := a.P.SyncOverview()
	if !o.SignedIn {
		// What sync is, at the right of the card's title as the other cards' caveats are, its caveat on the ⓘ.
		a.sectionWith(c, "登录同步服务器", "", func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				kit.Muted(c, "把主机、密钥和片段同步到自托管的同步服务器").SingleLine()
				ui.Icon(c, kit.Icons["info"]).FontSize(kit.IconSmall).TextColor(t.TextMuted).Tooltip("同步服务器能读取同步的数据。本机和服务器都只把加密后的数据写入磁盘")
			})
		}, func(k *settingsCard) {
			k.textRow("服务器地址", hint{}, &s.server, kit.CtrlWide).Placeholder("https://…")
			k.textRow("用户名", hint{}, &s.user, kit.CtrlWide)
			k.row("密码", help("仅本次登录使用，不保存"), func() ui.Element {
				return ui.TextInput(c.Key("sync-password"), &s.password).Label("密码").Password().Width(kit.CtrlWide)
			})
			if s.needOTP {
				k.textRow("动态口令", help("服务器要求二次验证"), &s.otp, kit.CtrlWide)
			}
			if k.switchRow("使用自签名证书", hint{}, &s.advanced) && !s.advanced {
				s.pin, s.pinRead, s.reading = "", "", false // a read still on its way is dropped (see handle)
			}
			if s.advanced {
				if s.pinRead != "" && s.pinRead != strings.TrimSpace(s.server) {
					s.pinRead = "" // read from another address: no longer what this one showed
				}
				h := help("同步服务器启动日志里的 SHA-256 指纹")
				if s.pinRead != "" {
					h = warn("与同步服务器启动日志里的「证书指纹」逐字核对，一致后再登录", "不一致说明有人冒充服务器")
				}
				// The fingerprint is long: it gets the card's whole width, and its button the label line.
				read := func() {
					label := "读取证书指纹"
					if s.reading {
						label = "读取中…"
					}
					if ui.Button(c, label).Disabled(s.reading || strings.TrimSpace(s.server) == "").Clicked() {
						s.reading = true
						a.P.SyncReadCertificate(strings.TrimSpace(s.server))
					}
				}
				k.blockWith("证书指纹", h, read, func() {
					before := s.pin
					ui.TextInput(c, &s.pin).Label("证书指纹").Font("monospace").FillWidth().MinWidth(0)
					if s.pin != before {
						s.pinRead = "" // typed over: no longer what the server showed
					}
				})
			}
			k.bar(help("登录后自动同步"), func() {
				ready := strings.TrimSpace(s.server) != "" && strings.TrimSpace(s.user) != "" && s.password != ""
				if kit.PrimaryButton(c, "登录", !ready).Clicked() {
					pin := ""
					if s.advanced { // never a pin the user cannot see
						pin = strings.TrimSpace(s.pin)
					}
					a.P.SyncSignIn(strings.TrimSpace(s.server), pin, s.user, s.password, strings.TrimSpace(s.otp))
					s.password, s.otp = "", ""
				}
			})
		})
		return
	}
	a.section(c, "账号", "", func(k *settingsCard) {
		k.valueRow(o.User+" @ "+o.Server, hint{}, func() {
			if o.Role == "admin" {
				kit.Pill(c, "管理员", t.Accent).Tooltip("可新增、修改、删除共享空间里的主机")
			} else {
				kit.Pill(c, "成员", t.TextMuted).Tooltip("可查看、连接共享空间里的主机")
			}
		})
		var h hint
		if o.Error != "" {
			h = hint{text: o.Error, tip: o.Error, tone: toneDanger}
		} else if o.LastSync != "" {
			h = help("上次 " + o.LastSync)
		}
		k.valueRow("同步状态", h, func() {
			colors := map[string]ui.Color{"idle": t.Success, "syncing": t.Accent, "error": t.Danger, "signed_out": t.Warning}
			col, ok := colors[o.State]
			if !ok {
				col = t.TextMuted
			}
			kit.Dot(c, col).Shrink(0)
			states := map[string]string{"idle": "已同步", "syncing": "同步中", "error": "同步出错", "signed_out": "登录已失效"}
			ui.Text(c, orDefault(states[o.State], o.State)).FontSize(kit.FontBody).SingleLine()
			if ui.Button(c, "立即同步").Disabled(o.State == "signed_out").Clicked() {
				a.P.SyncNow()
			}
		})
		if o.ConflictCopies > 0 {
			k.item("conflict", func() {
				ui.Row(c).FillWidth().Padding(6, 10).Radius(c.Theme().Radius).Background(t.Warning.Alpha(.15)).Children(func() {
					ui.Text(c, fmt.Sprintf("有 %d 处冲突：本机的修改已另存，名称带「冲突副本」和时间", o.ConflictCopies)).FontSize(kit.FontSmall).TextColor(t.Warning).Tooltip("服务器版本已保留")
				})
			})
		}
		k.valueRow("退出登录", help("会移除本机上的同步数据"), func() {
			if kit.DangerSecondary(c, "退出登录…").Clicked() {
				a.confirmDanger("退出登录", "这台设备会从同步服务器注销，本机上所有同步空间的主机、密钥和片段都会移除。本机自己的主机不受影响。", "退出并移除", func() { a.P.SyncSignOut() })
			}
		})
	})
	a.section(c, "空间", "", func(k *settingsCard) {
		if len(o.Spaces) == 0 {
			k.empty("暂无同步空间", t.TextMuted)
		}
		for _, sp := range o.Spaces {
			k.item("space-"+sp.ID, func() {
				ui.Icon(c, kit.Icons[spaceIcon(sp)]).TextColor(t.TextMuted)
				ui.Text(c, spaceName(sp)).FontSize(kit.FontBody).Grow(1).MinWidth(0).SingleLine()
				if !sp.Writable {
					kit.Pill(c, "只读", t.TextMuted).Tooltip("共享空间：可以连接，只有管理员能修改")
				}
				kit.Muted(c, fmt.Sprintf("%d 个主机", a.hosts.tree.count[treeNode{scopeNode, sp.ID}]))
			})
		}
	})
	var writable []storage.SyncSpace
	for _, sp := range o.Spaces {
		if sp.Writable {
			writable = append(writable, sp)
		}
	}
	if len(writable) == 0 {
		return
	}
	if !slices.ContainsFunc(writable, func(sp storage.SyncSpace) bool { return sp.ID == s.space }) {
		s.space = writable[0].ID
	}
	hosts := a.localHosts()
	if len(hosts) == 0 {
		return // nothing to copy: no card titled with an action it cannot do
	}
	a.section(c, "复制本机主机到空间", "", func(k *settingsCard) {
		if len(writable) > 1 {
			names, chosen := make([]string, len(writable)), ""
			for i, sp := range writable {
				names[i] = spaceName(sp)
				if sp.ID == s.space {
					chosen = names[i]
				}
			}
			if k.selectRow("目标空间", hint{}, &chosen, names) {
				s.space = writable[slices.Index(names, chosen)].ID
			}
		}
		var ids []string
		k.block("主机", help("连同文件夹、密钥、凭据和代理一起复制，副本与原主机互不影响"), func() {
			ids = a.hostChecklist(c, hosts)
		})
		var note hint
		if len(writable) == 1 {
			note = help("复制到「" + spaceName(writable[0]) + "」")
		}
		k.bar(note, func() {
			label := "复制主机"
			if len(ids) > 0 {
				label = fmt.Sprintf("复制 %d 个主机", len(ids))
			}
			if kit.PrimaryButton(c, label, len(ids) == 0).Clicked() {
				a.report(a.P.SyncCopy(s.space, ids), "已复制到空间")
				clear(a.settings.hosts)
				a.reload()
			}
		})
	})
}

// tierLabels name the tiers of a pending request that always need a person.
var tierLabels = map[string]string{"risky": "风险操作", "sensitive": "敏感文件"}

// pendingCard shows a request waiting for the user, with its deny and approve buttons.
func (a *App) pendingCard(c *ui.Context, p agent.Pending) {
	t := c.Theme()
	kit.Card(c.Key("consent-"+p.ID)).Border(1, t.Warning).FillWidth().Padding(12, kit.CardPadX).Gap(4).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, p.Client+" · "+orDefault(agentTools[p.Tool], p.Tool)).Bold()
			if label := tierLabels[p.Tier]; label != "" {
				kit.Pill(c, label, t.Warning)
			}
		})
		if target := orDefault(p.TargetName, p.Target); target != "" {
			ui.Text(c, "目标 "+target).FontSize(kit.FontSmall)
		}
		if p.Reason != "" {
			ui.Text(c, "原因 "+p.Reason).FontSize(kit.FontSmall)
		}
		ui.Text(c, p.Summary).Font("monospace").FontSize(kit.FontSmall).Selectable()
		if p.Tier != "" {
			why := "高风险操作，需手动批准"
			if p.Why != "" {
				why += "：" + p.Why
			}
			kit.Muted(c, why)
		}
		// A countdown rather than a clock time: how long is left is what matters. An expired request is
		// dropped, not run; the agent has to ask again.
		c.After(time.Second)
		left := p.ExpiresAt.Sub(a.now())
		// How long is left at the left, the answers at the right, as every other action on these pages.
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Margin(4, 0, 0, 0).Children(func() {
			expiry := kit.Muted(c, expiresIn(left)).Grow(1).MinWidth(0)
			if left < 30*time.Second {
				expiry.TextColor(t.Danger)
			}
			expiry.Tooltip("到期 " + p.ExpiresAt.Local().Format("15:04:05"))
			if ui.Button(c.Key(p.ID+"-deny"), "拒绝").Clicked() {
				a.P.AgentRespond(p.ID, false)
			}
			if ui.PrimaryButton(c.Key(p.ID+"-approve"), "批准").Clicked() {
				a.P.AgentRespond(p.ID, true)
			}
		})
	})
}

// expiresIn says how long a pending request has left: "45 秒后过期", "1:30 后过期".
func expiresIn(left time.Duration) string {
	secs := int(left.Round(time.Second) / time.Second)
	switch {
	case secs <= 0:
		return "即将过期"
	case secs < 60:
		return fmt.Sprintf("%d 秒后过期", secs)
	}
	return fmt.Sprintf("%d:%02d 后过期", secs/60, secs%60)
}

// agentStates names the states of the agent's log.
var agentStates = map[string]string{"halted": "已停止", "resumed": "已恢复", "completed": "完成", "pending": "等待批准", "failed": "失败",
	"user_action_required": "等待用户操作", "auto-approve on": "开启自动批准", "auto-approve off": "关闭自动批准", "auto-approve expired": "自动批准已到期", "auto-approved": "已自动批准"}

func (a *App) agentSettings(c *ui.Context) {
	s := &a.settings.agent
	t := c.Theme()
	state := a.P.AgentOverview()
	auto := a.P.AgentAutoApproval()
	c.After(2 * time.Second)
	a.section(c, "服务", "", func(k *settingsCard) {
		on := state.URL != ""
		var h hint
		if !on {
			h = help("让 Claude Code 等 Agent 用 MCP 操作终端")
		}
		if k.switchRow("启用 MCP 服务", h, &on) {
			a.report(a.P.AgentEndpoint(on), "")
			if !on {
				s.token = ""
			}
		}
		if state.URL == "" {
			return // off: the gateway is halted with the service, which is not an emergency stop to undo
		}
		k.valueRow("地址", hint{}, func() {
			kit.Well(c, kit.CtrlWide, func() {
				ui.Text(c, state.URL).Font("monospace").FontSize(kit.FontSmall).Selectable().SingleLine().TruncateMiddle().Grow(1).MinWidth(0).Tooltip(state.URL)
			})
		})
		h = help("拒绝请求、关闭自动批准并中止命令")
		if state.Halted {
			h = danger("已紧急停止 · 拒绝所有请求")
		}
		k.valueRow("紧急停止", h, func() {
			if state.Halted {
				if ui.PrimaryButton(c, "恢复 Agent").Clicked() {
					a.P.AgentHalt(false)
				}
				return
			}
			// Filled red only while there is something to stop: a request waiting, or requests being approved
			// on their own. Otherwise it is the quieter bordered danger button, which does the same.
			stop := kit.DangerSecondary
			if len(state.Pending) > 0 || auto.On {
				stop = kit.DangerButton
			}
			if stop(c, "立即停止").Clicked() {
				a.P.AgentHalt(true)
			}
		})
	})
	// Requests waiting: drawn only when there are some (the activity column's pill says so elsewhere).
	if n := len(state.Pending); n > 0 {
		ui.Column(c.Key("sec-待批准")).FillWidth().Gap(6).Children(func() {
			a.sectionTitle(c, "待批准", func() { kit.Pill(c, fmt.Sprint(n), t.TextMuted) })
			ui.Column(c).FillWidth().Gap(8).Children(func() {
				for _, p := range state.Pending {
					a.pendingCard(c, p)
				}
			})
		})
	}
	a.section(c, "执行与批准", "", func(k *settingsCard) {
		i := 0
		if a.Prefs.AgentExec == model.AgentExecBackground {
			i = 1
		}
		h := []hint{
			help("命令输入到终端标签页里执行，使用标签页当前的用户身份"),
			help("命令在单独的通道里静默执行，以 SSH 登录用户的身份运行"),
		}[i]
		if k.segRow("执行方式", h, &i, "前台", "后台") {
			p := a.Prefs
			p.AgentExec = []string{"", model.AgentExecBackground}[i]
			a.savePreferences(p) // the draft too: the window saves it whole, which would undo the change
		}
		choice := 0
		if auto.On {
			choice = max(1, s.auto)
			if auto.UntilExit {
				choice = 3
			}
			if auto.Always {
				choice = 4
			}
		}
		// What is never approved on its own is a fact about the setting, on the ⓘ; how long it lasts is in
		// the help while it is on.
		ah := hint{info: "高风险命令与敏感文件始终需手动批准，NextShell 会拦截黑名单命令"}
		if auto.On {
			text, tip := "自动批准中 · "+autoApproveLabel(auto), "重启 NextShell 后自动关闭。紧急停止或选「关闭」会立即取消"
			if auto.Always {
				text += " · 每次启动都会自动开启"
				tip = "紧急停止或选「关闭」才会取消"
			}
			ah = warn(text, tip)
			ah.info = "高风险命令与敏感文件始终需手动批准，NextShell 会拦截黑名单命令"
		}
		if state.URL == "" {
			ah = help("先打开「启用 MCP 服务」再设置自动批准")
		}
		var autoChanged bool
		k.row("自动批准", ah, func() ui.Element {
			seg := ui.Segmented(c, &choice, "关闭", "15 分钟", "1 小时", "直到退出", "始终").Label("自动批准").Disabled(state.URL == "")
			autoChanged = seg.Changed()
			return seg
		})
		if autoChanged {
			if choice == 4 {
				s.confirmAlways = true // asked first: it outlives this run
			} else if e := a.P.AgentAutoApprove(autoApproveDurations[choice]); e != nil {
				a.fail(e)
			} else {
				s.auto = choice
			}
		}
	})
	if s.confirmAlways && kit.Alert(c, &s.confirmAlways, "始终自动批准？",
		"开启后，Agent 的修改类操作不再逐条等待批准。只要 MCP 服务在运行，每次启动 NextShell 都会开启自动批准，重启不会关闭它。\n\n"+
			"任何能读取本机 MCP 连接文件的程序都能用它在你的主机上执行命令。高风险命令与敏感文件仍需手动批准，NextShell 仍会拦截黑名单命令。\n\n"+
			"只在你信任的个人电脑上、只连自己的测试机时使用。紧急停止或把自动批准选回「关闭」即可取消。",
		kit.BackOut("取消"), kit.Action("始终开启", true)) == 1 {
		if e := a.P.AgentAutoApprove(agent.Always); e != nil {
			a.fail(e)
		} else {
			s.auto = 4
		}
	}
	a.section(c, "客户端连接", "", func(k *settingsCard) {
		path, e := a.P.MCPConfigPath()
		shown := path
		if e != nil {
			shown = e.Error()
		}
		k.valueRow("连接文件", help("启用 MCP 服务后自动生成，供 Claude Code 等客户端读取"), func() {
			kit.Well(c, kit.WellWide, func() {
				ui.Text(c, shown).Font("monospace").FontSize(kit.FontSmall).SingleLine().TruncateMiddle().Selectable().Grow(1).MinWidth(0).Tooltip(shown)
			})
			if ui.Button(c, "复制路径").Width(kit.CtrlBtn).Disabled(e != nil).Clicked() {
				a.P.CopyText(path)
				a.toast("已复制路径")
			}
		})
		k.row("令牌", hint{}, func() ui.Element {
			in := ui.TextInput(c.Key("mcp-token"), &s.token).Label("令牌").ReadOnly(true).Font("monospace").Width(kit.WellWide).Background(kit.WellFill(c.Theme())).Placeholder("••••••••••••")
			if !s.showToken {
				in.Password()
			}
			// One button: 显示 until the token is fetched, then 复制 in its place.
			if s.token == "" {
				if ui.Button(c, "显示").Width(kit.CtrlBtn).Clicked() {
					token, e := a.P.AgentToken(false)
					a.report(e, "")
					if e == nil {
						s.token, s.showToken = token, true
					}
				}
			} else if ui.Button(c, "复制").Width(kit.CtrlBtn).Clicked() {
				a.P.CopyText(s.token)
			}
			return in
		})
		k.valueRow("轮换令牌", help("生成新令牌，旧令牌立即失效"), func() {
			if kit.DangerSecondary(c, "轮换令牌…").Clicked() {
				a.confirmDanger("轮换 MCP 令牌", "轮换后旧令牌立即失效，Agent 会暂停，需要手动恢复。", "轮换令牌", func() {
					token, e := a.P.AgentToken(true)
					a.report(e, "已轮换令牌")
					if e == nil {
						s.token = token
					}
				})
			}
		})
	})
	a.section(c, "命令黑名单", "", func(k *settingsCard) {
		k.block("", hint{}, func() {
			ui.TextArea(c.Key("agent-blacklist"), &s.blacklist).Label("命令黑名单").Font("monospace").Height(90).FillWidth().
				Placeholder("每行一条，例如：\nrm -rf\nre:^shutdown").Tooltip("以 re: 开头的行按正则表达式匹配")
		})
		k.bar(warn("仅本次运行有效", "重启 NextShell 后黑名单清空"), func() {
			if ui.Button(c, "应用黑名单").Clicked() {
				a.P.AgentBlacklist(s.blacklist)
				a.toast("已应用黑名单")
			}
		})
	})
	a.section(c, "历史", "", func(k *settingsCard) {
		if len(state.Activity) == 0 {
			k.empty("Agent 执行的操作会显示在这里", t.TextMuted)
		}
		for i := len(state.Activity) - 1; i >= 0; i-- {
			ev := state.Activity[i]
			tool := ev.Tool
			if tool == "global" {
				tool = "Agent"
			}
			k.item(fmt.Sprint("activity-", i), func() {
				ui.Text(c, ev.At).Font("monospace").FontSize(kit.FontCaption).TextColor(t.TextMuted).Width(64).Shrink(0).SingleLine()
				ui.Text(c, tool).FontSize(kit.FontSmall).Grow(1).MinWidth(0)
				label, col := orDefault(agentStates[ev.State], ev.State), t.TextMuted
				switch label {
				case "失败", "已拒绝", "已停止":
					col = t.Danger
				case "等待批准":
					col = t.Warning
				}
				ui.Text(c, label).FontSize(kit.FontSmall).TextColor(col).Shrink(0)
			})
		}
	})
}

func (a *App) diagnosticSettings(c *ui.Context) {
	a.section(c, "路由追踪", "", func(k *settingsCard) {
		k.pathRow("nexttrace 程序", help("PING 延迟面板的路由追踪会用到"), "自动（系统 PATH）", &a.settings.draft.NexttracePath, FilePick{})
	})
}
