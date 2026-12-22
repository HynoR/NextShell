package appui

import (
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
)

// The building blocks of the settings pages: every page is a column of titled cards, every card a
// column of rows with the label on the left and the controls on the right edge. Each helper that draws
// into a card adds exactly one child to the card's body, so the card's Dividers fall between rows.

// settingsCard is the body of a section being built.
type settingsCard struct {
	c *ui.Context
	a *App
}

// section is a titled card; note is the one muted line under it ("" for none).
func (a *App) section(c *ui.Context, title, note string, fn func(k *settingsCard)) ui.Element {
	return a.sectionWith(c, title, note, nil, fn)
}

// sectionWith adds trailing content at the right end of the title line (a count, 复制全部).
func (a *App) sectionWith(c *ui.Context, title, note string, trailing func(), fn func(k *settingsCard)) ui.Element {
	t := c.Theme()
	return ui.Column(c.Key("sec-" + title)).FillWidth().Gap(6).Children(func() {
		a.sectionTitle(c, title, trailing)
		kit.Card(c).FillWidth().Padding(0, kit.CardPadX).Gap(1).Dividers(1, t.Border).
			Children(func() { fn(&settingsCard{c: c, a: a}) })
		if note != "" {
			ui.Text(c, note).FontSize(kit.FontSmall).TextColor(t.TextMuted).Padding(0, kit.CardPadX)
		}
	})
}

// sectionTitle is the muted line above a card, or above content that draws its own cards. It is inset
// as the card's rows are, so the title lines up with their labels and its trailing content with their controls.
func (a *App) sectionTitle(c *ui.Context, title string, trailing func()) {
	if title == "" && trailing == nil {
		return
	}
	t := c.Theme()
	ui.Row(c.Key("group-"+title)).FillWidth().MinHeight(20).Padding(0, kit.CardPadX).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(kit.FontBody).FontWeight(600).TextColor(t.TextMuted)
		if trailing != nil {
			ui.Spacer(c)
			trailing()
		}
	})
}

// tone colors a row's help line.
type tone int

const (
	toneMuted tone = iota
	toneWarn
	toneDanger
)

// hint is the help line under a row's label; tip says more on hover. info, when set, is an ⓘ beside the
// label whose tooltip holds a fact about the row that does not need to be read every time.
type hint struct {
	text, tip, info string
	tone            tone
}

func help(s string) hint      { return hint{text: s} }
func warn(s, tip string) hint { return hint{text: s, tip: tip, tone: toneWarn} }
func danger(s string) hint    { return hint{text: s, tone: toneDanger} }
func toneColor(t *ui.Theme, k tone) ui.Color {
	return [...]ui.Color{t.TextMuted, t.Warning, t.Danger}[k]
}

// hintFor is what is wrong with the field, in the danger color, else h.
func (s *settingsState) hintFor(label string, h hint) hint {
	for _, v := range s.problems {
		if v.field == label {
			return danger(v.msg)
		}
	}
	return h
}

// hintText is the label and its help line, stacked.
func (k *settingsCard) hintText(label string, h hint) (lbl, desc ui.Element) {
	c, t := k.c, k.c.Theme()
	if label != "" && h.info != "" {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			lbl = ui.Text(c, label).FontSize(kit.FontBody)
			ui.Icon(c, kit.Icons["info"]).FontSize(kit.IconTiny).TextColor(t.TextMuted).Tooltip(h.info)
		})
	} else if label != "" {
		lbl = ui.Text(c, label).FontSize(kit.FontBody)
	}
	if h.text != "" {
		desc = ui.Text(c, h.text).FontSize(kit.FontSmall).TextColor(toneColor(t, h.tone))
		if h.tip != "" {
			desc.Tooltip(h.tip)
		}
	}
	return lbl, desc
}

// row draws one setting. ctl builds the right-hand cluster and returns the control the label names;
// valueRow is for a cluster that holds only buttons and values, which keep their own names.
func (k *settingsCard) row(label string, h hint, ctl func() ui.Element) ui.Element {
	c := k.c
	var lbl, desc, ctrl ui.Element
	r := ui.Row(c.Key("row-"+label)).FillWidth().MinHeight(kit.RowMinH).Padding(kit.RowPadY, 0).Gap(16).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() { lbl, desc = k.hintText(label, h) })
		ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Children(func() { ctrl = ctl() })
	})
	ctrl.LabelledBy(lbl) // nothing on ui.Element{}
	if h.text != "" {
		ctrl.DescribedBy(desc)
	}
	ctrl.Invalid(h.tone == toneDanger)
	return r
}

// valueRow is a row whose cluster names nothing: ctl draws only buttons and values.
func (k *settingsCard) valueRow(label string, h hint, ctl func()) {
	k.row(label, h, func() ui.Element {
		ctl()
		return ui.Element{}
	})
}

// switchRow is a row with a switch; it reports a change.
func (k *settingsCard) switchRow(label string, h hint, on *bool) (changed bool) {
	k.row(label, h, func() ui.Element {
		sw := ui.Switch(k.c, on).Label(label)
		changed = sw.Changed()
		return sw
	})
	return changed
}

// textRow is a row with a text input w wide; it returns the input for its placeholder and tooltip.
func (k *settingsCard) textRow(label string, h hint, v *string, w float32) ui.Element {
	var in ui.Element
	k.row(label, h, func() ui.Element {
		in = ui.TextInput(k.c, v).Label(label).Width(w)
		return in
	})
	return in
}

// selectRow is a row with a Select; it reports a change.
func (k *settingsCard) selectRow(label string, h hint, v *string, opts []string) (changed bool) {
	k.row(label, h, func() ui.Element {
		s := ui.Select(k.c, v, opts).Label(label).Width(kit.CtrlSelect)
		changed = s.Changed()
		return s
	})
	return changed
}

// segRow is a row with a segmented control; it reports a change.
func (k *settingsCard) segRow(label string, h hint, i *int, opts ...string) (changed bool) {
	k.row(label, h, func() ui.Element {
		s := ui.Segmented(k.c, i, opts...).Label(label)
		changed = s.Changed()
		return s
	})
	return changed
}

// colorRow edits a #rrggbb preference with a color well.
func (k *settingsCard) colorRow(label string, hex *string) {
	color := kit.ParseColor(*hex)
	k.row(label, hint{}, func() ui.Element {
		w := ui.ColorWell(k.c, &color).Label(label)
		if w.Changed() {
			*hex = kit.HexColor(color)
		}
		return w
	})
}

// block is stacked, full-width content under an optional label; the caller names its control.
func (k *settingsCard) block(label string, h hint, fn func()) { k.blockWith(label, h, nil, fn) }

// blockWith puts trailing (a button that acts on the whole block) at the right end of the label line.
func (k *settingsCard) blockWith(label string, h hint, trailing func(), fn func()) {
	c := k.c
	ui.Column(c.Key("blk-"+label)).FillWidth().Padding(12, 0).Gap(8).Children(func() {
		if label != "" || h.text != "" || trailing != nil {
			ui.Row(c).FillWidth().Gap(16).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() { k.hintText(label, h) })
				if trailing != nil {
					ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Children(trailing)
				}
			})
		}
		fn()
	})
}

// item is one entry of a list card: as tall as a setting's row when it is one line.
func (k *settingsCard) item(key string, fn func()) ui.Element {
	return ui.Row(k.c.Key(key)).FillWidth().MinHeight(kit.RowMinH).Padding(kit.RowPadY, 0).Gap(10).AlignItems(ui.Center).Children(fn)
}

// empty is the centred line of a list with nothing in it; col is TextMuted, or Danger for an error.
func (k *settingsCard) empty(text string, col ui.Color) {
	ui.Text(k.c, text).FontSize(kit.FontSmall).TextColor(col).AlignSelf(ui.Center).Padding(16, 0)
}

// bar is the card's own actions: a footer (call last) or a toolbar (call first). note sits at the left,
// in its tone's color.
func (k *settingsCard) bar(note hint, fn func()) {
	c := k.c
	ui.Row(c.Key("bar")).FillWidth().MinHeight(kit.RowMinH).Padding(kit.RowPadY, 0).Gap(8).AlignItems(ui.Center).Children(func() {
		if note.text != "" {
			n := ui.Text(c, note.text).FontSize(kit.FontSmall).TextColor(toneColor(c.Theme(), note.tone)).Grow(1).MinWidth(0)
			if note.tip != "" {
				n.Tooltip(note.tip)
			}
		} else {
			ui.Spacer(c)
		}
		fn()
	})
}

// link is a whole-row button named by its label, ending in a chevron.
func (k *settingsCard) link(label string) bool { return k.linkWith(label, nil) }

// linkWith puts trailing (a count) before the link's chevron.
func (k *settingsCard) linkWith(label string, trailing func()) bool {
	c, t := k.c, k.c.Theme()
	b := kit.PlainButton(c.Key("link-"+label), label).FillWidth().MinHeight(kit.RowMinH).Padding(kit.RowPadY, 0).Gap(8).AlignItems(ui.Center)
	col := t.Text
	if b.Hovered() {
		col = t.Accent
	}
	b.Children(func() {
		ui.Text(c, label).FontSize(kit.FontBody).TextColor(col).Grow(1)
		if trailing != nil {
			trailing()
		}
		// The glyph sits inside its box: pulled out so its tip ends where the other rows' controls do.
		ui.Icon(c, kit.Icons["chevron-right"]).FontSize(kit.IconSmall).TextColor(t.TextMuted).MarginEnd(-4)
	})
	return b.Clicked()
}

// pathMenu is the menu of known programs a pathRow's 选择… offers: find runs as the button is clicked,
// and what it found is the button's menu until the menu closes.
type pathMenu struct {
	find  func() []Editor
	found []Editor
	open  bool
}

// pathRow is a row with a local path chosen with a native panel: [value][选择…][清除]. Nothing is typed;
// optional paths (empty != "") can be cleared back to the default. With known, 选择… first offers the
// programs it finds.
func (k *settingsCard) pathRow(label string, h hint, empty string, value *string, o FilePick, known *pathMenu) {
	c, t := k.c, k.c.Theme()
	k.valueRow(label, h, func() {
		shown, col := *value, t.Text
		if shown == "" {
			shown, col = empty, t.TextMuted
		}
		kit.Well(c, kit.WellWide, func() {
			// The default is muted, not italic: slanted CJK glyphs look broken.
			ui.Text(c, shown).Label(label + " " + *value).FontSize(kit.FontBody).SingleLine().TruncateMiddle().Grow(1).MinWidth(0).TextColor(col).Tooltip(*value)
		})
		browse := func() {
			if o.Title == "" {
				o.Title = label
			}
			if *value != "" {
				o.DefaultPath = *value
			}
			k.a.pick(o, func(p []string) { *value = p[0] })
		}
		pick := ui.Button(c, "选择…").Label("选择" + label).Width(kit.CtrlBtn)
		switch {
		case known != nil && known.found != nil:
			pick.PopoverMenuButton(func(m *ui.Menu) {
				for _, e := range known.found {
					if m.Item(e.Name).Chosen() {
						*value = e.Path
					}
				}
				m.Separator()
				if m.Item("浏览…").Chosen() {
					browse()
				}
			}, ui.PopoverMenuButtonOptions{Open: &known.open})
			if !known.open {
				known.found = nil // closed: the next click looks again
			}
		case pick.Clicked():
			var found []Editor
			if known != nil {
				found = known.find()
			}
			if len(found) == 0 {
				browse()
				break
			}
			known.found, known.open = found, true
		}
		if *value != "" && empty != "" && kit.RowEnd(kit.Ghost(c, "清除", "").Label("清除"+label)).Clicked() {
			*value = ""
		}
	})
}
