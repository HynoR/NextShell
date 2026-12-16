package kit

import "github.com/egoist/mygo/ui"

// What floats over the page (docs/v2/UI-SPEC.md, section 2): the only things with a shadow. A floating
// surface is Surface with a hairline; how far it is lifted sets its corners and its shadow.

// Lift is how far a surface floats over the page.
type Lift int

const (
	LiftMenu   Lift = iota // a menu or a select's list: the corners of a control, a short shadow
	LiftPanel              // the command palette, the tab switcher
	LiftDialog             // a dialog over its scrim
)

// Floating gives el, a panel that mygo or the caller made, the face of a surface lifted to l.
func Floating(c *ui.Context, el ui.Element, l Lift) ui.Element {
	t := c.Theme()
	el.Background(t.Surface).Border(1, t.Border)
	switch l {
	case LiftMenu:
		return el.Radius(t.Radius).Shadow(0, 4, 12, 0, ui.RGBA(0, 0, 0, .18))
	case LiftPanel:
		return el.Radius(PanelRadius).Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, .3))
	}
	return el.Radius(PanelRadius).Shadow(0, 16, 48, 0, ui.RGBA(0, 0, 0, .35))
}

// Drawer gives el the face of a drawer that slides out over the page beside the left column: square,
// hairlines on both sides, its shadow cast to the right.
func Drawer(c *ui.Context, el ui.Element) ui.Element {
	t := c.Theme()
	return el.Background(t.Surface).BorderColor(t.Border).BorderWidth(0, 1, 0, 1).Shadow(8, 0, 24, 0, ui.RGBA(0, 0, 0, .25))
}

// Scrim is the shade over a window under a dialog.
func Scrim(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(0, 0, 0, .6)
	}
	return ui.RGBA(0, 0, 0, .35)
}
