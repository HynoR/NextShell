package appui

import (
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

type dialogState struct {
	prompts    []*Prompt
	answers    []string
	remember   bool
	changedAsk bool // the second confirmation of a changed host key
	links      []string
	detail     string
	detailIn   window // where the details of an error toast show: the window it showed in
	pending    *confirmation
	pendingIn  window // the window that asked shows it
	shown      bool   // a dialog showed in the main window's last frame
	// withdrawn is set while the prompt that showed is gone unanswered, maybe in the middle of a password, and
	// the user has done nothing else since; justWithdrawn in the frame it went.
	withdrawn, justWithdrawn bool
	held                     bool // the last key down in the host key dialog was a repeat
}

// confirmation is an alert for a dangerous action, whose button names the action.
type confirmation struct {
	title, message, action, cancel string
	code                           string // a command or path to check, in a monospace box under the message
	danger                         bool
	run                            func()
}

// The confirmations all look and behave alike: the wide dialog, with the focus on the button that backs out,
// so that Enter never does the action. confirm is the plain one, for an action that can be undone;
// confirmDanger fills the action's button red, for one that cannot (deleting, emptying, discarding, sending to
// every session, rotating a token).

// confirm asks before run, in the window that asked.
func (a *App) confirm(title, message, action string, run func()) {
	a.ask(&confirmation{title: title, message: message, action: action, cancel: "取消", run: run})
}

// confirmDanger is confirm for an action that cannot be undone.
func (a *App) confirmDanger(title, message, action string, run func()) {
	a.confirmDangerWith(title, message, action, "取消", run)
}

// confirmDangerWith is confirmDanger with its own name for the button that backs out.
func (a *App) confirmDangerWith(title, message, action, cancel string, run func()) {
	a.ask(&confirmation{title: title, message: message, action: action, cancel: cancel, danger: true, run: run})
}

// confirmDangerCode is confirmDanger with code, the exact text the action uses, set apart in monospace.
func (a *App) confirmDangerCode(title, message, code, action string, run func()) {
	a.ask(&confirmation{title: title, message: message, code: code, action: action, cancel: "取消", danger: true, run: run})
}

// confirmDelete asks before deleting record id of kind, which the user knows as the noun「name」.
func (a *App) confirmDelete(kind, noun, name, id, message string) {
	a.confirmDanger("删除"+noun+"「"+name+"」", message, "删除"+noun, func() {
		a.report(a.P.Delete(kind, id), "已删除"+noun)
		a.reload()
	})
}
func (a *App) ask(p *confirmation) {
	a.dialogs.pending = p
	a.dialogs.pendingIn = a.view
	if a.view == editorWindow { // it has no alerts of its own
		a.dialogs.pendingIn = mainWindow
	}
}
func (a *App) confirmView(c *ui.Context, w window) {
	d := &a.dialogs
	if d.pending == nil || d.pendingIn != w {
		return
	}
	p := d.pending
	open := true
	if alertCode(c, &open, p.title, p.message, p.code, backOut(p.cancel), action(p.action, p.danger)) == 1 {
		p.run()
	}
	if !open && d.pending == p {
		d.pending = nil
	}
}

// prunePrompts drops prompts the platform stopped waiting for. What was typed into the one that showed goes
// with it: the next prompt may be another host's.
func (d *dialogState) prunePrompts() {
	if len(d.prompts) == 0 {
		return
	}
	showed := d.prompts[0]
	alive := d.prompts[:0]
	for _, p := range d.prompts {
		select {
		case <-p.Done:
		default:
			alive = append(alive, p)
		}
	}
	d.prompts = alive
	if len(alive) == 0 || alive[0] != showed {
		d.answers, d.remember, d.changedAsk, d.held = nil, false, false, false
		if showed.Kind != PromptHostKey && showed.Kind != PromptHostKeyChanged {
			d.withdrawn, d.justWithdrawn = true, true
		}
	}
}
func (d *dialogState) answer(values []string) {
	p := d.prompts[0]
	p.Remember = d.remember // written before the send, read after the receive
	select {
	case p.Answers <- values:
	default:
	}
	d.prompts = d.prompts[1:]
	d.answers, d.remember, d.changedAsk, d.held = nil, false, false, false
}

func (a *App) dialogsView(c *ui.Context) {
	a.fileDialogView(c)
	a.snippetDialogs(c)
	a.editorDialogs(c)
	a.retryDialog(c)
	a.keyDialog(c) // over the retry's form, when its 新建 / 生成… opened it
	a.closeDialog(c)
	a.confirmView(c, mainWindow)
	d := &a.dialogs
	if len(d.links) > 0 {
		open := true
		if alert(c, &open, "打开外部链接", "即将打开外部链接：\n"+d.links[0], backOut("取消"), action("打开链接", false)) == 1 {
			a.report(a.P.OpenURL(d.links[0]), "")
		}
		if !open {
			d.links = d.links[1:]
		}
	}
	if a.ConfirmExit {
		var parts []string
		if n := len(a.Tabs); n > 0 {
			parts = append(parts, fmt.Sprintf("%d 个会话", n))
		}
		if n := a.DirtyDocumentCount(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d 个未保存的文件", n))
		}
		msg := "仍有 " + strings.Join(parts, "、")
		if alert(c, &a.ConfirmExit, "退出 NextShell？", msg+"。退出会断开所有连接并丢弃未保存的修改。", backOut("取消"), action("退出", true)) == 1 {
			a.ExitConfirmed = true
			a.P.Quit()
		}
	}
	a.detailView(c, mainWindow)
	if len(d.prompts) > 0 {
		a.promptView(c, d.prompts[0])
	}
}
func (a *App) detailView(c *ui.Context, w window) {
	if a.dialogs.detail == "" || a.dialogs.detailIn != w {
		return
	}
	open := true
	alert(c, &open, "详情", a.dialogs.detail, backOut("关闭"))
	if !open {
		a.dialogs.detail = ""
	}
}

// agentOrigin tells the user that a connection dialog is not about something they just did.
const agentOrigin = "由 Agent 发起"

func (a *App) promptView(c *ui.Context, p *Prompt) {
	d := &a.dialogs
	t := c.Theme()
	switch p.Kind {
	case PromptHostKey:
		open := true
		dialog(c, &open, func() {
			ui.Column(c).Width(520).Gap(12).ObserveInput(func(ev ui.InputEvent) {
				switch ev.Kind {
				case ui.InputKeyDown, ui.InputKeyUp, ui.InputPointerDown:
					d.held = ev.Repeat
				}
			}).Children(func() {
				ui.Text(c, "首次连接，请核对主机指纹").FontSize(FontDialog).Bold()
				if p.ByAgent {
					muted(c, agentOrigin)
				}
				ui.Text(c, "确认以下主机指纹无误后再连接。").FillWidth()
				ui.Column(c).FillWidth().Padding(12).Gap(6).Radius(t.Radius).Background(t.Background).Border(1, t.Border).Children(func() {
					muted(c, "主机 "+p.Host)
					muted(c, "指纹")
					ui.Text(c, p.Fingerprint).Font("monospace").FontSize(FontSmall).Selectable()
				})
				ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
					if ui.Button(c, "取消").Clicked() {
						d.answer(nil)
					}
					if ui.PrimaryButton(c, "信任并连接").AutoFocus().Clicked() && !d.held { // not by the Enter still held from connecting
						d.answer([]string{})
					}
				})
			})
		})
		if !open {
			d.answer(nil)
		}
	case PromptHostKeyChanged:
		if d.changedAsk {
			open := true
			switch alert(c, &open, "确定更新主机指纹？", "只在服务器重装了系统或更换了主机密钥时更新。", backOut("断开"), action("更新指纹并连接", true)) {
			case 1:
				d.answer([]string{})
			case 0:
				d.answer(nil)
			}
			if !open && len(d.prompts) > 0 && d.prompts[0] == p { // Escape or a click outside: the safe answer
				d.answer(nil)
			}
			return
		}
		open := true
		dialog(c, &open, func() {
			ui.Column(c).Width(520).Gap(12).Children(func() {
				ui.Text(c, "主机指纹已变化").FontSize(FontDialog).Bold().TextColor(t.Danger)
				if p.ByAgent {
					muted(c, agentOrigin)
				}
				ui.Text(c, "主机指纹与已保存的指纹不一致。原因可能是服务器重装了系统，也可能是连接遭到劫持。确认安全前不要继续。").FillWidth()
				ui.Column(c).FillWidth().Padding(12).Gap(6).Radius(t.Radius).Background(t.Danger.Alpha(.08)).Border(1, t.Danger.Alpha(.4)).Children(func() {
					muted(c, "主机 "+p.Host)
					muted(c, "已保存的指纹")
					ui.Text(c, p.OldFingerprint).Font("monospace").FontSize(FontSmall).Selectable()
					muted(c, "当前指纹")
					ui.Text(c, p.Fingerprint).Font("monospace").FontSize(FontSmall).Selectable().TextColor(t.Danger)
				})
				ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
					if ui.Button(c, "更新指纹并连接…").Clicked() {
						d.changedAsk = true
					}
					if ui.PrimaryButton(c, "断开").AutoFocus().Clicked() {
						d.answer(nil)
					}
				})
			})
		})
		if !open {
			d.answer(nil)
		}
	default:
		if len(d.answers) != len(p.Questions) {
			d.answers = make([]string, len(p.Questions))
		}
		open := true
		dialog(c, &open, func() {
			ui.Column(c).Width(420).Gap(12).Children(func() {
				ui.Text(c, p.Title).FontSize(FontDialog).Bold()
				if p.ByAgent {
					muted(c, agentOrigin)
				}
				if p.Host != "" {
					muted(c, p.Host)
				}
				if p.Message != "" {
					ui.Text(c, p.Message).FillWidth().Selectable()
				}
				submitted := false
				// The server's question labels its box: "Password:" and "Verification code:" tell the boxes of
				// a two-factor login apart. A long question, as Duo's menu of options, goes above its box
				// instead of squeezing it.
				labels, stacked := make([]string, len(p.Questions)), false
				for i, q := range p.Questions {
					labels[i] = strings.TrimRight(strings.TrimSpace(q), ":：")
					if labels[i] == "" {
						labels[i] = fmt.Sprint("回答 ", i+1)
					}
					stacked = stacked || strings.Contains(labels[i], "\n") || utf8.RuneCountInString(labels[i]) > 24
				}
				box := func(i int) {
					in := ui.TextInput(c.Key(fmt.Sprintf("answer%d %p", i, p)), &d.answers[i]).Label(labels[i]).Grow(1)
					if i >= len(p.Echo) || !p.Echo[i] {
						in.Password()
					}
					if i == 0 {
						in.AutoFocus()
					}
					if in.Submitted() && i == len(p.Questions)-1 {
						submitted = true
					}
				}
				if stacked {
					for i := range p.Questions {
						ui.Column(c).FillWidth().Gap(6).Children(func() {
							ui.Text(c, labels[i]).FillWidth().Selectable()
							ui.Row(c).FillWidth().Children(func() { box(i) })
						})
					}
				} else {
					ui.Form(c, func() {
						for i := range p.Questions {
							ui.Field(c, labels[i], func() { box(i) }).FillWidth()
						}
						if p.CanRemember {
							// No label: the check box lines up with the boxes, not with their labels.
							ui.Field(c, "", func() { ui.Checkbox(c, &d.remember, "记住密码") }).FillWidth()
						}
					}).FillWidth().Gap(FormGap)
				}
				if stacked && p.CanRemember {
					ui.Checkbox(c, &d.remember, "记住密码")
				}
				ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
					if ui.Button(c, "取消").Clicked() {
						d.answer(nil)
					}
					label := "继续"
					if p.Kind == PromptPassword {
						label = "连接"
					}
					if ui.PrimaryButton(c, label).Clicked() || submitted {
						d.answer(append([]string{}, d.answers...))
					}
				})
			})
		})
		if !open && len(d.prompts) > 0 && d.prompts[0] == p {
			d.answer(nil)
		}
	}
}

// dialog is ui.Modal with the app's look: a dimming scrim, and a panel one
// step lighter than the window with a border, so it stands out in dark mode too.
func dialog(c *ui.Context, open *bool, fn func()) ui.Element {
	return dialogPanel(c, open, func(ui.Element) { fn() })
}

// formDialog is dialog for a form: a column width wide, its parts gap apart, title in bold above what fn
// builds.
func formDialog(c *ui.Context, open *bool, width, gap float32, title string, fn func()) {
	dialog(c, open, func() {
		ui.Column(c).Width(width).Gap(gap).Children(func() {
			ui.Text(c, title).FontSize(FontDialog).Bold()
			fn()
		})
	})
}

// dialogButtons ends a form dialog: err in red when there is one, then 取消, which closes it, and the
// primary button label, whose click it returns.
func dialogButtons(c *ui.Context, open *bool, err, label string, disabled bool) bool {
	if err != "" {
		ui.Text(c, err).TextColor(c.Theme().Danger)
	}
	clicked := false
	ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c, "取消").Clicked() {
			*open = false
		}
		clicked = ui.PrimaryButton(c, label).Disabled(disabled).Clicked()
	})
	return clicked
}

// alertButton is a button of alert. The one with focus is clicked by Enter: it must be the one that does no harm.
type alertButton struct {
	label         string
	primary, risk bool // filled in the main color, or in the danger color
	focus         bool
}

// backOut is the button that closes an alert without doing anything, and has its focus.
func backOut(label string) alertButton { return alertButton{label: label, focus: true} }

// action is the button that does what the alert asks about.
func action(label string, risk bool) alertButton {
	return alertButton{label: label, primary: !risk, risk: risk}
}

// alert is the app's one look for a question: title and message in a dialog, buttons at the end. It
// returns the index of the button clicked, which closes it (*open turns false), or -1; Escape and a click
// outside close it too, choosing nothing.
func alert(c *ui.Context, open *bool, title, message string, buttons ...alertButton) int {
	return alertCode(c, open, title, message, "", buttons...)
}

// alertCode is alert with code under the message: a command or path to check, in the monospace box of the
// host key dialog.
func alertCode(c *ui.Context, open *bool, title, message, code string, buttons ...alertButton) int {
	chosen := -1
	t := c.Theme()
	dialogPanel(c, open, func(panel ui.Element) {
		panel.Role(ui.RoleAlertDialog).Label(title)
		ui.Column(c).Width(420).Gap(12).Children(func() {
			ui.Text(c, title).FontSize(FontDialog).Bold().FillWidth()
			if message != "" {
				ui.Text(c, message).FillWidth()
			}
			if code != "" {
				ui.Column(c).FillWidth().Padding(10, 12).Radius(t.Radius).Background(t.Background).Border(1, t.Border).Children(func() {
					ui.Text(c, code).Font("monospace").FontSize(FontSmall).FillWidth().Selectable()
				})
			}
			ui.Row(c).FillWidth().Gap(8).Wrap().Justify(ui.End).Children(func() {
				for i, b := range buttons {
					var e ui.Element
					switch {
					case b.risk:
						e = dangerButton(c, b.label)
					case b.primary:
						e = ui.PrimaryButton(c, b.label)
					default:
						e = ui.Button(c, b.label)
					}
					if b.focus {
						e.AutoFocus()
					}
					if e.Clicked() {
						chosen = i
					}
				}
			})
		})
	})
	if chosen >= 0 {
		*open = false
	}
	return chosen
}

// dialogsBuilt counts the dialogs built, for a window to know that one shows.
var dialogsBuilt atomic.Int64

func dialogPanel(c *ui.Context, open *bool, fn func(panel ui.Element)) ui.Element {
	t := c.Theme()
	scrim := ui.RGBA(0, 0, 0, .35)
	if t.Dark {
		scrim = ui.RGBA(0, 0, 0, .6)
	}
	if *open {
		dialogsBuilt.Add(1)
	}
	return ui.DialogBase(c, open, func(backdrop, panel ui.Element) {
		backdrop.Background(scrim)
		panel.Padding(20).Radius(PanelRadius).Background(t.Surface).Border(1, t.Border).Shadow(0, 16, 48, 0, ui.RGBA(0, 0, 0, .35))
		fn(panel)
	})
}
