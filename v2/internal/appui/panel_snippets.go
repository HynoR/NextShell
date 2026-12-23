package appui

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/commandtemplate"
	"nextshell.dev/v2/internal/model"
)

type snippetsState struct {
	checks        kit.Checks // the snippet editor's
	err           string     // the editor's failed save
	search, group string
	selected      string    // the snippet clicked, whose text is in the command bar
	doubled       time.Time // when a row was double clicked
	// renaming is the group whose header is an inline text field.
	renaming, renameTo string

	// editor is the 新建 / 编辑片段 dialog.
	editing bool
	draft   model.Command

	// params fills a snippet's [#参数] before sending it.
	paramsOpen, paramsAll bool
	params                []commandParameter
	paramsFor             model.Command
	paramChecks           kit.Checks

	// command is the free text 发送命令 dialog with the send history.
	commandOpen bool
	command     string
}

type commandParameter struct{ Key, Value string }

func (s *snippetsState) init() { s.group = "全部" }

func commandMatches(v model.Command, q, group string) bool {
	return (group == "全部" || v.Group == group) && strings.Contains(strings.ToLower(v.Name+" "+v.Group+" "+v.Description+" "+v.Text), strings.ToLower(strings.TrimSpace(q)))
}
func appendCR(v model.Command) bool { return v.AppendCR == nil || *v.AppendCR }

// runSnippet sends v to the active session, or to all after a confirmation,
// asking for its parameters first when it has any.
func (a *App) runSnippet(v model.Command, all bool) {
	if keys := commandtemplate.Keys(v.Text); len(keys) > 0 {
		s := &a.snippets
		old := map[string]string{}
		if s.paramsFor.ID == v.ID {
			for _, p := range s.params {
				old[p.Key] = p.Value
			}
		}
		s.params = nil
		for _, k := range keys {
			s.params = append(s.params, commandParameter{k, old[k]})
		}
		s.paramsFor, s.paramsAll, s.paramsOpen = v, all, true
		s.paramChecks.Reset()
		return
	}
	a.sendText(v.Text, all, appendCR(v))
}

// sendText sends text to the active session or, after a confirmation, to all of them.
func (a *App) sendText(text string, all, cr bool) {
	if all {
		a.sendToAll(text, cr)
		return
	}
	if a.current() == nil {
		a.toast("请先打开一个会话")
		return
	}
	if e := a.P.ExecuteCommand(a.activeID(), text, cr); e != nil {
		a.fail(e)
		return
	}
	a.tabs.term.Focus()
}

// sendToAll asks, naming every tab the text goes to, then sends it to those tabs alone: a tab opened
// meanwhile is not one the user agreed to. Disconnected tabs are left out and counted.
func (a *App) sendToAll(text string, cr bool) {
	var targets []*Session
	var names, titles []string
	for _, s := range a.Tabs {
		if a.P.Exited(s.ID) {
			continue
		}
		title := a.tabTitle(s)
		name := title
		if s.ByAgent {
			name += "（Agent 打开）"
		}
		targets, names, titles = append(targets, s), append(names, name), append(titles, title)
	}
	if len(targets) == 0 {
		a.toast("没有已连接的会话")
		return
	}
	msg := fmt.Sprintf("将向以下 %d 个会话发送：\n%s", len(targets), listNames(names, 10))
	if skipped := len(a.Tabs) - len(targets); skipped > 0 {
		msg += fmt.Sprintf("\n\n已跳过 %d 个已断开的会话。", skipped)
	}
	a.confirmDangerCode("发送到全部会话？", msg, text, fmt.Sprintf("发送到 %d 个会话", len(targets)), func() {
		var failed, detail []string
		for i, s := range targets {
			if e := a.P.ExecuteCommand(s.ID, text, cr); e != nil {
				failed, detail = append(failed, titles[i]), append(detail, titles[i]+"："+e.Error())
			}
		}
		if len(failed) == 0 {
			a.toast(fmt.Sprintf("已发送到 %d 个会话", len(targets)))
			return
		}
		a.failAs(fmt.Sprintf("%d 个会话发送失败：%s", len(failed), strings.Join(failed, "、")), strings.Join(detail, "\n"))
	})
}

// listNames puts one name to a line, the first max of them.
func listNames(names []string, max int) string {
	shown := "· " + strings.Join(names[:min(len(names), max)], "\n· ")
	if len(names) > max {
		shown += fmt.Sprintf("\n… 另有 %d 个", len(names)-max)
	}
	return shown
}

// snippetsActions is 新建片段 and 发送命令…, drawn in the workbench tab row.
func (a *App) snippetsActions(c *ui.Context) {
	if kit.Ghost(c, "新建片段", "plus").Clicked() {
		a.editSnippet(model.Command{Group: "默认"})
	}
	if kit.Ghost(c, "发送命令…", "terminal").Clicked() {
		a.snippets.commandOpen = true
	}
}

func (a *App) snippetsPanel(c *ui.Context) {
	s := &a.snippets
	groups := []string{"全部"}
	for _, v := range a.Data.Commands {
		if !slices.Contains(groups, v.Group) {
			groups = append(groups, v.Group)
		}
	}
	kit.PanelToolbar(c).Children(func() {
		field := ui.SearchField(c, &s.search).Label("搜索片段").Placeholder("搜索名称 / 命令 / 分组").Grow(1).MinWidth(0)
		if a.activeTool() == nil && a.activeEditor() == nil { // else ⌘F is the tool's search, or the editor's find
			kit.SearchKeys(c, field)
		}
		if len(groups) > 2 {
			ui.Select(c, &s.group, groups).Label("片段分组").Width(100)
		}
	})
	ui.Scroll(c).Grow(1).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Padding(4, 8).Gap(2).Children(func() {
			if len(a.Data.Commands) == 0 {
				kit.EmptyState(c, "暂无片段", "点击填入命令栏，双击发送")
				return
			}
			visible := 0
			last := ""
			for _, v := range a.Data.Commands {
				if !commandMatches(v, s.search, s.group) {
					continue
				}
				if visible == 0 || v.Group != last {
					a.snippetGroupHeader(c, v.Group)
					last = v.Group
				}
				visible++
				a.snippetRow(c, v)
			}
			if visible == 0 {
				kit.NoMatch(c, "没有匹配的片段")
			}
		})
	})
}

// snippetRow is a snippet of the list. A click selects it and fills the command bar, which sends nothing;
// the ▶ button on the row under the pointer (or the selected one) and a double click send it, to the
// session whose name the button's tooltip says.
func (a *App) snippetRow(c *ui.Context, v model.Command) {
	t := c.Theme()
	s := &a.snippets
	selected := s.selected == v.ID
	row := kit.RowButton(c.Key(v.ID), "片段 "+v.Name).Padding(6, 6, 6, 8).Gap(6).AlignItems(ui.Center)
	if tip := snippetTip(v); tip != "" {
		row.Tooltip(tip)
	}
	if selected {
		kit.SelectedRow(t, row, false)
	}
	a.snippetMenu(row, v)
	var send, all ui.Element
	row.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).AlignItems(ui.Start).Children(func() {
			ui.Text(c, v.Name).SingleLine()
			ui.Text(c, firstLine(v.Text)).Font("monospace").FontSize(kit.FontCaption).TextColor(t.TextMuted).SingleLine()
		})
		n := 0 // the sessions are counted for the row under the pointer only, not for every row
		if selected || row.Hovered() {
			n = a.liveSessions()
		}
		if n > 1 {
			// With one session the ▶ does the same: the button to all shows only when there are several.
			// It asks first, as 发送到全部会话… of the menu does.
			all = kit.IconButtonTip(c.Key("send-all-"+v.ID), "全部会话 "+v.Name, fmt.Sprintf("发送到全部 %d 个会话…", n), "broadcast")
		}
		if selected || row.Hovered() {
			tip := "请先打开一个会话"
			if cur := a.current(); cur != nil {
				tip = "发送到 " + a.tabTitle(cur)
			}
			send = kit.IconButtonTip(c.Key("send-"+v.ID), "发送 "+v.Name, tip, "play").TextColor(kit.AccentInk(t)).Disabled(a.current() == nil)
		}
	})
	switch {
	case row.DoubleClicked():
		s.doubled = a.now() // the release of this click comes in a frame of its own
		a.later(func() { a.sendSnippet(v) })
	case send.Clicked():
		a.later(func() { a.sendSnippet(v) })
	case all.Clicked():
		a.later(func() {
			s.selected = v.ID
			a.runSnippet(v, true)
		})
	case row.Clicked() && a.now().Sub(s.doubled) > 400*time.Millisecond:
		a.later(func() {
			s.selected = v.ID
			a.fillCommandBar(v)
		})
	// The keys of every list (docs/v2/UI-SPEC.md): F2 edits, Delete or ⌘⌫ deletes after asking.
	case row.Shortcut(0, ui.KeyF2):
		a.later(func() { a.editSnippet(v) })
	case row.Shortcut(0, ui.KeyDelete), row.Shortcut(ui.Cmd, ui.KeyBackspace):
		a.later(func() { a.confirmDelete("command", "片段", v.Name, v.ID, "删除后无法恢复。") })
	}
}

// sendSnippet sends v to the active session, and takes it out of the command bar, where it waited.
func (a *App) sendSnippet(v model.Command) {
	if b := &a.cmdbar; b.snippet != nil && b.snippet.ID == v.ID && b.text == v.Text {
		b.text, b.snippet = "", nil
	}
	a.snippets.selected = v.ID
	a.runSnippet(v, false)
}

// snippetTip is what a snippet's row says under the pointer: its description, and the whole command
// when the row's second line cannot show it (several lines, or too long). Nothing when the row says it all.
func snippetTip(v model.Command) string {
	desc, full := strings.TrimSpace(v.Description), strings.TrimSpace(v.Text)
	long := strings.Contains(full, "\n") || utf8.RuneCountInString(full) > 60
	switch {
	case desc != "" && long:
		return desc + "\n\n" + full
	case desc != "":
		return desc
	case long:
		return full
	}
	return ""
}

// liveSessions counts the sessions a snippet sent to all would reach.
func (a *App) liveSessions() int {
	n := 0
	for _, s := range a.Tabs {
		if !a.P.Exited(s.ID) {
			n++
		}
	}
	return n
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func (a *App) snippetMenu(e ui.Element, v model.Command) {
	e.ContextMenu(func(m *ui.Menu) {
		if m.Item("发送到当前会话").Chosen() {
			a.later(func() { a.runSnippet(v, false) })
		}
		if m.Item("发送到全部会话…").Chosen() {
			a.later(func() { a.runSnippet(v, true) })
		}
		m.Separator()
		if m.Item("编辑…").Chosen() {
			a.later(func() { a.editSnippet(v) })
		}
		if m.Item("复制命令").Chosen() {
			a.copy(v.Text, "命令")
		}
		if m.Item("另存为副本…").Chosen() {
			a.later(func() {
				v.ID = ""
				v.Name += " 副本"
				if a.readOnly(v.ScopeID()) { // which takes none: the copy is this device's
					v.Meta = model.Meta{}
				}
				a.editSnippet(v)
			})
		}
		if len(a.Data.Spaces) > 0 && !a.readOnly(v.ScopeID()) {
			m.Submenu("移动到", func(m *ui.Menu) { a.snippetMoveItems(m, v) })
		}
		m.Separator()
		if m.Item("删除…").Danger().Chosen() {
			a.later(func() {
				a.confirmDelete("command", "片段", v.Name, v.ID, "删除后无法恢复。")
			})
		}
	})
}

// snippetMoveItems offers 本机 and the writable spaces; the one v is in is marked.
func (a *App) snippetMoveItems(m *ui.Menu, v model.Command) {
	offer := func(scope string) {
		here := v.ScopeID() == scope
		if m.Item(a.scopeName(scope)).ID("to "+scope).Radio(here).Chosen() && !here {
			a.later(func() { a.moveSnippet(v, scope) })
		}
	}
	offer(model.LocalScope)
	for _, sp := range a.Data.Spaces {
		if sp.Writable {
			offer(sp.ID)
		}
	}
}

func (a *App) editSnippet(v model.Command) {
	a.snippets.draft = v
	a.snippets.editing, a.snippets.err = true, ""
	a.snippets.checks.Reset()
}
func (a *App) snippetDialogs(c *ui.Context) {
	s := &a.snippets
	if s.editing {
		title := "新建片段"
		if s.draft.ID != "" {
			title = "编辑片段"
		}
		k := &s.checks
		k.Begin()
		enter := false // Enter in a one-line field, or ⌘S, saves
		kit.FormDialog(c, &s.editing, kit.DialogWide, title, func() {
			ui.Form(c, func() {
				k.Mark(ui.Field(c, "名称", func() {
					kit.Submitted(k.Watch("名称", ui.TextInput(c, &s.draft.Name).Label("片段名称").AutoFocus().Grow(1)), []*bool{&enter})
				}).FillWidth(), "名称", required(s.draft.Name, "请输入名称"), false)
				kit.Field(c, "分组", &s.draft.Group, &enter)
				kit.Field(c, "说明", &s.draft.Description, &enter)
				k.Mark(ui.Field(c, "命令", func() {
					k.Watch("命令", ui.TextArea(c, &s.draft.Text).Label("命令").Font("monospace").Height(110).Grow(1))
				}).Description("用 [#参数名] 定义参数，发送前填写").FillWidth(), "命令", required(s.draft.Text, "请输入命令"), false)
				cr := appendCR(s.draft)
				kit.Toggle(c, "发送后按回车", &cr)
				s.draft.AppendCR = &cr
			}).FillWidth().Gap(kit.FormGap)
			if kit.DialogButtons(c, &s.editing, s.err, "保存片段", !k.OK()) || (enter || c.Shortcut(ui.Cmd, ui.KeyS)) && k.Try() {
				v := s.draft
				if v.ID == "" {
					v.ID = a.P.NewID()
				}
				if e := a.P.SaveCommand(v); e != nil {
					s.err = worded(e)
				} else {
					s.editing, s.err = false, ""
					a.reload()
				}
			}
		})
	}
	if s.paramsOpen {
		kit.FormDialog(c, &s.paramsOpen, kit.DialogNarrow, s.paramsFor.Name, func() {
			enter := false // Enter in a parameter sends, once none is empty; the button sends them as they are
			k := &s.paramChecks
			k.Begin()
			ui.Form(c, func() {
				for i := range s.params {
					p := &s.params[i]
					k.Mark(ui.Field(c.Key("param-"+p.Key), p.Key, func() {
						in := ui.TextInput(c, &p.Value).Label(p.Key).Grow(1)
						if i == 0 {
							in.AutoFocus()
						}
						kit.Submitted(in, []*bool{&enter})
					}).FillWidth(), p.Key, required(p.Value, "请填写"), false)
				}
			}).FillWidth().Gap(kit.FormGap)
			text := s.render()
			kit.CodeBox(c).Children(func() {
				ui.Text(c, text).Font("monospace").FontSize(kit.FontSmall).FillWidth().Selectable()
				kit.Muted(c, "参数原样替换，不做 shell 转义").FontSize(kit.FontCaption)
			})
			label := "发送"
			if s.paramsAll {
				label = "发送到全部会话…"
			}
			if kit.DialogButtons(c, &s.paramsOpen, "", label, false) || enter && k.Try() {
				s.paramsOpen = false
				a.sendText(text, s.paramsAll, appendCR(s.paramsFor))
			}
		})
	}
	if s.commandOpen {
		a.commandDialog(c)
	}
}
func (s *snippetsState) render() string {
	params := map[string]string{}
	for _, v := range s.params {
		params[v.Key] = v.Value
	}
	return commandtemplate.Render(s.paramsFor.Text, params)
}

// commandDialog sends typed commands and keeps their history.
func (a *App) commandDialog(c *ui.Context) {
	s := &a.snippets
	kit.FormDialog(c, &s.commandOpen, kit.DialogWide, "发送命令", func() {
		ui.Field(c, "命令", func() {
			ui.TextInput(c, &s.command).Label("命令输入").Placeholder("回车发送到当前会话").Font("monospace").Grow(1).AutoFocus().OnTextKey(func(k ui.TextKey) bool {
				if text := k.Text(); k.Key == ui.KeyEnter && strings.TrimSpace(text) != "" {
					k.SetText("")
					a.sendCommand(text, false)
					return true
				}
				return false
			})
		}).Description("命令会存入历史，不要在此输入密码").FillWidth()
		if len(a.Data.History) > 0 {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				kit.Muted(c, "最近发送").Grow(1)
				if kit.Ghost(c, "清空历史", "").Clicked() {
					a.confirmDanger("清空命令历史？", "删除全部本地历史，无法恢复。", "清空历史", func() {
						a.report(a.P.SaveHistory(nil), "")
						a.reload()
					})
				}
			})
			ui.Scroll(c).MaxHeight(200).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Gap(2).Children(func() {
					for i := len(a.Data.History) - 1; i >= 0; i-- {
						h := a.Data.History[i]
						row := kit.RowButton(c.Key(fmt.Sprint("history-", i)), h).Padding(4, 8)
						index := i
						row.ContextMenu(func(m *ui.Menu) {
							if m.Item("存为片段…").Chosen() {
								a.later(func() {
									s.commandOpen = false
									a.editSnippet(model.Command{Group: "默认", Name: firstLine(h), Text: h})
								})
							}
							if m.Item("删除").Danger().Chosen() {
								a.later(func() {
									next := append(append([]string{}, a.Data.History[:index]...), a.Data.History[index+1:]...)
									a.report(a.P.SaveHistory(next), "")
									a.reload()
								})
							}
						})
						row.Children(func() { ui.Text(c, h).Font("monospace").FontSize(kit.FontSmall).SingleLine() })
						if row.Clicked() {
							s.command = h
						}
					}
				})
			})
		}
		empty := strings.TrimSpace(s.command) == ""
		all := func() {
			if ui.Button(c, "发送到全部会话…").Disabled(empty || len(a.Tabs) == 0).Clicked() {
				a.sendCommand(s.command, true)
			}
		}
		if kit.DialogButtonsWith(c, &s.commandOpen, "", "发送", empty || a.current() == nil, kit.ButtonsOptions{Extra: all}) {
			a.sendCommand(s.command, false)
		}
	})
}
func (a *App) sendCommand(text string, all bool) {
	a.sendText(text, all, true)
	a.rememberCommand(text)
	a.snippets.command = ""
	if !all {
		a.snippets.commandOpen = false
	}
}

// rememberCommand adds text to the saved command history, the newest last; a repeat moves to the end.
func (a *App) rememberCommand(text string) {
	history := append(slices.DeleteFunc(slices.Clone(a.Data.History), func(h string) bool { return h == text }), text)
	if len(history) > 100 {
		history = history[len(history)-100:]
	}
	a.report(a.P.SaveHistory(history), "")
	a.reload()
}

// snippetGroupHeader names a group; its menu renames or deletes the whole group.
func (a *App) snippetGroupHeader(c *ui.Context, group string) {
	s := &a.snippets
	if s.renaming == group {
		in := ui.TextInput(c.Key("group-rename"), &s.renameTo).Label("分组名称").AutoFocus().FillWidth().Height(24).FontSize(kit.FontSmall).Margin(6, 0, 2, 0).OnTextKey(escapeCancels(func() { s.renaming = "" }))
		if in.Submitted() {
			a.renameSnippetGroup(group, strings.TrimSpace(s.renameTo))
		}
		return
	}
	n := 0
	for _, v := range a.Data.Commands {
		if v.Group == group {
			n++
		}
	}
	kit.SectionLabel(c, group).Padding(8, 6, 2, 6).Label("分组 " + group).ContextMenu(func(m *ui.Menu) {
		if m.Item("重命名分组").Chosen() {
			s.renaming, s.renameTo = group, group
		}
		if m.Item("删除分组…").Danger().Chosen() {
			a.later(func() {
				a.confirmDanger(fmt.Sprintf("删除分组「%s」？", group), fmt.Sprintf("分组里的 %d 个片段会一起删除，无法恢复。", n), fmt.Sprintf("删除 %d 个片段", n), func() {
					for _, v := range a.Data.Commands {
						if v.Group == group {
							if e := a.P.Delete("command", v.ID); e != nil {
								a.fail(e)
								break
							}
						}
					}
					a.reload()
					s.group = "全部"
				})
			})
		}
	})
}
func (a *App) renameSnippetGroup(from, to string) {
	s := &a.snippets
	s.renaming = ""
	if to == "" || to == from {
		return
	}
	for _, v := range a.Data.Commands {
		if v.Group == from {
			v.Group = to
			if e := a.P.SaveCommand(v); e != nil {
				a.fail(e)
				break
			}
		}
	}
	a.reload()
	if s.group == from {
		s.group = to
	}
}
