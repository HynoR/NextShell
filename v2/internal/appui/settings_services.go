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
	"nextshell.dev/v2/syncapi"
)

// Sync and Agent.

type cloudState struct {
	server, pin, user, password, otp string
	needOTP, advanced                bool
	pinRead                          string // the server whose certificate filled pin: say to check it
	reading                          bool
	byPassword                       bool   // 改用密码登录 was chosen
	ticket                           string // 登录码, as pasted
}
type agentState struct {
	token, blacklist string
	showToken        bool
	auto             int  // the duration last chosen: 1 = 15 分钟, 2 = 1 小时
	confirmAlways    bool // the warning before 始终 is up
	cards            map[string]time.Time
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

// askSignOut asks before signing out, and whether the personal space stays here as local hosts. A shared
// space is the team's: it goes either way.
func (a *App) askSignOut(o SyncOverview) {
	personal := slices.ContainsFunc(o.Spaces, func(sp storage.SyncSpace) bool { return sp.Personal })
	shared := slices.ContainsFunc(o.Spaces, func(sp storage.SyncSpace) bool { return !sp.Personal })
	p := &confirmation{
		title: "退出登录？", action: "退出登录", cancel: "取消", danger: true,
		message: "这台设备会从同步服务器注销。服务器上的数据、其他设备和「本机」原有的主机都不受影响。",
		checked: personal,
		note: func(keep bool) string {
			switch {
			case keep && shared:
				return "个人空间的主机、文件夹、密钥和片段会移到「本机」。共享空间会从这台设备移除，其中还没同步的修改会丢失。"
			case keep:
				return "个人空间的主机、文件夹、密钥和片段会移到「本机」。"
			}
			return "所有同步空间的主机、密钥和片段都会从这台设备移除，还没同步的修改会丢失。"
		},
	}
	if personal {
		p.check = "在本机保留一份个人空间的主机"
	} else {
		p.message += p.note(false)
	}
	p.run = func() { a.P.SyncSignOut(p.checked) }
	a.ask(p)
}

// browserPinTip says what a pinned certificate means for the page in the browser, which knows nothing of the pin.
const browserPinTip = "填写的指纹只保护 NextShell 自己的连接，浏览器不会核对它。看到证书警告时，先在浏览器里查看证书，SHA-256 指纹一致再继续，否则密码可能被冒充的服务器拿走"

// browserRows are the rows under the address while a sign-in through the browser runs.
func (a *App) browserRows(k *settingsCard, login BrowserSignIn) {
	c, t, s := k.c, k.c.Theme(), &a.settings.cloud
	c.After(time.Second) // the main window, which hands on the platform's wakes, may be covered by the browser
	waiting := login.State == BrowserWaiting
	title, h := "正在连接服务器…", hint{}
	switch login.State {
	case BrowserWaiting:
		title, h = "等待浏览器里登录…", help("允许后会自动回到这里")
		if s.advanced && strings.TrimSpace(s.pin) != "" {
			h = warn("浏览器提示证书警告时，先核对指纹再继续", browserPinTip)
		}
	case BrowserExchanging:
		title = "正在登录…"
	}
	k.item("browser", func() {
		ui.Spinner(c).Label(title).FontSize(kit.IconSide).TextColor(kit.AccentInk(t)).Shrink(0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() { k.hintText(title, h) })
		ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() {
			if waiting && ui.Button(c, "重新打开").Clicked() {
				a.P.SyncBrowserReopen()
			}
			if kit.RowEnd(kit.Ghost(c, "取消", "")).Clicked() {
				a.P.SyncBrowserCancel()
			}
		})
	})
	if !waiting {
		s.ticket = ""
		return
	}
	// A whole code signs in by itself; a part of one costs nothing and says so.
	h = help("没有自动登录时，在这里粘贴登录码")
	if strings.TrimSpace(s.ticket) != "" {
		if e := a.P.SyncBrowserTicket(s.ticket); e != nil {
			h = warn(e.Error(), "")
		} else {
			s.ticket = ""
		}
	}
	k.textRow("登录码", h, &s.ticket, kit.CtrlWide).Placeholder("粘贴登录码")
}

// signInError is a failed sign-in's reason in one line; humanize words the same failures for SSH.
func signInError(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "x509") || strings.Contains(m, "certificate"):
		return "服务器的证书不受信任。自签名证书请打开「使用自签名证书」"
	case strings.Contains(m, "connection refused") || strings.Contains(m, "actively refused"): // the latter on Windows
		return "连接被拒绝，请检查服务器地址和端口"
	}
	msg, _ = humanize(msg)
	return msg
}

// SettingsClosed gives up a sign-in that waits for the browser: without the window nothing shows that it waits,
// nor takes a 登录码. The host calls it once the settings window is gone.
func (a *App) SettingsClosed() {
	a.settings.agent.blacklist = a.P.AgentOverview().Blacklist // what is typed and not applied is not in force
	if a.P.SyncOverview().Browser.State != "" && a.P.SyncBrowserCancel() {
		a.inWindow(mainWindow, func() { a.toast("设置窗口已关闭，浏览器登录已取消") })
		call(a.wakeMain)
	}
}

// passwordRows are the fields a sign-in without the browser needs besides the user name.
func (a *App) passwordRows(k *settingsCard) {
	s := &a.settings.cloud
	k.row("密码", help("仅本次登录使用，不保存"), func() ui.Element {
		return ui.TextInput(k.c.Key("sync-password"), &s.password).Label("密码").Password().Width(kit.CtrlWide)
	})
	if s.needOTP {
		k.textRow("动态口令", help("服务器要求二次验证"), &s.otp, kit.CtrlWide)
	}
}

// passwordFor reports whether to sign in with a password: as chosen, unless the server takes only one way.
func (s *cloudState) passwordFor(login BrowserSignIn) bool {
	return (s.byPassword || login.Only == syncapi.LoginPassword) && login.Only != syncapi.LoginBrowser
}

// signInAgainRows are the rows under 同步状态 while a sign-in that ran out is renewed: the browser's, or the
// password's. The address and its pin stay those of the account.
func (a *App) signInAgainRows(k *settingsCard, o SyncOverview) {
	c, s := k.c, &a.settings.cloud
	if o.Browser.State != "" {
		a.browserRows(k, o.Browser)
		return
	}
	if !s.passwordFor(o.Browser) {
		return
	}
	a.passwordRows(k)
	k.bar(hint{}, func() {
		if o.Browser.Only != syncapi.LoginPassword && kit.Ghost(c, "改用浏览器登录", "").Clicked() {
			s.byPassword, s.password, s.otp = false, "", ""
		}
		if kit.PrimaryButton(c, "重新登录", s.password == "").Clicked() {
			a.P.SyncSignIn(o.Server, o.Pin, o.User, s.password, strings.TrimSpace(s.otp))
			s.password, s.otp = "", ""
		}
	})
}

// showConflicts opens the manager on the conflict copies among the hosts.
func (a *App) showConflicts() {
	a.goTo("")
	a.hosts.filter = storage.ConflictMark
	a.openManager()
}

// conflictText is what the settings say about the conflict copies. A search in the manager finds only hosts,
// so the others are named.
func conflictText(o SyncOverview) string {
	text := fmt.Sprintf("有 %d 处冲突，本机的修改已另存，名称带「%s」", o.ConflictCopies, storage.ConflictMark)
	kinds := map[string]string{"key": "密钥", "proxy": "代理", "credential": "凭据", "command": "片段"}
	for i, v := range o.ConflictOthers {
		text += map[bool]string{true: "：", false: "、"}[i == 0] + kinds[v.Kind] + "「" + v.Name + "」"
	}
	return text
}

func (a *App) cloudSettings(c *ui.Context) {
	s := &a.settings.cloud
	t := c.Theme()
	o := a.P.SyncOverview()
	if !o.SignedIn {
		login := o.Browser
		if login.Server != strings.TrimSpace(s.server) {
			if login != (BrowserSignIn{}) {
				a.P.SyncBrowserCancel() // about another address than the one typed now: give it up and forget it
			}
			login = BrowserSignIn{}
		}
		byPassword := s.passwordFor(login)
		// What sync is, at the right of the card's title as the other cards' caveats are, its caveat on the ⓘ.
		a.sectionWith(c, "登录同步服务器", "", func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				kit.Muted(c, "把主机、密钥和片段同步到自托管的同步服务器").SingleLine()
				ui.Icon(c, kit.Icons["info"]).FontSize(kit.IconSmall).TextColor(t.TextMuted).Tooltip("同步服务器能读取同步的数据。本机和服务器都只把加密后的数据写入磁盘")
			})
		}, func(k *settingsCard) {
			k.textRow("服务器地址", hint{}, &s.server, kit.CtrlWide).Placeholder("https://…")
			if login.State != "" {
				a.browserRows(k, login)
				return
			}
			if byPassword {
				k.textRow("用户名", hint{}, &s.user, kit.CtrlWide)
				a.passwordRows(k)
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
			pin := ""
			if s.advanced { // never a pin the user cannot see
				pin = strings.TrimSpace(s.pin)
			}
			if !byPassword {
				var h hint
				if login.Error != "" {
					h = hint{text: signInError(login.Error), tip: login.Error, tone: toneDanger}
				} else if pin != "" {
					h = warn("浏览器会另外提示证书警告", browserPinTip)
				}
				k.bar(h, func() {
					if login.Only != syncapi.LoginBrowser && kit.Ghost(c, "改用密码登录", "").Clicked() {
						s.byPassword = true
					}
					if kit.PrimaryButton(c, "用浏览器登录", strings.TrimSpace(s.server) == "").Clicked() {
						s.password, s.otp, s.ticket = "", "", ""
						a.P.SyncBrowserSignIn(strings.TrimSpace(s.server), pin)
					}
				})
				return
			}
			h := help("登录后自动同步")
			if login.Only == syncapi.LoginPassword {
				h = warn("这个服务器不支持浏览器登录，请用用户名和密码", "更新同步服务器后可以用浏览器登录")
			}
			k.bar(h, func() {
				if kit.Ghost(c, "改用浏览器登录", "").Clicked() {
					s.byPassword, s.password, s.otp = false, "", ""
					a.P.SyncBrowserCancel() // what the server was found to take is asked again
				}
				ready := strings.TrimSpace(s.server) != "" && strings.TrimSpace(s.user) != "" && s.password != ""
				if kit.PrimaryButton(c, "登录", !ready).Clicked() {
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
		if o.Browser.Error != "" {
			h = hint{text: signInError(o.Browser.Error), tip: o.Browser.Error, tone: toneDanger}
		} else if o.Error != "" {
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
			states := map[string]string{"idle": "已同步", "syncing": "同步中", "error": "同步出错", "signed_out": syncLost}
			ui.Text(c, orDefault(states[o.State], o.State)).FontSize(kit.FontBody).SingleLine()
			switch {
			case o.State != "signed_out":
				if ui.Button(c, "立即同步").Clicked() {
					a.P.SyncNow()
				}
			case o.Browser.State == "" && !s.passwordFor(o.Browser):
				if o.Browser.Only != syncapi.LoginBrowser && kit.Ghost(c, "改用密码登录", "").Clicked() {
					s.byPassword = true
				}
				if kit.PrimaryButton(c, "重新登录", false).Clicked() {
					s.server, s.pin, s.advanced = o.Server, o.Pin, o.Pin != ""
					s.password, s.otp, s.ticket = "", "", ""
					a.P.SyncBrowserSignIn(o.Server, o.Pin)
				}
			}
		})
		if o.State == "signed_out" {
			a.signInAgainRows(k, o)
		}
		if o.ConflictCopies > 0 {
			k.item("conflict", func() {
				kit.Banner(c, kit.ToneWarning, conflictText(o), func() {
					if o.ConflictCopies > len(o.ConflictOthers) && ui.Button(c, "查看").Shrink(0).Clicked() {
						a.showConflicts()
					}
				}).Tooltip("服务器版本已保留")
			})
		}
		k.valueRow("退出登录", hint{}, func() {
			if kit.DangerSecondary(c, "退出登录…").Clicked() {
				a.askSignOut(o)
			}
		})
	})
	a.section(c, "同步的主机", "", func(k *settingsCard) {
		k.valueRow("选择要同步的主机", help("左侧「个人空间」里的主机会同步，「本机」里的不会"), func() {
			if ui.Button(c, "打开连接管理器").Clicked() {
				a.openManagerPage(managerHosts)
			}
		})
	})
}

// haltTip is what 紧急停止 does, in the same words wherever the button is.
const haltTip = "拒绝待批准请求、关闭自动批准并中止正在运行的命令"

// autoApproveLimits is what auto-approve never lets through.
const autoApproveLimits = "高风险命令与敏感文件始终需手动批准，NextShell 会拦截黑名单命令"

// tierLabels name the tiers of a pending request that always need a person.
var tierLabels = map[string]string{"risky": "风险操作", "sensitive": "敏感文件"}

// approveHold is how long a card that just came under the pointer does not take 批准.
const approveHold = 600 * time.Millisecond

// pendingCards draws the requests waiting, oldest first. since is what this list remembers from frame to
// frame: when each card came to its place. One that goes moves the others: up those below it, and down
// those above it when the page was scrolled to its end. The second click of a double click on 批准 must not
// approve a request nobody read.
func (a *App) pendingCards(c *ui.Context, since *map[string]time.Time, ps []agent.Pending) {
	now, next := a.now(), make(map[string]time.Time, len(ps))
	for _, p := range ps {
		if at, known := (*since)[p.ID]; known {
			next[p.ID] = at
		}
	}
	moved := len(next) < len(*since)
	for _, p := range ps {
		if _, known := next[p.ID]; !known || moved {
			next[p.ID] = now
		}
	}
	*since = next
	for _, p := range ps {
		hold := approveHold - now.Sub(next[p.ID])
		if hold > 0 {
			c.After(hold)
		}
		a.pendingCard(c, p, hold > 0)
	}
}

// pendingCard shows a request waiting for the user, with its deny and approve buttons. What the client
// sent has a limited height, so that the buttons stay in reach; held is 批准 not taking a click yet.
func (a *App) pendingCard(c *ui.Context, p agent.Pending, held bool) {
	t := c.Theme()
	clamped := func(e ui.Element, text string) {
		e.MaxLines(4).Tooltip(clip(strings.Join(strings.Fields(text), " "), 300))
	}
	kit.Card(c.Key("consent-"+p.ID)).Border(1, t.Warning).FillWidth().Padding(12, kit.CardPadX).Gap(4).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, clip(p.Client, 60)+" · "+orDefault(agentTools[p.Tool], p.Tool)).Bold()
			if label := tierLabels[p.Tier]; label != "" {
				kit.Pill(c, label, t.Warning)
			}
		})
		if target := orDefault(p.TargetName, p.Target); target != "" {
			clamped(ui.Text(c, "目标 "+target).FontSize(kit.FontSmall), target)
		}
		if p.Reason != "" {
			clamped(ui.Text(c, "原因 "+p.Reason).FontSize(kit.FontSmall), p.Reason)
		}
		// Out into the card's padding, for the scroll bar of a long command to be beside the text.
		ui.Scroll(c).MarginEnd(-12).Padding(0, 12, 0, 0).MaxHeight(160).KeepScrollbars(true).Children(func() {
			ui.Text(c, p.Summary).Font("monospace").FontSize(kit.FontSmall).Selectable()
		})
		if p.Tier != "" {
			why := "高风险操作，需手动批准"
			if p.Why != "" {
				why += "：" + p.Why
			}
			clamped(kit.Muted(c, why), why)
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
			approve := kit.PrimaryButton(c.Key(p.ID+"-approve"), "批准", held)
			if held {
				approve.MarginStart(-2) // its border makes it wider: 拒绝 stays where it is
			}
			if approve.Clicked() {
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
	// 始终 outlives the service: off, it waits for the next start of it, and must be seen and be possible to end.
	kept := state.URL == "" && (auto.On || a.P.AgentAutoApproveAlways())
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
		h = help(haltTip)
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
			a.sectionTitle(c, "待批准", func() { kit.Count(c, n, ui.Color{}) })
			ui.Column(c).FillWidth().Gap(8).Children(func() {
				a.pendingCards(c, &s.cards, state.Pending)
			})
		})
	}
	title := "执行与批准"
	if state.URL == "" && !kept {
		title = "执行"
	}
	a.section(c, title, "", func(k *settingsCard) {
		i := 0
		if a.Prefs.AgentExec == model.AgentExecBackground {
			i = 1
		}
		h := []hint{
			help("在终端标签页里执行，使用标签页当前的用户身份"),
			help("在单独的通道里静默执行，使用 SSH 登录用户的身份"),
		}[i]
		if k.segRow("执行方式", h, &i, "前台", "后台") {
			p := a.Prefs
			p.AgentExec = []string{"", model.AgentExecBackground}[i]
			a.savePreferences(p) // the draft too: the window saves it whole, which would undo the change
		}
		if state.URL == "" {
			if kept {
				k.valueRow("自动批准", warn("始终 · 启用 MCP 服务后自动开启", ""), func() {
					if ui.Button(c, "关闭").Label("关闭自动批准").Clicked() {
						a.report(a.P.AgentAutoApprove(0), "已关闭自动批准")
					}
				})
			}
			return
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
		ah := hint{info: autoApproveLimits}
		if auto.On {
			text, tip := "自动批准中 · "+autoApproveLabel(auto), "重启后自动关闭"
			if auto.Always {
				text += " · 每次启动都会自动开启"
				tip = "重启后仍然开启"
			}
			ah = warn(text, tip)
			ah.info = autoApproveLimits
		}
		var autoChanged bool
		k.row("自动批准", ah, func() ui.Element {
			seg := ui.Segmented(c, &choice, "关闭", "15 分钟", "1 小时", "直到退出", "始终").Label("自动批准")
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
	if state.URL != "" {
		a.clientSettings(c)
	}
	a.section(c, "命令黑名单", "", func(k *settingsCard) {
		k.block("", hint{}, func() {
			ui.TextArea(c.Key("agent-blacklist"), &s.blacklist).Label("命令黑名单").Font("monospace").Height(90).FillWidth().
				Placeholder("每行一条，例如：\nrm -rf\nre:^shutdown").Tooltip("以 re: 开头的行按正则表达式匹配")
		})
		k.bar(hint{}, func() {
			if ui.Button(c, "应用黑名单").Clicked() {
				a.report(a.P.AgentBlacklist(s.blacklist), "已应用黑名单")
			}
		})
	})
	// Off, the gateway is halted, and says so at every start: that alone is no history.
	if state.URL == "" && !slices.ContainsFunc(state.Activity, func(ev agent.Activity) bool { return ev.State != "halted" && ev.State != "resumed" }) {
		return
	}
	a.section(c, "历史", "", func(k *settingsCard) {
		if len(state.Activity) == 0 {
			k.empty("Agent 执行的操作会显示在这里", t.TextMuted)
		}
		for i := len(state.Activity) - 1; i >= 0; i-- {
			ev := state.Activity[i]
			what := agentDid(ev.Tool, ev.Summary)
			if ev.Tool == "global" {
				what = "Agent"
			}
			if ev.Target != "" {
				what = ev.Target + " · " + what
			}
			k.item(fmt.Sprint("activity-", i), func() {
				ui.Text(c, ev.At).Font("monospace").FontSize(kit.FontCaption).TextColor(t.TextMuted).Width(64).Shrink(0).SingleLine()
				ui.Text(c, what).FontSize(kit.FontSmall).SingleLine().Grow(1).MinWidth(0).Tooltip(what)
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

// pluginCommands install the Claude Code plugin, as nextshell-plugin/README.md has them. It finds the port and
// the token by itself. The branch is named because the default one is 1.x, without .claude-plugin/marketplace.json.
const pluginCommands = "/plugin marketplace add HynoR/NextShell@v2\n/plugin install nextshell"

// clientSettings is what a client needs to reach the service, shown while it runs.
func (a *App) clientSettings(c *ui.Context) {
	s := &a.settings.agent
	a.section(c, "客户端连接", "", func(k *settingsCard) {
		k.valueRow("Claude Code 插件", hint{}, func() {
			if ui.Button(c, "复制接入命令").Tooltip(pluginCommands).Clicked() {
				a.copy(pluginCommands, "接入命令")
			}
		})
		path, e := a.P.MCPConfigPath()
		shown := path
		if e != nil {
			shown = e.Error()
		}
		k.valueRow("连接文件", help("供 Claude Code 等客户端读取"), func() {
			kit.Well(c, kit.WellWide, func() {
				ui.Text(c, shown).Font("monospace").FontSize(kit.FontSmall).SingleLine().TruncateMiddle().Selectable().Grow(1).MinWidth(0).Tooltip(shown)
			})
			if ui.Button(c, "复制路径").Width(kit.CtrlBtn).Disabled(e != nil).Clicked() {
				a.copy(path, "路径")
			}
		})
		// Two buttons: the token gives way, so the row starts and ends where the one above does.
		k.row("令牌", hint{}, func() ui.Element {
			in := ui.TextInput(c.Key("mcp-token"), &s.token).Label("令牌").ReadOnly(true).Font("monospace").
				Width(kit.WellWide - kit.CtrlBtn - 8).Background(kit.WellFill(c.Theme())).Placeholder("••••••••••••")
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
				a.copy(s.token, "令牌")
			}
			if kit.DangerSecondary(c, "轮换…").Label("轮换令牌…").Tooltip("生成新令牌，旧令牌立即失效").Width(kit.CtrlBtn).Clicked() {
				a.confirmDanger("轮换 MCP 令牌？", "轮换后旧令牌立即失效，Agent 会暂停，需要手动恢复。", "轮换令牌", func() {
					token, e := a.P.AgentToken(true)
					a.report(e, "已轮换令牌")
					if e == nil {
						s.token = token
					}
				})
			}
			return in
		})
	})
}
