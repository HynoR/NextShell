package appui

import "github.com/egoist/mygo/ui"

// The skeleton of a page (docs/v2/UI-SPEC.md, sections 2 and 4): its title, its cards, the column at its
// side, and what floats over it. Feature code takes these and adds only its layout.

// pageTitle is the title of a page or of a detail pane.
func pageTitle(c *ui.Context, text string) ui.Element { return pageTitleFace(ui.Text(c, text)) }

// pageTitleFace sets el, a title that is edited in place, in a page title's type.
func pageTitleFace(el ui.Element) ui.Element { return el.FontSize(FontTitle).Bold() }

// dialogTitle is the title of a dialog or a confirmation.
func dialogTitle(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(FontDialog).Bold()
}

// card is the one card of the app: a group on the page's ground. A card in a status color sets its
// border after this.
func card(c *ui.Context) ui.Element { return cardFace(c, ui.Column(c)) }

// cardFace gives el the card's face: Surface, a hairline, the panel's corners, no shadow.
func cardFace(c *ui.Context, el ui.Element) ui.Element {
	t := c.Theme()
	return el.Radius(PanelRadius).Border(1, t.Border).Background(t.Surface)
}

// sideColumn is the column at a page's side that holds its ui.Sidebar: width wide, with a hairline
// toward the content. Its face contrasts with the content beside it: a.pane(t) (Surface) beside a
// Background page of cards, Background beside a Surface table (the connection manager, which sets
// Padding(0) as its rail is edge to edge).
func sideColumn(c *ui.Context, width float32, face ui.Color) ui.Element {
	return ui.Column(c).Width(width).Shrink(0).FillHeight().Padding(2*Space).Background(face).BorderColor(c.Theme().Border).BorderWidth(0, 1, 0, 0)
}
