package appui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
)

type dialogState struct {
	prompts    []*Prompt
	answers    []string
	remember   bool
	changedAsk bool // the second confirmation of a changed host key
	links      []string
	detail     string
	detailIn   Window // where the details of an error toast show: the window it showed in
	pending    *confirmation
	pendingIn  Window // the window that asked shows it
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
	check                          string            // an option under the message, "" for none
	checked                        bool              // how it is set
	note                           func(bool) string // what it comes to
	run                            func()
	closed                         func() // once it closed, whatever the answer; may be nil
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
	a.confirmDanger("删除"+noun+"「"+name+"」？", message, "删除"+noun, func() {
		a.report(a.P.Delete(kind, id), "已删除"+noun)
		a.reload()
	})
}
func (a *App) ask(p *confirmation) {
	a.dialogs.pending = p
	a.dialogs.pendingIn = a.view
	if a.view.isEditor() { // it has no alerts of its own
		a.dialogs.pendingIn = mainWindow
	}
}
func (a *App) confirmView(c *ui.Context, w Window) {
	d := &a.dialogs
	if d.pending == nil || d.pendingIn != w {
		return
	}
	p := d.pending
	open := true
	var more func()
	if p.check != "" {
		more = func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Checkbox(c, &p.checked, p.check)
				ui.Text(c, p.note(p.checked)).FontSize(kit.FontSmall).TextColor(c.Theme().TextMuted).FillWidth()
			})
		}
	}
	if kit.AlertWith(c, &open, p.title, p.message, p.code, more, kit.BackOut(p.cancel), kit.Action(p.action, p.danger)) == 1 {
		p.run()
	}
	if !open && d.pending == p {
		d.pending = nil
		call(p.closed)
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
		if kit.Alert(c, &open, "打开外部链接？", "即将打开外部链接：\n"+d.links[0], kit.BackOut("取消"), kit.Action("打开链接", false)) == 1 {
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
		if n := activeTransfers(a.P.Transfers()); n > 0 {
			parts = append(parts, fmt.Sprintf("%d 个进行中的传输", n))
		}
		msg := "仍有 " + strings.Join(parts, "、")
		if kit.Alert(c, &a.ConfirmExit, "退出 NextShell？", msg+"。退出会断开所有连接并丢弃未保存的修改。", kit.BackOut("取消"), kit.Action("退出", true)) == 1 {
			a.ExitConfirmed = true
			a.P.Quit()
		}
	}
	a.detailView(c, mainWindow)
	if len(d.prompts) > 0 {
		a.promptView(c, d.prompts[0])
	}
}
func (a *App) detailView(c *ui.Context, w Window) {
	if a.dialogs.detail == "" || a.dialogs.detailIn != w {
		return
	}
	open := true
	kit.Alert(c, &open, "详情", a.dialogs.detail, kit.BackOut("关闭"))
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
		kit.FormDialog(c, &open, kit.DialogWide, "首次连接，请核对主机指纹", func() {
			ui.Column(c).FillWidth().Gap(kit.DialogGap).ObserveInput(func(ev ui.InputEvent) {
				switch ev.Kind {
				case ui.InputKeyDown, ui.InputKeyUp, ui.InputPointerDown:
					d.held = ev.Repeat
				}
			}).Children(func() {
				if p.ByAgent {
					kit.Muted(c, agentOrigin)
				}
				ui.Text(c, "确认以下主机指纹无误后再连接。").FillWidth()
				kit.CodeBox(c).Children(func() {
					kit.Muted(c, "主机 "+p.Host)
					kit.Muted(c, "指纹")
					ui.Text(c, p.Fingerprint).Font("monospace").FontSize(kit.FontSmall).Selectable()
				})
				// Trusting a key weakens nothing only once it is checked: Enter backs out (the Enter rule), and
				// not even that by the Enter still held from connecting.
				var lead func()
				trustAll := false
				if p.Many {
					lead = func() {
						a.cancelManyButton(c)
						trustAll = a.trustManyButton(c)
					}
				}
				if kit.DialogButtonsWith(c, &open, "", "信任并连接", false, kit.ButtonsOptions{Lead: lead, FocusCancel: true, Ignore: d.held}) || trustAll {
					p.TrustRest = trustAll // written before the send, read after the receive
					d.answer([]string{})
				}
			})
		})
		if !open {
			d.answer(nil)
		}
	case PromptHostKeyChanged:
		if d.changedAsk {
			open := true
			switch kit.Alert(c, &open, "确定更新主机指纹？", "只在服务器重装了系统或更换了主机密钥时更新。", kit.BackOut("断开"), kit.Action("更新指纹并连接", true)) {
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
		// The one exception to the dialogs' button order (docs/v2/UI-SPEC.md): the title in red, and the safe
		// answer, 断开, is the primary button, with the focus.
		kit.Dialog(c, &open, func() {
			ui.Column(c).Width(kit.DialogWide).Gap(kit.DialogGap).Children(func() {
				kit.DialogTitle(c, "主机指纹已变化").TextColor(t.Danger)
				if p.ByAgent {
					kit.Muted(c, agentOrigin)
				}
				ui.Text(c, "主机指纹与已保存的指纹不一致。原因可能是服务器重装了系统，也可能是连接遭到劫持。确认安全前不要继续。").FillWidth()
				kit.CodeBoxTone(c, kit.ToneDanger).Children(func() {
					kit.Muted(c, "主机 "+p.Host)
					kit.Muted(c, "已保存的指纹")
					ui.Text(c, p.OldFingerprint).Font("monospace").FontSize(kit.FontSmall).Selectable()
					kit.Muted(c, "当前指纹")
					ui.Text(c, p.Fingerprint).Font("monospace").FontSize(kit.FontSmall).Selectable().TextColor(t.Danger)
				})
				ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
					if p.Many {
						a.cancelManyButton(c)
						ui.Spacer(c).Grow(1)
					}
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
		kit.FormDialog(c, &open, kit.DialogNarrow, p.Title, func() {
			if p.ByAgent {
				kit.Muted(c, agentOrigin)
			}
			if p.Host != "" {
				kit.Muted(c, p.Host)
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
				}).FillWidth().Gap(kit.FormGap)
			}
			if stacked && p.CanRemember {
				ui.Checkbox(c, &d.remember, "记住密码")
			}
			label := "继续"
			if p.Kind == PromptPassword {
				label = "连接"
			}
			var lead func()
			if p.Many {
				lead = func() { a.cancelManyButton(c) }
			}
			if kit.DialogButtonsWith(c, &open, "", label, false, kit.ButtonsOptions{Lead: lead}) || submitted {
				d.answer(append([]string{}, d.answers...))
			}
		})
		if !open && len(d.prompts) > 0 && d.prompts[0] == p {
			d.answer(nil)
		}
	}
}
