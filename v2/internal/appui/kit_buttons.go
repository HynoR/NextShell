package appui

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

// The buttons of the app (docs/v2/UI-SPEC.md, section 4). Feature code takes one of these and adds only
// its layout: where a button is made of ui.ButtonBase is here, and nowhere else.

// plainButton is a control with no face of its own: a table's title that sorts, a tab of a strip, a whole
// row that only changes the color of its text.
func plainButton(c *ui.Context, label string) ui.Element {
	return ui.ButtonBase(c).Label(label)
}

// flatButton is tinted while the pointer is over it.
func flatButton(c *ui.Context, label string) ui.Element {
	b := ui.ButtonBase(c).Label(label)
	if b.Hovered() {
		b.Background(c.Theme().SurfaceHover)
	}
	return b
}

// rowButton is a row of a list that is clicked as a whole: as wide as the list, with the corners of a
// control. A chosen row sets its own background after this.
func rowButton(c *ui.Context, label string) ui.Element {
	return flatButton(c, label).FillWidth().Radius(c.Theme().Radius)
}

// cardButton is a card that is clicked as a whole. What is chosen or under the pointer sets its border
// after this.
func cardButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	return ui.ButtonBase(c).Label(label).Radius(PanelRadius).Border(1, t.Border).Background(t.Surface)
}

// tintButton is a small button in a status color on its own tint: a warning that is also a way in, a stop.
func tintButton(c *ui.Context, label, text string, color ui.Color) ui.Element {
	t := c.Theme()
	return ui.ButtonBase(c).Label(label).Padding(Space, 2*Space).Radius(t.Radius).AlignItems(ui.Center).Background(color.Alpha(.15)).Children(func() {
		ui.Text(c, text).FontSize(FontSmall).Bold().TextColor(color).SingleLine()
	})
}

// fieldButton looks like a text field and opens what is typed into: the title bar's search.
func fieldButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Height(BarButtonH).Padding(0, 10).Gap(2*Space).Radius(t.Radius).AlignItems(ui.Center).Background(t.Background).Border(1, t.Border)
	if b.Hovered() {
		b.Border(1, t.TextMuted)
	}
	return b
}

// copyButton is a value that a click copies; the caller adds the value, and 已复制 after a click.
func copyButton(c *ui.Context, value string) ui.Element {
	return flatButton(c, "复制地址 "+value).Tooltip("点击复制").Gap(6).Radius(RadiusSmall).AlignItems(ui.Center)
}

// iconButton is a button of one icon, named by its label.
func iconButton(c *ui.Context, label, icon string) ui.Element {
	return iconButtonTip(c, label, label, icon)
}

// iconButtonTip is iconButton whose tooltip says more than its name, as the shortcut. (A second Tooltip
// call does not replace the first: both show, one over the other.)
func iconButtonTip(c *ui.Context, label, tip, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Tooltip(tip).Size(BarButtonH, BarButtonH).Radius(t.Radius).Center().TextColor(t.TextMuted)
	if b.Hovered() {
		b.Background(t.SurfaceHover).TextColor(t.Text)
	}
	b.Children(func() { ui.Icon(c, appIcons[icon]).FontSize(IconSide) })
	return b
}

// miniButton is the small button inside a tab or a row (close, reconnect); the caller gives its icon.
func miniButton(c *ui.Context, label, tip string) ui.Element {
	b := ui.ButtonBase(c).Label(label).Size(18, 18).Radius(RadiusSmall).Center()
	if tip != "" {
		b.Tooltip(tip)
	}
	if b.Hovered() {
		b.Background(c.Theme().SurfacePressed)
	}
	return b
}

// tabIconButton is a tab's small icon button (reconnect, close, cancel) and reports a click.
func tabIconButton(c *ui.Context, label, tip, icon string, color ui.Color) bool {
	return miniButton(c, label, tip).Children(func() { ui.Icon(c, appIcons[icon]).FontSize(IconTiny).TextColor(color) }).Clicked()
}

// ghost is a button of text, with an icon before it if it has one, and no border.
func ghost(c *ui.Context, label, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Padding(4, 8).Radius(t.Radius).Gap(6).AlignItems(ui.Center)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		if s := appIcons[icon]; s != nil {
			ui.Icon(c, s).FontSize(IconSide).TextColor(t.TextMuted)
		}
		ui.Text(c, label).SingleLine()
	})
	return b
}

// titleButton is a bordered button of a bar: an icon and a short name.
func titleButton(c *ui.Context, label, icon string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Height(BarButtonH).Padding(0, 10).Gap(6).Radius(t.Radius).AlignItems(ui.Center).Border(1, t.Border).Shrink(0)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Icon(c, appIcons[icon]).FontSize(IconSmall).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(FontSmall).SingleLine()
	})
	return b
}

// stripButton is an icon of the folded column with its count; lit marks activity.
func stripButton(c *ui.Context, label, icon string, count int, color ui.Color, lit bool) bool {
	t := c.Theme()
	b := ui.ButtonBase(c).Label(label).Tooltip(label).Size(BarButtonH, BarButtonH).Radius(t.Radius).Center().TextColor(t.TextMuted)
	if lit {
		b.TextColor(accentInk(t))
	}
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Icon(c, appIcons[icon]).FontSize(IconSide)
		if count > 0 {
			ui.Text(c, fmt.Sprint(count)).FontSize(FontMicro).Bold().TextColor(t.AccentText).Padding(0, 4).Radius(RadiusFull).Background(color).Absolute().Top(-3).Right(-5)
		}
	})
	return b.Clicked()
}
