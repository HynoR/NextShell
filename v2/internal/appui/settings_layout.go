package appui

import (
	"fmt"

	"github.com/egoist/mygo/ui"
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
		ui.Column(c).FillWidth().Padding(0, CardPadX).Gap(1).Dividers(1, t.Border).
			Radius(PanelRadius).Border(1, t.Border).Background(t.Surface).
			Children(func() { fn(&settingsCard{c: c, a: a}) })
		if note != "" {
			ui.Text(c, note).FontSize(FontSmall).TextColor(t.TextMuted).Padding(0, CardPadX)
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
	ui.Row(c.Key("group-"+title)).FillWidth().MinHeight(20).Padding(0, CardPadX).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(FontBody).FontWeight(600).TextColor(t.TextMuted)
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
			lbl = ui.Text(c, label).FontSize(FontBody)
			ui.Icon(c, appIcons["info"]).FontSize(IconTiny).TextColor(t.TextMuted).Tooltip(h.info)
		})
	} else if label != "" {
		lbl = ui.Text(c, label).FontSize(FontBody)
	}
	if h.text != "" {
		desc = ui.Text(c, h.text).FontSize(FontSmall).TextColor(toneColor(t, h.tone))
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
	r := ui.Row(c.Key("row-"+label)).FillWidth().MinHeight(RowMinH).Padding(RowPadY, 0).Gap(16).AlignItems(ui.Center).Children(func() {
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
		s := ui.Select(k.c, v, opts).Label(label).Width(CtrlSelect)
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
	color := ui.Hex(*hex)
	k.row(label, hint{}, func() ui.Element {
		w := ui.ColorWell(k.c, &color).Label(label)
		if w.Changed() {
			*hex = hexColor(color)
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
	return ui.Row(k.c.Key(key)).FillWidth().MinHeight(RowMinH).Padding(RowPadY, 0).Gap(10).AlignItems(ui.Center).Children(fn)
}

// empty is the centred line of a list with nothing in it; col is TextMuted, or Danger for an error.
func (k *settingsCard) empty(text string, col ui.Color) {
	ui.Text(k.c, text).FontSize(FontSmall).TextColor(col).AlignSelf(ui.Center).Padding(16, 0)
}

// bar is the card's own actions: a footer (call last) or a toolbar (call first). note sits at the left,
// in its tone's color.
func (k *settingsCard) bar(note hint, fn func()) {
	c := k.c
	ui.Row(c.Key("bar")).FillWidth().MinHeight(RowMinH).Padding(RowPadY, 0).Gap(8).AlignItems(ui.Center).Children(func() {
		if note.text != "" {
			n := ui.Text(c, note.text).FontSize(FontSmall).TextColor(toneColor(c.Theme(), note.tone)).Grow(1).MinWidth(0)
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
func (k *settingsCard) link(label string) bool {
	c, t := k.c, k.c.Theme()
	b := plainButton(c.Key("link-"+label), label).FillWidth().MinHeight(RowMinH).Padding(RowPadY, 0).Gap(8).AlignItems(ui.Center)
	col := t.Text
	if b.Hovered() {
		col = t.Accent
	}
	b.Children(func() {
		ui.Text(c, label).FontSize(FontBody).TextColor(col).Grow(1)
		// The glyph sits inside its box: pulled out so its tip ends where the other rows' controls do.
		ui.Icon(c, appIcons["chevron-right"]).FontSize(IconSmall).TextColor(t.TextMuted).MarginEnd(-4)
	})
	return b.Clicked()
}

// well is a read-only value box w wide, with a faint tint over the card so it reads as not typed into (the
// page colour would be darker than the card in the dark theme, and look more like an input than inputs do). It is as
// tall as a text input, so it lines up with the inputs and buttons beside it.
func well(c *ui.Context, w float32, fn func()) {
	t := c.Theme()
	ui.Row(c).Width(w).MinWidth(0).MinHeight(CtrlH).Padding(0, 10).AlignItems(ui.Center).Radius(t.Radius).Border(1, t.Border).Background(wellFill(t)).Children(fn)
}

// primaryButton is the card's main action. Until it can be used it is a plain disabled button: a dimmed
// filled one puts dark text on mid-blue in the dark theme, which can hardly be read.
func primaryButton(c *ui.Context, label string, disabled bool) ui.Element {
	if disabled {
		return ui.Button(c, label).Disabled(true)
	}
	return ui.PrimaryButton(c, label)
}

// wellFill is the fill of read-only values: wells and read-only inputs alike.
func wellFill(t *ui.Theme) ui.Color { return t.Text.Alpha(.04) }

// wellWide is the width of a well followed by one CtrlBtn button: together they are CtrlWide, so the well
// starts where the text inputs of the same card do.
const wellWide = CtrlWide - CtrlBtn - 8

// rowEnd pulls a ghost button that ends a row out by its own inset, so its text ends where the bordered
// controls of the other rows do.
func rowEnd(e ui.Element) ui.Element { return e.MarginEnd(-ghostPadX) }

// pathRow is a row with a local path chosen with a native panel: [value][选择…][清除]. Nothing is typed;
// optional paths (empty != "") can be cleared back to the default.
func (k *settingsCard) pathRow(label string, h hint, empty string, value *string, o FilePick) {
	c, t := k.c, k.c.Theme()
	k.valueRow(label, h, func() {
		shown, col := *value, t.Text
		if shown == "" {
			shown, col = empty, t.TextMuted
		}
		well(c, wellWide, func() {
			// The default is muted, not italic: slanted CJK glyphs look broken.
			ui.Text(c, shown).Label(label + " " + *value).FontSize(FontBody).SingleLine().TruncateMiddle().Grow(1).MinWidth(0).TextColor(col).Tooltip(*value)
		})
		if ui.Button(c, "选择…").Label("选择" + label).Width(CtrlBtn).Clicked() {
			if o.Title == "" {
				o.Title = label
			}
			if *value != "" {
				o.DefaultPath = *value
			}
			k.a.pick(o, func(p []string) { *value = p[0] })
		}
		if *value != "" && empty != "" && rowEnd(ghost(c, "清除", "").Label("清除"+label)).Clicked() {
			*value = ""
		}
	})
}

// pill is a short status word or a count on its own tint; the dark theme needs a stronger tint to show it.
func pill(c *ui.Context, text string, col ui.Color) ui.Element {
	tint := float32(.12)
	if c.Theme().Dark {
		tint = .2
	}
	return ui.Box(c).Padding(1, 8).Radius(RadiusFull).Background(col.Alpha(tint)).Shrink(0).Children(func() {
		ui.Text(c, text).FontSize(FontCaption).TextColor(col).SingleLine()
	})
}

// dangerGhost is a per-row remove; it comes last in its row, so it ends on the row's right edge.
func dangerGhost(c *ui.Context, label string) ui.Element {
	return rowEnd(ghost(c, label, "").TextColor(c.Theme().Danger))
}

// dangerSecondary is a destructive action that asks first: a bordered button with red text.
func dangerSecondary(c *ui.Context, label string) ui.Element {
	return ui.Button(c, label).TextColor(c.Theme().Danger)
}

// hexColor is the #rrggbb the preferences keep.
func hexColor(c ui.Color) string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }
