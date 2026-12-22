package kit

import (
	"slices"

	"github.com/egoist/mygo/ui"
)

// Well is a read-only value box w wide, with a faint tint over the card so it reads as not typed into (the
// page colour would be darker than the card in the dark theme, and look more like an input than inputs do). It is as
// tall as a text input, so it lines up with the inputs and buttons beside it.
func Well(c *ui.Context, w float32, fn func()) {
	t := c.Theme()
	ui.Row(c).Width(w).MinWidth(0).MinHeight(CtrlH).Padding(0, 10).AlignItems(ui.Center).Radius(t.Radius).Border(1, t.Border).Background(WellFill(t)).Children(fn)
}

// WellFill is the fill of read-only values: wells and read-only inputs alike.
func WellFill(t *ui.Theme) ui.Color { return t.Text.Alpha(.04) }

// WellWide is the width of a well followed by one CtrlBtn button: together they are CtrlWide, so the well
// starts where the text inputs of the same card do.
const WellWide = CtrlWide - CtrlBtn - 8

// Field is a labeled text input; enter, if given, is set when Enter is pressed in it.
func Field(c *ui.Context, label string, value *string, enter ...*bool) ui.Element {
	return ui.Field(c, label, func() { Submitted(ui.TextInput(c, value).Label(label).Grow(1), enter) }).FillWidth()
}

func Submitted(in ui.Element, enter []*bool) {
	if in.Submitted() && len(enter) > 0 {
		*enter[0] = true
	}
}

func Password(c *ui.Context, label string, value *string, enter ...*bool) ui.Element {
	return ui.Field(c, label, func() { Submitted(ui.TextInput(c, value).Label(label).Password().Grow(1), enter) }).FillWidth()
}

func Choice(c *ui.Context, label string, value *string, options []string) ui.Element {
	return ui.Field(c, label, func() { ui.Select(c, value, options).Label(label).Grow(1) }).FillWidth()
}

func Toggle(c *ui.Context, label string, on *bool) bool {
	changed := false
	ui.Field(c, label, func() { changed = ui.Switch(c, on).Label(label).Changed() }).FillWidth()
	return changed
}

// Pick shows a Select of names and keeps *id in step; none is the label of the empty choice.
func Pick(c *ui.Context, label, none string, id *string, ids, names []string) {
	ui.Field(c, label, func() { pickSelect(c, label, none, id, ids, names) }).FillWidth()
}

// PickInline is pick's Select alone, for a field that has a button beside it.
func PickInline(c *ui.Context, label, none string, id *string, ids, names []string) {
	pickSelect(c, label, none, id, ids, names).MinWidth(0)
}

// pickSelect is the Select of pick and PickInline.
func pickSelect(c *ui.Context, label, none string, id *string, ids, names []string) ui.Element {
	chosen := none
	opts := []string{none}
	for i, v := range ids {
		n := names[i]
		if slices.Contains(opts, n) {
			n += " [" + v[:min(6, len(v))] + "]"
		}
		opts = append(opts, n)
		if *id == v {
			chosen = n
		}
	}
	e := ui.Select(c, &chosen, opts).Label(label).Grow(1)
	*id = ""
	for i, n := range opts[1:] {
		if n == chosen {
			*id = ids[i]
		}
	}
	return e
}

// CompactSelect is the monitor's small choice of an interface or a disk: the name and an arrow, as high as a
// meter's line, beside a label that says what it chooses, so the option all (全部网卡) shows as 全部.
func CompactSelect(c *ui.Context, label string, choice *string, options []string, all string) {
	t := c.Theme()
	sel := ui.SelectBase(c, choice)
	trig := sel.Trigger.Label(label).Height(22).MinWidth(0).Shrink(1).MaxWidth(130).Padding(0, 6).Gap(3).Radius(RadiusSmall).AlignItems(ui.Center).Border(1, t.Border)
	if trig.Hovered() || sel.Open() {
		trig.Background(t.SurfaceHover)
	}
	shown := *choice
	if shown == all {
		shown = "全部"
	}
	trig.Children(func() {
		ui.Text(c, shown).Font("monospace").FontSize(FontSmall).TextColor(t.TextMuted).SingleLine().MinWidth(0).Shrink(1)
		ui.Icon(c, Icons["chevron-down"]).FontSize(IconTiny).TextColor(t.TextMuted)
	})
	sel.Popup(func(panel ui.Element) {
		Floating(c, panel, LiftMenu).Padding(4).MinWidth(120)
		// A host with many interfaces (containers' veth) lists them in a scroll rather than past the window.
		ui.Scroll(c).FillWidth().MaxHeight(260).Children(func() {
			for _, opt := range options {
				item := sel.Item(opt).Padding(4, 8).Radius(RadiusSmall)
				switch {
				case item.Highlighted():
					item.Background(t.Accent).TextColor(t.AccentText)
				case opt == *choice:
					item.Background(t.SurfaceHover)
				}
				item.Children(func() { ui.Text(c, opt).FontSize(FontSmall).SingleLine() })
			}
		})
	})
}

// Checks is the one way a form says what is wrong with it (docs/v2/UI-SPEC.md): each field's problem
// shows under that field (ui.Field's Error), once the user has left the field or tried to submit; the
// primary button stays disabled while any problem remains; the line above the buttons is only for a save
// that failed. The zero value is ready; Reset it when the form opens again.
type Checks struct {
	left  map[string]bool
	tried bool
	bad   int
}

// Reset forgets what was visited and tried: a form opened afresh.
func (k *Checks) Reset() { *k = Checks{} }

// Begin starts a frame of the form: the problems are counted again.
func (k *Checks) Begin() { k.bad = 0 }

// Try marks an attempt to submit (Enter, ⌘S): every problem shows. It reports whether there is none.
func (k *Checks) Try() bool {
	k.tried = true
	return k.bad == 0
}

// OK is whether the form has no problem this frame: the primary button's enabled state.
func (k *Checks) OK() bool { return k.bad == 0 }

// Watch marks the field label as visited when in, its control, loses the keyboard.
func (k *Checks) Watch(label string, in ui.Element) ui.Element {
	if in.FocusLeft() {
		if k.left == nil {
			k.left = map[string]bool{}
		}
		k.left[label] = true
	}
	return in
}

// Mark puts problem ("" for none) on field, the ui.Field of label, once it shows (see Checks). A problem
// about what was typed (a port that is not a number) shows at once: pass now.
func (k *Checks) Mark(field ui.Element, label, problem string, now bool) ui.Element {
	if problem == "" {
		return field
	}
	k.bad++
	if now || k.tried || k.left[label] {
		field.Error(problem)
	}
	return field
}

// Field is kit.Field with a problem (see Mark).
func (k *Checks) Field(c *ui.Context, label string, value *string, problem string, enter ...*bool) ui.Element {
	f := ui.Field(c, label, func() { Submitted(k.Watch(label, ui.TextInput(c, value).Label(label).Grow(1)), enter) }).FillWidth()
	return k.Mark(f, label, problem, false)
}
