package kit

import (
	"github.com/egoist/mygo/ui"
)

// The structure of a window (docs/v2/UI-SPEC.md, section 4): its title strip, the toolbars of its pages and
// panels, the header of a column, the detail column, collapsible sections, banners, empty and waiting
// states, and the marks of a host's state. Each comes in one form; feature code fills it and adds only
// its own layout (widths, what grows).

// Sizes of the structure.
const (
	WindowBarH   float32 = 44  // the title strip of every window
	PanelHeaderH float32 = 36  // the header row of a column or a panel
	SideWidth    float32 = 190 // the side column of the settings and of the connection manager
	DetailWidth  float32 = 320 // the detail column at a page's right
	StripGap     float32 = 8   // between the buttons of a folded column (left bar, activity strip)

	// The bands of the content column (the command bar and the find bar under the terminal, the
	// workbench's tab row, a panel's toolbar) share one rhythm: one height, one inset at either end, one
	// gap between their buttons.
	BandH    float32 = 40
	BandPadX float32 = 12
	BandGap  float32 = 6

	// Dialogs: a short form or a question, and a form with a table or many fields. One gap between
	// the parts of every form dialog.
	DialogNarrow float32 = 420
	DialogWide   float32 = 520
	DialogGap    float32 = 14
)

// WindowBar is the title strip at the top of every window: WindowBarH high (or the system's own title
// bar, if taller), clear of the window controls on either side, dragging the window, on fill with a
// hairline below. Fill is the frame tier (a.frame) or, where a page's toolbar is the strip, the bar tier.
func WindowBar(c *ui.Context, fill ui.Color) ui.Element {
	t := c.Theme()
	bar := c.TitleBar()
	return ui.Row(c).FillWidth().Shrink(0).Height(max(bar.Height, WindowBarH)).Padding(0, bar.Right+10, 0, bar.Left+10).Gap(8).AlignItems(ui.Center).DragWindow().Background(fill).BorderColor(t.Border).BorderWidth(0, 0, 1, 0)
}

// PageToolbar is the toolbar at the top of a page: its main actions and its search, on fill (the bar
// tier) with a hairline below.
func PageToolbar(c *ui.Context, fill ui.Color) ui.Element {
	t := c.Theme()
	return ui.Row(c).FillWidth().Shrink(0).Padding(8, 12).Gap(8).AlignItems(ui.Center).Background(fill).BorderColor(t.Border).BorderWidth(0, 0, 1, 0)
}

// PanelToolbar is the compact toolbar inside a work panel (files, snippets, monitor tools, the editor):
// icon buttons and a field, no fill of its own and no line, on the bands' rhythm (BandH).
func PanelToolbar(c *ui.Context) ui.Element {
	return ui.Row(c).FillWidth().Shrink(0).MinHeight(BandH).Padding(0, BandPadX).Gap(BandGap).AlignItems(ui.Center)
}

// PanelHeader is the header row of a column or a panel: PanelHeaderH high, a title at its left (see
// PanelTitle) and its buttons at the right, on fill with a hairline below. A zero fill leaves the ground
// under it showing.
func PanelHeader(c *ui.Context, fill ui.Color) ui.Element {
	t := c.Theme()
	return ui.Row(c).FillWidth().Shrink(0).Height(PanelHeaderH).Padding(0, 8, 0, 12).Gap(6).AlignItems(ui.Center).Background(fill).BorderColor(t.Border).BorderWidth(0, 0, 1, 0)
}

// PanelTitle is the title of a PanelHeader; it takes the room the buttons leave.
func PanelTitle(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).Bold().SingleLine().Grow(1).MinWidth(0)
}

// DetailPane is the column at a page's right that shows what is chosen: width wide (DetailWidth unless
// a form needs more), on fill (the content tier) with a hairline toward the list. body scrolls; footer,
// unless nil, stays pinned below it, so a long form never hides its buttons.
func DetailPane(c *ui.Context, key string, width float32, fill ui.Color, body, footer func()) ui.Element {
	t := c.Theme()
	pane := ui.Column(c).Width(width).Shrink(0).FillHeight().Background(fill).BorderColor(t.Border).BorderWidth(0, 0, 0, 1)
	pane.Children(func() {
		ui.Scroll(c.Key(key)).FillWidth().Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Padding(16, 18).Gap(12).Children(body)
		})
		if footer != nil {
			footer()
		}
	})
	return pane
}

// DetailFooter is the pinned part under a DetailPane's body: a save failure, then the buttons.
func DetailFooter(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Column(c).FillWidth().Shrink(0).Padding(10, 18).Gap(8).BorderColor(t.Border).BorderWidth(1, 0, 0, 0)
}

// NoDetail is what a DetailPane shows while nothing is chosen.
func NoDetail(c *ui.Context, text string) {
	ui.Column(c).FillWidth().Padding(48, 0).AlignItems(ui.Center).Children(func() {
		Muted(c, text).TextAlign(ui.Center)
	})
}

// SectionToggle is a section of a side column or a panel that folds: a chevron and the section's name
// (SectionLabel) on a header that lights up under the pointer, trail after the name inside the header
// (a count, a chip), actions at the header's right outside it, and body under it while open. Forms use
// Disclosure instead, whose title is in the form's own type.
func SectionToggle(c *ui.Context, title string, open *bool, trail, actions, body func()) ui.Element {
	t := c.Theme()
	return ui.Column(c.Key("section-" + title)).FillWidth().Gap(8).Children(func() {
		var parts ui.CollapsibleParts
		ui.Row(c).FillWidth().MinHeight(28).AlignItems(ui.Stretch).Gap(2).Children(func() {
			parts = ui.CollapsibleBase(c, open)
			tr := parts.Trigger.Grow(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Padding(2, 4).Radius(t.Radius).Label(title)
			if tr.Hovered() {
				tr.Background(t.SurfaceHover)
			}
			tr.Children(func() {
				ui.Icon(c, Chevron(*open)).FontSize(IconTiny).TextColor(t.TextMuted).Shrink(0)
				SectionLabel(c, title).MinWidth(0)
				if trail != nil {
					trail()
				}
				ui.Spacer(c).Grow(1)
			})
			if actions != nil {
				actions()
			}
		})
		parts.Panel(body).FillWidth().Gap(8)
	})
}

// Tone is what a banner says: news, a warning, or a failure.
type Tone int

const (
	ToneInfo Tone = iota
	ToneWarning
	ToneDanger
)

// toneFace is a tone's color, the color of text on its tint, and its icon.
func toneFace(t *ui.Theme, tone Tone) (col, ink ui.Color, icon string) {
	switch tone {
	case ToneWarning:
		return t.Warning, t.Warning, "alert"
	case ToneDanger:
		return t.Danger, t.Danger, "alert"
	}
	return t.Accent, t.Text, "info"
}

// Banner is a message inside a page or a card: rounded, on its tone's tint, the tone's icon, the text,
// then the buttons actions adds.
func Banner(c *ui.Context, tone Tone, text string, actions func()) ui.Element {
	t := c.Theme()
	col, ink, icon := toneFace(t, tone)
	return ui.Row(c).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Wrap().Radius(t.Radius).Background(col.Alpha(.1)).Children(func() {
		bannerBody(c, tone, col, ink, icon, text, actions)
	})
}

// Edge is the side of an EdgeBanner that meets what is next to it, where its hairline goes.
type Edge int

const (
	EdgeBelow Edge = iota // a strip under a toolbar, above what it is about
	EdgeAbove             // a strip at the bottom of a column, under what it is about
)

// EdgeBanner is Banner as a strip across a panel, edge to edge: square, a hairline where it meets the
// rest.
func EdgeBanner(c *ui.Context, tone Tone, text string, edge Edge, actions func()) ui.Element {
	t := c.Theme()
	col, ink, icon := toneFace(t, tone)
	row := ui.Row(c).FillWidth().Shrink(0).MinHeight(32).Padding(4, 8, 4, 12).Gap(8).AlignItems(ui.Center).Background(col.Alpha(.1)).BorderColor(t.Border)
	if edge == EdgeAbove {
		row.BorderWidth(1, 0, 0, 0)
	} else {
		row.BorderWidth(0, 0, 1, 0)
	}
	return row.Children(func() { bannerBody(c, tone, col, ink, icon, text, actions) })
}

func bannerBody(c *ui.Context, tone Tone, col, ink ui.Color, icon, text string, actions func()) {
	t := c.Theme()
	mark := col
	if tone == ToneInfo {
		mark = AccentInk(t)
	}
	ui.Icon(c, Icons[icon]).FontSize(IconSmall).TextColor(mark).Shrink(0)
	ui.Text(c, text).FontSize(FontBody).TextColor(ink).MinWidth(0)
	ui.Spacer(c).Grow(1)
	if actions != nil {
		actions()
	}
}

// EmptyState fills a page or a panel that has nothing to show: what is missing and how to get some.
func EmptyState(c *ui.Context, title, sub string) {
	EmptyStateWith(c, "", title, sub, nil)
}

// EmptyStateWith is EmptyState with an icon over the title (none if "") and the buttons actions adds
// under the text (none if nil).
func EmptyStateWith(c *ui.Context, icon, title, sub string, actions func()) {
	t := c.Theme()
	ui.Column(c).Fill().Padding(24).Gap(6).Center().Children(func() {
		if s := Icons[icon]; s != nil {
			ui.Icon(c, s).FontSize(IconLarge).TextColor(t.TextMuted).Margin(0, 0, 4, 0)
		}
		ui.Text(c, title).Bold().TextAlign(ui.Center)
		if sub != "" {
			Muted(c, sub).TextAlign(ui.Center)
		}
		if actions != nil {
			ui.Row(c).Gap(8).Padding(8, 0, 0, 0).AlignItems(ui.Center).Children(actions)
		}
	})
}

// NoMatch is the compact empty state of a list that a search emptied: one muted line where the rows were.
// Small side sections with nothing in them (the activity column's) say so the same way.
func NoMatch(c *ui.Context, text string) ui.Element {
	return Muted(c, text).Padding(8)
}

// Loading fills a page or a panel while what it shows is on its way: a spinner and, unless "", a line.
func Loading(c *ui.Context, text string) {
	ui.Column(c).Fill().Center().Gap(8).Children(func() {
		ui.Spinner(c)
		if text != "" {
			Muted(c, text)
		}
	})
}

// LoadingWith is Loading for a wait the user can end: the spinner, title in bold, sub, then the buttons
// actions adds (取消 first), and hint (a key that does it too) in small type under them.
func LoadingWith(c *ui.Context, title, sub, hint string, actions func()) ui.Element {
	return ui.Column(c).Fill().Center().Gap(10).Children(func() {
		ui.Spinner(c)
		ui.Text(c, title).Bold()
		if sub != "" {
			Muted(c, sub)
		}
		if actions != nil {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(actions)
		}
		if hint != "" {
			Muted(c, hint).FontSize(FontCaption)
		}
	})
}

// LoadingLine is Loading inside a column that shows more: a spinner and the line, in a row.
func LoadingLine(c *ui.Context, text string) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Spinner(c)
		Muted(c, text)
	})
}

// LoadError fills a page or a panel whose content could not be read: what failed, why in red, the
// detail the system gave (if any), then the ways on that actions adds, 重试 first as a ui.Button.
func LoadError(c *ui.Context, title, reason, detail string, actions func()) {
	ui.Column(c).Fill().Padding(24).Gap(6).Center().Children(func() {
		ui.Text(c, title).Bold().SingleLine().TruncateMiddle().MinWidth(0)
		if reason != "" {
			ui.Text(c, reason).FontSize(FontSmall).TextColor(c.Theme().Danger).TextAlign(ui.Center)
		}
		if detail != "" {
			Muted(c, detail).FontSize(FontCaption).Selectable()
		}
		if actions != nil {
			ui.Row(c).Gap(8).Padding(8, 0, 0, 0).AlignItems(ui.Center).Children(actions)
		}
	})
}

// HostBar is a host's color mark: a short upright bar before its name, wherever the host shows.
func HostBar(c *ui.Context, color ui.Color) ui.Element {
	return ui.Box(c).Size(3, 14).Radius(RadiusFull).Background(color).Shrink(0)
}

// MissingKey marks a host, or a folder of hosts, whose key is not on this computer, in the warning
// color; onRow is true on a chosen row of a list, where the mark takes the row's text color. tip names
// and explains it ("" is 缺少密钥).
func MissingKey(c *ui.Context, onRow bool, tip string) ui.Element {
	t := c.Theme()
	ink := t.Warning
	if onRow {
		ink = t.AccentText
	}
	if tip == "" {
		tip = "缺少密钥"
	}
	return ui.Icon(c, Icons["alert"]).FontSize(IconTiny).TextColor(ink).Shrink(0).Label(tip).Tooltip(tip)
}

// SelectedRow gives a row of a hand-built list the look of a chosen row of ui.List: solid main color
// while the list has the keyboard, a tint otherwise. Secondary text on it takes MutedOnRow(t, focused).
func SelectedRow(t *ui.Theme, row ui.Element, focused bool) {
	if focused {
		row.Background(t.Accent).TextColor(t.AccentText)
		return
	}
	row.Background(t.SurfacePressed)
}

// Tab strips: the main window's (sessions, tools, documents), the editor window's, and the workbench's.
const (
	StripH float32 = 38 // a strip of tabs
	TabH   float32 = 33 // a tab in it, standing on the strip's lower edge
)

// TabStrip shapes list, the row that holds a strip's tabs: StripH high, the tabs on its lower edge.
// The strip under it draws StripRule, which the selected tab covers.
func TabStrip(list ui.Element) ui.Element {
	return list.Height(StripH).AlignItems(ui.End).Gap(2).Padding(5, 0, 0, 0)
}

// TabRows is TabStrip for a strip whose tabs wrap onto further rows instead of scrolling sideways: each row
// is StripH high, its tabs on its lower edge. The scroll container around it gives the top inset
// (TabRowsScroll), so that it rests at whole rows. The strip under it draws StripRule for the last row;
// each row above has its own rule, drawn over its tabs, so that a selected tab there stands closed on it.
func TabRows(t *ui.Theme, list ui.Element) ui.Element {
	return list.Wrap().AlignItems(ui.End).Gap(2).GapY(StripH - TabH).DrawOver(func(p *ui.Painter, r ui.Rect) {
		for y := r.Y + TabH; y < r.Y+r.H-1; y += StripH {
			p.Fill(ui.Rect{X: r.X, Y: y - 1, W: r.W, H: 1}, t.Border, 0)
		}
	})
}

// TabRowsScroll shapes scroll, around TabRows: at most rows rows high, then the rows scroll, resting at
// whole rows. Each item of the rows marks its place with SnapAlignY(ui.Start).
func TabRowsScroll(scroll ui.Element, rows int) ui.Element {
	return scroll.MinHeight(StripH).MaxHeight(float32(rows)*StripH).Padding(StripH-TabH, 0, 0, 0).ScrollSnap(ui.SnapMandatory)
}

// Tab gives tab, one tab of a strip, its shape and its face (TabFace): TabH high, its title inset more
// than its trailing button. on is whether it is the selected one, ground the fill of what it shows.
func Tab(t *ui.Theme, tab ui.Element, on bool, ground ui.Color) ui.Element {
	tab.Height(TabH).Padding(0, 6, 0, 10).Gap(6).AlignItems(ui.Center)
	TabFace(t, tab, on, ground)
	return tab
}

// TabText is a tab's title in t: Text on the selected tab, TextMuted on the others (and on a session that
// ended). t is the window's theme, or GroundTheme's for a tab filled with the terminal's ground.
func TabText(c *ui.Context, t *ui.Theme, text string, on bool) ui.Element {
	col := t.TextMuted
	if on {
		col = t.Text
	}
	return ui.Text(c, text).SingleLine().MaxWidth(180).FontSize(FontBody).TextColor(col)
}

// SearchKeys lets ⌘F (Ctrl+F) put the keyboard in field, a page's or a panel's search: one key for every
// list that can be searched. Call it only where that list is the one in sight.
func SearchKeys(c *ui.Context, field ui.Element) ui.Element {
	if c.Shortcut(ui.Cmd, ui.KeyF) {
		field.Focus()
	}
	return field
}

// SearchBox gives box the face of a search that opens into its results (the home page's field, the command
// palette): as high as the title strip's buttons allow, the search icon first (SearchIcon), then the
// caller's TextInputBase; focused draws its edge in the main color.
func SearchBox(t *ui.Theme, box ui.Element, focused bool) ui.Element {
	box.Height(32).Padding(0, 10).Gap(8).Radius(t.Radius).AlignItems(ui.Center).Background(t.Surface).Border(1, t.Border)
	if focused {
		box.Border(1, t.Accent)
	}
	return box
}

// SearchIcon is the magnifier at the start of a SearchBox.
func SearchIcon(c *ui.Context) ui.Element {
	return ui.Icon(c, Icons["search"]).FontSize(IconSmall).TextColor(c.Theme().TextMuted).Shrink(0)
}
