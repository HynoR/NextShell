package appui

import (
	"github.com/egoist/mygo/ui"

	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
)

// The parts of the component library that need the app's state or its data, so they cannot live in
// package kit: the layers over a background picture, and marks drawn from the app's records. The settings
// page's cards and rows (a.section, settingsCard) are in kit_settings.go for the same reason.

// pane is the face of a bar or a column: the theme's Surface, translucent over a picture.
func (a *App) pane(t *ui.Theme) ui.Color {
	if !a.glass() {
		return t.Surface
	}
	return t.Surface.Alpha(a.opacity())
}

// frame, bar and content are the three tiers of kit.FrameFill, kit.BarFill and kit.ContentFill,
// translucent over a picture as pane is.
func (a *App) frame(t *ui.Theme) ui.Color   { return a.glassy(kit.FrameFill(t)) }
func (a *App) bar(t *ui.Theme) ui.Color     { return a.glassy(kit.BarFill(t)) }
func (a *App) content(t *ui.Theme) ui.Color { return a.glassy(kit.ContentFill(t)) }

func (a *App) glassy(col ui.Color) ui.Color {
	if !a.glass() {
		return col
	}
	return col.Alpha(a.opacity())
}

// page is the backing of a page that sits on the window itself, such as the welcome page: none without a
// picture, where the window's own background is under it.
func (a *App) page(t *ui.Theme) ui.Color {
	if !a.glass() {
		return ui.Color{}
	}
	return t.Background.Alpha(a.opacity())
}

// credentialTag marks a login whose user comes from credential cr.
func credentialTag(c *ui.Context, cr model.Credential) ui.Element {
	t := c.Theme()
	why := "用户名来自凭据「" + cr.Name + "」"
	return ui.Text(c, "凭据").Label(why).FontSize(kit.FontMicro).TextColor(t.TextMuted).Padding(0, 4).Radius(kit.RadiusSmall).Border(1, t.Border).Shrink(0).Tooltip(why)
}
