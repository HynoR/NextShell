package kit

import (
	"github.com/egoist/mygo/ui"
)

// The skeleton of a page (docs/v2/UI-SPEC.md, sections 2 and 4): its title, its cards, the column at its
// side, and what floats over it. Feature code takes these and adds only its layout.

// PageTitle is the title of a page or of a detail pane.
func PageTitle(c *ui.Context, text string) ui.Element { return PageTitleFace(ui.Text(c, text)) }

// PageTitleFace sets el, a title that is edited in place, in a page title's type.
func PageTitleFace(el ui.Element) ui.Element { return el.FontSize(FontTitle).Bold() }

// DialogTitle is the title of a dialog or a confirmation.
func DialogTitle(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(FontDialog).Bold()
}

// Card is the one card of the app: a group on the page's ground. A card in a status color sets its
// border after this.
func Card(c *ui.Context) ui.Element { return cardFace(c, ui.Column(c)) }

// cardFace gives el the card's face: Surface, a hairline, the panel's corners, no shadow.
func cardFace(c *ui.Context, el ui.Element) ui.Element {
	t := c.Theme()
	return el.Radius(PanelRadius).Border(1, t.Border).Background(t.Surface)
}

// SideColumn is the column at a page's side that holds its ui.Sidebar: width wide, with a hairline
// toward the content. Its face contrasts with the content beside it: Surface beside a Background page
// of cards (the settings), Background beside a Surface table (the connection manager, which sets
// Padding(0) as its rail is edge to edge).
func SideColumn(c *ui.Context, width float32, face ui.Color) ui.Element {
	return ui.Column(c).Width(width).Shrink(0).FillHeight().Padding(2*Space).Background(face).BorderColor(c.Theme().Border).BorderWidth(0, 1, 0, 0)
}

// SectionLabel heads a section of a side column, small and letter-spaced.
func SectionLabel(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(FontCaption).Bold().LetterSpacing(1).TextColor(c.Theme().TextMuted).SingleLine()
}

// ToolbarDivider is the thin rule between groups of a toolbar's buttons.
func ToolbarDivider(c *ui.Context) {
	ui.Row(c).Width(1).Height(16).Margin(0, 4).Background(c.Theme().Border)
}

func EmptyState(c *ui.Context, title, sub string) {
	ui.Column(c).Fill().Padding(24).Gap(6).Center().Children(func() {
		ui.Text(c, title).Bold()
		Muted(c, sub)
	})
}

// RecordPage lays out a page: a toolbar and a table, and the chosen row's detail on the right.
func RecordPage(c *ui.Context, toolbar, table, detail func()) {
	t := c.Theme()
	ui.Row(c).Grow(1).FillWidth().MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() {
			ui.Row(c).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Background(BarFill(t)).BorderColor(t.Border).BorderWidth(0, 0, 1, 0).Children(toolbar)
			ui.Column(c).Grow(1).FillWidth().MinHeight(0).Background(ContentFill(t)).Children(table)
		})
		ui.Scroll(c).Width(320).FillHeight().Background(ContentFill(t)).BorderColor(t.Border).BorderWidth(0, 0, 0, 1).Children(func() {
			ui.Column(c).FillWidth().Padding(16, 18).Gap(8).Children(detail)
		})
	})
}

// Disclosure is ui.Collapsible with its panel at the left edge of the form around it, not indented, so
// the fields inside share the form's label column and their inputs line up with those above it.
func Disclosure(c *ui.Context, title string, open *bool, fn func()) {
	t := c.Theme()
	ui.Column(c.Key("section-" + title)).FillWidth().Children(func() { // keyed: the fields above come and go
		p := ui.CollapsibleBase(c, open)
		tr := p.Trigger.AlignSelf(ui.Start).AlignItems(ui.Center).Gap(4).Padding(4, 8, 4, 2).Radius(t.Radius)
		if tr.Hovered() {
			tr.Background(t.SurfaceHover)
		}
		tr.Children(func() {
			ui.Icon(c, Chevron(*open)).FontSize(IconSmall).TextColor(t.TextMuted)
			ui.Text(c, title).SingleLine()
		})
		p.Panel(fn).Padding(FormGap, 0, 0, 0).Gap(FormGap)
	})
}
