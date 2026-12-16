package appui

import "github.com/egoist/mygo/ui"

// What floats over the page (docs/v2/UI-SPEC.md, section 2): the only things with a shadow. A floating
// surface is Surface with a hairline; how far it is lifted sets its corners and its shadow.

// lift is how far a surface floats over the page.
type lift int

const (
	liftMenu   lift = iota // a menu or a select's list: the corners of a control, a short shadow
	liftPanel              // the command palette, the tab switcher
	liftDialog             // a dialog over its scrim
)

// floating gives el, a panel that mygo or the caller made, the face of a surface lifted to l.
func floating(c *ui.Context, el ui.Element, l lift) ui.Element {
	t := c.Theme()
	el.Background(t.Surface).Border(1, t.Border)
	switch l {
	case liftMenu:
		return el.Radius(t.Radius).Shadow(0, 4, 12, 0, ui.RGBA(0, 0, 0, .18))
	case liftPanel:
		return el.Radius(PanelRadius).Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, .3))
	}
	return el.Radius(PanelRadius).Shadow(0, 16, 48, 0, ui.RGBA(0, 0, 0, .35))
}

// drawer gives el the face of a drawer that slides out over the page beside the left column: square,
// hairlines on both sides, its shadow cast to the right.
func drawer(c *ui.Context, el ui.Element) ui.Element {
	t := c.Theme()
	return el.Background(t.Surface).BorderColor(t.Border).BorderWidth(0, 1, 0, 1).Shadow(8, 0, 24, 0, ui.RGBA(0, 0, 0, .25))
}

// scrim is the shade over a window under a dialog.
func scrim(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0, 0, 0, .6)
	}
	return ui.RGBA(0, 0, 0, .35)
}
