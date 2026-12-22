package kit

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

// The buttons of the app (docs/v2/UI-SPEC.md, section 4). Feature code takes one of these and adds only
// its layout: where a button is made of ui.ButtonBase is here, and nowhere else.

// PlainButton is a control with no face of its own: a table's title that sorts, a tab of a strip, a whole
// row that only changes the color of its text.
func PlainButton(c *ui.Context, label string) ui.Element {
	return ui.ButtonBase(c).Label(label)
}

// FlatButton is tinted while the pointer is over it.
func FlatButton(c *ui.Context, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label)
	if b.Hovered() {
		b.Background(c.Theme().SurfaceHover)
	}
	return b
}

// RowButton is a row of a list that is clicked as a whole: as wide as the list, with the corners of a
// control. A chosen row sets its own background after this.
func RowButton(c *ui.Context, label string) ui.Element {
	return FlatButton(c, label).FillWidth().Radius(c.Theme().Radius)
}

// RowCover makes row, a box around content that takes no input, a button as a whole. The button lies over the
// row instead of around it, as a button's content is hidden from screen readers, so the hover tint goes on the
// row: on the button it would cover the content. Call it first in row's Children.
func RowCover(c *ui.Context, row ui.Element, label, tip string) ui.Element {
	row.Radius(RadiusSmall)
	b := ui.ButtonBase(c).Label(label).Absolute().Left(0).Top(0).Right(0).Bottom(0).Radius(RadiusSmall)
	if b.Hovered() {
		row.Background(c.Theme().SurfaceHover)
	}
	tipBeside(c, b, tip)
	return b
}

// FigureButton is a reading's figure that a click shows in its other form, and reports the click.
func FigureButton(c *ui.Context, label, tip, shown string, ink ui.Color, size float32) (clicked bool) {
	ui.Box(c).Shrink(0).Children(func() {
		Figure(c, shown, ink).FontSize(size)
		clicked = FigureCover(c, label, tip, shown, ink, size, 0, 0).Left(-6).Clicked() // both sides: the box's width would limit it
	})
	return clicked
}

// FigureCover is the button of a figure painted at the top right of a box whose padding is top and right. It
// reaches past the figure, so it is easy to hit and moves nothing. It lies over the figure, which screen
// readers read, so its own copy only gives it the size, and shows on its hover tint, which hides the other.
func FigureCover(c *ui.Context, label, tip, shown string, ink ui.Color, size, top, right float32) ui.Element {
	b := ui.ButtonBase(c).Label(label).Absolute().Padding(4, 6).Top(top - 4).Right(right - 6).Radius(RadiusSmall)
	hovered := b.Hovered()
	if hovered {
		b.Background(c.Theme().SurfacePressed)
	}
	b.Children(func() {
		copied := Figure(c, shown, ink).FontSize(size)
		if !hovered {
			copied.Invisible()
		}
	})
	tipBeside(c, b, tip)
	return b
}

// tipBeside is Element.Tooltip at the right of e: above, a row's tip would cover the row before it.
func tipBeside(c *ui.Context, e ui.Element, tip string) {
	if tip == "" {
		return
	}
	t := c.Theme()
	fill, ink := t.Inverse, t.InverseText
	if fill == ui.Transparent {
		fill = t.Text
	}
	if ink == ui.Transparent {
		ink = t.Background
	}
	e.Description(tip)
	ui.TooltipBase(c, e, func(box ui.Element) {
		box.AttachTo(e, ui.AnchorRight, ui.AnchorLeft).Margin(0, 14, 0, 14)
		box.MaxWidth(320).Padding(5, 8).Radius(5).Background(fill).TextColor(ink).FontSize(t.FontSize-1).Shadow(0, 2, 8, 0, ui.RGBA(0, 0, 0, .2))
		box.Children(func() { ui.Text(c, tip) })
	})
}

// CardButton is a card that is clicked as a whole. What is chosen or under the pointer sets its border
// after this.
func CardButton(c *ui.Context, label string) ui.Element {
	return cardFace(c, ui.ButtonBase(c).Label(label))
}

// TintButton is a small button in a status color on its own tint: a warning that is also a way in, a stop.
func TintButton(c *ui.Context, label, text string, color ui.Color) ui.Element {
	t := c.Theme()
	return ui.ButtonBase(c).Label(label).Padding(Space, 2*Space).Radius(t.Radius).AlignItems(ui.Center).Background(color.Alpha(.15)).Children(func() {
		ui.Text(c, text).FontSize(FontSmall).Bold().TextColor(color).SingleLine()
	})
}

// FieldButton looks like a text field and opens what is typed into: the title bar's search.
func FieldButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Height(BarButtonH).Padding(0, 10).Gap(2*Space).Radius(t.Radius).AlignItems(ui.Center).Background(t.Background).Border(1, t.Border)
	if b.Hovered() {
		b.Border(1, t.TextMuted)
	}
	return b
}

// CopyButton is a value that a click copies; the caller adds the value, and 已复制 after a click.
func CopyButton(c *ui.Context, value string) ui.Element {
	return FlatButton(c, "复制地址 "+value).Tooltip("点击复制").Gap(6).Radius(RadiusSmall).AlignItems(ui.Center)
}

// IconButton is a button of one icon, named by its label.
func IconButton(c *ui.Context, label, icon string) ui.Element {
	return IconButtonTip(c, label, label, icon)
}

// IconButtonTip is IconButton whose tooltip says more than its name, as the shortcut. (A second Tooltip
// call does not replace the first: both show, one over the other.)
func IconButtonTip(c *ui.Context, label, tip, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Tooltip(tip).Size(BarButtonH, BarButtonH).Radius(t.Radius).Center().TextColor(t.TextMuted)
	if b.Hovered() {
		b.Background(t.SurfaceHover).TextColor(t.Text)
	}
	b.Children(func() { ui.Icon(c, Icons[icon]).FontSize(IconSide) })
	return b
}

// MiniButton is the small button inside a tab or a row (close, reconnect); the caller gives its icon.
func MiniButton(c *ui.Context, label, tip string) ui.Element {
	return miniButton(c, c.Theme(), label, tip)
}

// miniButton is MiniButton hovered in t's colors.
func miniButton(c *ui.Context, t *ui.Theme, label, tip string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Size(18, 18).Radius(RadiusSmall).Center()
	if tip != "" {
		b.Tooltip(tip)
	}
	if b.Hovered() {
		b.Background(t.SurfacePressed)
	}
	return b
}

// TabIconButton is a tab's small icon button (reconnect, close, cancel) and reports a click. Its icon is
// color and its hover t's, which is the window's theme or GroundTheme's, as the tab's title.
func TabIconButton(c *ui.Context, t *ui.Theme, label, tip, icon string, color ui.Color) bool {
	return miniButton(c, t, label, tip).Children(func() { ui.Icon(c, Icons[icon]).FontSize(IconTiny).TextColor(color) }).Clicked()
}

// Ghost is a button of text, with an icon before it if it has one, and no border.
func Ghost(c *ui.Context, label, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Padding(4, 8).Radius(t.Radius).Gap(6).AlignItems(ui.Center)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		if s := Icons[icon]; s != nil {
			ui.Icon(c, s).FontSize(IconSide).TextColor(t.TextMuted)
		}
		ui.Text(c, label).SingleLine()
	})
	return b
}

// TitleButton is a bordered button of a bar: an icon and a short name.
func TitleButton(c *ui.Context, label, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Height(BarButtonH).Padding(0, 10).Gap(6).Radius(t.Radius).AlignItems(ui.Center).Border(1, t.Border).Shrink(0)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Icon(c, Icons[icon]).FontSize(IconSmall).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(FontSmall).SingleLine()
	})
	return b
}

// StripButton is an icon of the folded column with its count; lit marks activity.
func StripButton(c *ui.Context, label, icon string, count int, color ui.Color, lit bool) bool {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Tooltip(label).Size(BarButtonH, BarButtonH).Radius(t.Radius).Center().TextColor(t.TextMuted)
	if lit {
		b.TextColor(AccentInk(t))
	}
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Icon(c, Icons[icon]).FontSize(IconSide)
		if count > 0 {
			ui.Text(c, fmt.Sprint(count)).FontSize(FontMicro).Bold().TextColor(t.AccentText).Padding(0, 4).Radius(RadiusFull).Background(color).Absolute().Top(-3).Right(-5)
		}
	})
	return b.Clicked()
}

// PrimaryButton is the main action of a card, a dialog or a toolbar: the one way to draw a primary button
// that can be disabled (ui.PrimaryButton(...).Disabled is not used). Until it can be used it is a plain disabled button: a dimmed
// filled one puts dark text on mid-blue in the dark theme, which can hardly be read.
func PrimaryButton(c *ui.Context, label string, disabled bool) ui.Element {
	if disabled {
		return ui.Button(c, label).Disabled(true)
	}
	return ui.PrimaryButton(c, label)
}

// RowEnd pulls a ghost button that ends a row out by its own inset, so its text ends where the bordered
// controls of the other rows do.
func RowEnd(e ui.Element) ui.Element { return e.MarginEnd(-ghostPadX) }

// DangerGhost is a per-row remove; it comes last in its row, so it ends on the row's right edge.
func DangerGhost(c *ui.Context, label string) ui.Element {
	return RowEnd(Ghost(c, label, "").TextColor(c.Theme().Danger))
}

// DangerSecondary is a destructive action that asks first: a bordered button with red text.
func DangerSecondary(c *ui.Context, label string) ui.Element {
	return ui.Button(c, label).TextColor(c.Theme().Danger)
}

// MoreMenu is the one ⋯ button: a section's, a card's or a toolbar's further actions. label names the
// button; build adds the actions that apply. The menu opens below it, its right edge on the button's.
func MoreMenu(c *ui.Context, label string, build func(*ui.Menu)) ui.Element {
	return IconButtonTip(c, label, "更多操作", "more").PopoverMenuButton(build, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
}
