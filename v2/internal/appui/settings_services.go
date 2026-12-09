package appui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Sync, Agent and the network tools.

type cloudState struct {
	server, pin, user, password, otp string
	needOTP, advanced                bool
	space                            string // the space hosts are copied into
}
type agentState struct {
	token, blacklist string
	showToken        bool
	auto             int // the duration last chosen: 1 = 15 分钟, 2 = 1 小时
}

var autoApproveDurations = []time.Duration{0, 15 * time.Minute, time.Hour, agent.UntilExit}

// autoApproveLabel is "剩余 12 分钟" or "直到退出" while auto-approval is on.
func autoApproveLabel(v agent.AutoApproval) string {
	if v.UntilExit {
		return "直到退出"
	}
	m := max(1, int(math.Ceil(time.Until(v.Expires).Minutes())))
	if m >= 60 {
		return fmt.Sprintf("剩余 %d 小时 %d 分钟", m/60, m%60)
	}
	return fmt.Sprintf("剩余 %d 分钟", m)
}

// hostChecklist chooses hosts into the settings' selection.
func (a *App) hostChecklist(c *ui.Context, filter func(model.Connection) bool) []string {
	s := &a.settings
	var ids []string
	ui.Column(c).FillWidth().Gap(2).Children(func() {
		for _, cc := range a.Data.Connections {
			if cc.Deleted || !filter(cc) {
				continue
			}
			on := s.hosts[cc.ID]
			ui.Checkbox(c.Key("pick-"+cc.ID), &on, cc.Name+"  "+a.resolved(cc).User+"@"+cc.Host)
			s.hosts[cc.ID] = on
			if on {
				ids = append(ids, cc.ID)
			}
		}
	})
	return ids
}

func (a *App) cloudSettings(c *ui.Context) {
	s := &a.settings.cloud
	t := c.Theme()
	o := a.P.SyncOverview()
	if !o.SignedIn {
		muted(c, "连接自托管的云 SSH 面板，把主机、密钥和命令同步到这台设备，并看到管理员共享给你的空间。服务器可以读取同步的数据，两端都只以加密形式落盘。")
		group(c, "登录同步服务器", func() {
			field(c, "服务器地址", &s.server).Description("如 https://panel.example.com")
			field(c, "用户名", &s.user)
			ui.Field(c, "密码", func() { ui.TextInput(c.Key("sync-password"), &s.password).Label("密码").Password().Grow(1) }).Description("只用于这次登录，不会保存").FillWidth()
			if s.needOTP {
				field(c, "动态口令", &s.otp)
			}
			if toggle(c, "使用自签名证书", &s.advanced) && !s.advanced {
				s.pin = ""
			}
			if s.advanced {
				field(c, "证书指纹", &s.pin).Description("服务器证书的 SHA-256，填写后只信任这张证书")
			}
			actions(c, func() {
				ready := strings.TrimSpace(s.server) != "" && strings.TrimSpace(s.user) != "" && s.password != ""
				if ui.PrimaryButton(c, "登录").Disabled(!ready).Clicked() {
					a.P.SyncSignIn(strings.TrimSpace(s.server), strings.TrimSpace(s.pin), s.user, s.password, strings.TrimSpace(s.otp))
					s.password, s.otp = "", ""
				}
			})
		})
		return
	}
	group(c, "账号", func() {
		role := "成员：可查看、连接共享空间里的主机"
		if o.Role == "admin" {
			role = "管理员：可新增、修改、删除共享空间里的主机"
		}
		ui.Text(c, o.User+" @ "+o.Server).Bold()
		muted(c, role)
		states := map[string]string{"idle": "已同步", "syncing": "同步中…", "error": "同步出错", "signed_out": "登录已失效"}
		line := orDefault(states[o.State], o.State)
		if o.LastSync != "" {
			line += " · 上次 " + o.LastSync
		}
		muted(c, line)
		if o.Error != "" {
			ui.Text(c, o.Error).FontSize(12).TextColor(t.Danger)
		}
		if o.ConflictCopies > 0 {
			ui.Text(c, fmt.Sprintf("有 %d 处修改冲突：服务器版本已保留，本机的修改另存为「（冲突副本）」主机或记录。", o.ConflictCopies)).FontSize(12).TextColor(t.Warning)
		}
		actions(c, func() {
			if ui.PrimaryButton(c, "立即同步").Disabled(o.State == "signed_out").Clicked() {
				a.P.SyncNow()
			}
			if ui.Button(c, "退出登录…").Clicked() {
				a.confirmDanger("退出同步", "这台设备会从服务器注销，本机上所有同步空间的主机、密钥和命令都会移除；本机自己的主机不受影响。", "退出并移除", func() { a.P.SyncSignOut() })
			}
		})
	})
	group(c, "空间", func() {
		if len(o.Spaces) == 0 {
			muted(c, "还没有同步到空间")
		}
		for _, sp := range o.Spaces {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, appIcons[spaceIcon(sp)]).TextColor(t.TextMuted)
				ui.Text(c, spaceName(sp)).Grow(1)
				if !sp.Writable {
					readOnlyTag(c)
				}
				ui.Badge(c, fmt.Sprint(a.spaceCount(sp.ID)))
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
	group(c, "复制本机主机到空间", func() {
		if len(writable) > 1 {
			names, chosen := make([]string, len(writable)), ""
			for k, sp := range writable {
				names[k] = spaceName(sp)
				if sp.ID == s.space {
					chosen = names[k]
				}
			}
			if ui.Select(c, &chosen, names).Label("目标空间").Changed() {
				s.space = writable[slices.Index(names, chosen)].ID
			}
		}
		muted(c, "主机连同它用到的目录、密钥、凭据和代理一起复制；副本与原主机互不影响。")
		ids := a.hostChecklist(c, func(cc model.Connection) bool { return cc.ScopeID() == model.LocalScope })
		actions(c, func() {
			if ui.Button(c, fmt.Sprintf("复制 %d 个主机", len(ids))).Disabled(len(ids) == 0).Clicked() {
				a.report(a.P.SyncCopy(s.space, ids), "已复制到空间")
				clear(a.settings.hosts)
				a.reload()
			}
		})
	})
}

func tierLabel(tier string) string {
	switch tier {
	case "risky":
		return "风险操作"
	case "sensitive":
		return "敏感文件"
	}
	return ""
}

// pendingCard shows a request waiting for the user, with its deny and approve buttons.
func (a *App) pendingCard(c *ui.Context, p agent.Pending) {
	t := c.Theme()
	ui.Column(c.Key("consent-"+p.ID)).FillWidth().Padding(10).Gap(4).Radius(t.Radius).Border(1, t.Warning).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, p.Client+" · "+orDefault(agentTools[p.Tool], p.Tool)).Bold()
			if label := tierLabel(p.Tier); label != "" {
				ui.Row(c).Padding(0, 6).Radius(3).Background(t.Warning.Alpha(.18)).Children(func() {
					ui.Text(c, label).FontSize(12).Bold().TextColor(t.Warning)
				})
			}
		})
		if target := orDefault(p.TargetName, p.Target); target != "" {
			ui.Text(c, "目标 "+target).FontSize(12)
		}
		if p.Reason != "" {
			ui.Text(c, "原因 "+p.Reason).FontSize(12)
		}
		ui.Text(c, p.Summary).Font("monospace").FontSize(12).Selectable()
		if p.Tier != "" {
			muted(c, "高风险操作，需手动确认："+orDefault(p.Why, "需要人工确认"))
		}
		// A countdown rather than a clock time: how long is left is what matters. An expired request is
		// dropped, not run; the agent has to ask again.
		c.After(time.Second)
		left := p.ExpiresAt.Sub(a.now())
		expiry := muted(c, expiresIn(left))
		if left < 30*time.Second {
			expiry.TextColor(t.Danger)
		}
		expiry.Tooltip("到期 " + p.ExpiresAt.Local().Format("15:04:05"))
		ui.Row(c).Gap(8).Children(func() {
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
	c.After(2 * time.Second)
	muted(c, "允许本地 AI 助手（如 Claude Code）通过 MCP 协议访问终端会话，执行操作前需经批准。")
	group(c, "服务", func() {
		on := state.URL != ""
		if toggle(c, "启用 MCP 服务", &on) {
			a.report(a.P.AgentEndpoint(on), "")
			if !on {
				s.token = ""
			}
		}
		if state.URL != "" {
			ui.Field(c, "地址", func() { ui.Text(c, state.URL).Selectable() }).FillWidth()
		}
		ui.Field(c, "紧急停止", func() {
			ui.Row(c).Grow(1).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				if state.Halted {
					ui.Text(c, "已紧急停止 · 拒绝所有请求").TextColor(t.Danger)
					if ui.Button(c, "恢复 Agent").Clicked() {
						a.P.AgentHalt(false)
					}
					return
				}
				stop := ui.ButtonBase(c).Padding(6, 14).Radius(t.Radius).Background(t.Danger.Alpha(.12))
				stop.Children(func() { ui.Text(c, "立即停止").Bold().TextColor(t.Danger) })
				if stop.Clicked() {
					a.P.AgentHalt(true)
				}
			})
		}).Description("拒绝所有待处理请求、关闭自动批准并中止正在执行的命令").FillWidth()
	})
	group(c, "自动批准", func() {
		auto := a.P.AgentAutoApproval()
		choice := 0
		if auto.On {
			choice = max(1, s.auto)
			if auto.UntilExit {
				choice = 3
			}
		}
		ui.Field(c, "自动批准", func() {
			if ui.Segmented(c, &choice, "关闭", "15 分钟", "1 小时", "直到退出").Label("自动批准").AlignSelf(ui.Start).Changed() {
				if e := a.P.AgentAutoApprove(autoApproveDurations[choice]); e != nil {
					a.fail(e)
				} else {
					s.auto = choice
				}
			}
		}).Description("高风险命令（如 sudo、rm -r）与敏感文件操作仍需手动确认，黑名单命令直接拦截；应用重启后自动关闭。").FillWidth()
		if auto.On {
			ui.Text(c, "自动批准中 · "+autoApproveLabel(auto)).TextColor(t.Warning)
		}
	})
	group(c, "Claude Code 插件", func() {
		path, e := a.P.MCPConfigPath()
		shown := path
		if e != nil {
			shown = e.Error()
		}
		ui.Field(c, "连接文件", func() {
			ui.Row(c).Grow(1).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, shown).Font("monospace").FontSize(12).Selectable().Grow(1).MinWidth(0)
				if ui.Button(c, "复制路径").Disabled(e != nil).Clicked() {
					a.P.CopyText(path)
					a.toast("已复制路径")
				}
			})
		}).Description("启用服务后自动生成，供 Claude Code 等客户端读取").FillWidth()
	})
	group(c, "令牌", func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			in := ui.TextInput(c.Key("mcp-token"), &s.token).Label("令牌").Placeholder("点击「显示」读取").ReadOnly(true).Grow(1).Font("monospace")
			if !s.showToken {
				in.Password()
			}
			if ui.Button(c, "显示").Clicked() {
				token, e := a.P.AgentToken(false)
				a.report(e, "")
				if e == nil {
					s.token, s.showToken = token, true
				}
			}
			if ui.Button(c, "复制").Disabled(s.token == "").Clicked() {
				a.P.CopyText(s.token)
			}
		})
		actions(c, func() {
			if ui.Button(c, "轮换令牌…").Clicked() {
				a.confirmDanger("轮换 MCP 令牌", "轮换后旧令牌立即失效，Agent 将暂停，需手动恢复。", "轮换令牌", func() {
					token, e := a.P.AgentToken(true)
					a.report(e, "已轮换令牌")
					if e == nil {
						s.token = token
					}
				})
			}
		})
	})
	group(c, "待批准", func() {
		if len(state.Pending) == 0 {
			muted(c, "暂无待批准请求")
		}
		for _, p := range state.Pending {
			a.pendingCard(c, p)
		}
	})
	group(c, "命令黑名单", func() {
		ui.Field(c, "规则", func() {
			ui.TextArea(c.Key("agent-blacklist"), &s.blacklist).Label("命令黑名单").Font("monospace").Height(70).Grow(1)
		}).Description("每行一条规则（以 re: 开头表示正则表达式），匹配即拦截；仅本次运行有效").FillWidth()
		actions(c, func() {
			if ui.Button(c, "应用黑名单").Clicked() {
				a.P.AgentBlacklist(s.blacklist)
				a.toast("已应用黑名单")
			}
		})
	})
	group(c, "历史", func() {
		if len(state.Activity) == 0 {
			muted(c, "暂无记录")
		}
		for i := len(state.Activity) - 1; i >= 0; i-- {
			ev := state.Activity[i]
			tool := ev.Tool
			if tool == "global" {
				tool = "Agent"
			}
			muted(c.Key(fmt.Sprint("activity-", i)), ev.At+" · "+tool+" · "+orDefault(agentStates[ev.State], ev.State))
		}
	})
}

func (a *App) diagnosticSettings(c *ui.Context) {
	group(c, "", func() {
		a.localPath(c, "nexttrace 程序", "在 PATH 中查找", &a.settings.draft.NexttracePath, FilePick{}).Description("用于路由追踪（点击左栏「PING 延迟」触发），留空则从系统 PATH 查找")
	})
}
