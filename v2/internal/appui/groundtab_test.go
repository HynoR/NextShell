package appui_test

import (
	"image/color"
	"testing"

	_ "github.com/egoist/mygo/locales/zh-Hans" // as cmd/nextshell links it: the terminal menu's shot in Chinese
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
)

// inkIn is the color in r that stands out most from fill: the core of a glyph or an icon drawn there.
func inkIn(tt *ui.Tester, r ui.Rect, fill ui.Color) ui.Color {
	img, best, most := tt.Image(), fill, 0.0
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			p := img.RGBAAt(x, y)
			c := ui.Color{R: p.R, G: p.G, B: p.B, A: 255}
			if k := kit.Contrast(c, fill); k > most {
				best, most = c, k
			}
		}
	}
	return best
}

func opaque(p color.RGBA) ui.Color { return ui.Color{R: p.R, G: p.G, B: p.B, A: 255} }

// The selected session tab is filled with the terminal's ground, which a fixed terminal theme makes dark in a
// light app (the Windows report: dark text on black) or light in a dark one. Its title reads there at 4.5:1 and
// its close icon at 3:1, at rest and hovered, in every pairing; 跟随外观 keeps the window's colors.
func TestSelectedSessionTabReadsOnTheTerminalGround(t *testing.T) {
	for _, v := range []struct {
		name               string
		dark               bool
		theme, bg, fg      string
		windowColorsStayed bool
	}{
		{"light app, Default terminal", false, "Default", "", "", false},
		{"light app, Dracula terminal", false, "Dracula", "", "", false},
		{"dark app, light custom terminal", true, "自定义", "#ffffff", "#1f2328", false},
		{"light app, 跟随外观", false, "跟随外观", "", "", true},
		{"dark app, 跟随外观", true, "跟随外观", "", "", true},
		{"dark app, Default terminal", true, "Default", "", "", true},
	} {
		t.Run(v.name, func(t *testing.T) {
			p := newPlatform(t)
			prefs := p.Preferences()
			prefs.TerminalTheme = v.theme
			if v.bg != "" {
				prefs.Background, prefs.Foreground = v.bg, v.fg
			}
			if e := p.SavePreferences(prefs); e != nil {
				t.Fatal(e)
			}
			_, tt := start(p)
			tt.SetDark(v.dark)
			session(t, p, tt, "s1", "prod-web-01", remoteHost("web"))
			tt.Move(1, 400) // nothing hovered
			tt.Frame()
			tab, ok := tt.AccessByRole(ui.RoleTab, "prod-web-01")
			if !ok || !tab.Selected {
				t.Fatal("no selected tab prod-web-01", ok, tab.Selected)
			}
			b := tab.Bounds
			fill := opaque(pixel(tt, b.X+5, b.Y+b.H/2)) // left of the host's bar
			// The tab's parts are not in the accessibility tree (its label speaks for them): found by their text.
			x, ok := tt.Find("关闭标签页 prod-web-01")
			if !ok {
				t.Fatal("no close button")
			}
			// The title: after the host's bar and the status light, before the close button.
			title := ui.Rect{X: b.X + 30, Y: b.Y + b.H/2 - 7, W: x.X - 2 - (b.X + 30), H: 14}
			ink := inkIn(tt, title, fill)
			if k := kit.Contrast(ink, fill); k < 4.5 {
				t.Fatalf("title %v on %v: contrast %.2f, want 4.5 or more", ink, fill, k)
			}
			th := kit.DesignTheme(ui.LightTheme(), "跟随系统", "blue", false)
			if v.dark {
				th = kit.DesignTheme(ui.DarkTheme(), "跟随系统", "blue", false)
			}
			if v.windowColorsStayed && kit.Contrast(ink, th.Text) > 1.1 {
				t.Fatalf("title %v, want the window's text color %v where it already reads", ink, th.Text)
			}
			if k := kit.Contrast(inkIn(tt, x, fill), fill); k < 3 {
				t.Fatalf("close icon on %v: contrast %.2f, want 3 or more", fill, k)
			}
			tt.Move(x.X+x.W/2, x.Y+x.H/2)
			tt.Frame()
			hover := opaque(pixel(tt, x.X+2, x.Y+x.H/2))
			if k := kit.Contrast(inkIn(tt, x, hover), hover); k < 3 {
				t.Fatalf("hovered close icon on %v: contrast %.2f, want 3 or more", hover, k)
			}
		})
	}
}

// TestScreenshotsTerminalGroundTabs renders the main window with a connected session selected, light and dark,
// on a fixed dark terminal theme, a light custom one and 跟随外观; then the terminal's own menu in Chinese.
func TestScreenshotsTerminalGroundTabs(t *testing.T) {
	shot := shooter(t)
	for _, v := range []struct{ name, theme, bg, fg string }{
		{"tg-1-default-dark-terminal", "Default", "", ""},
		{"tg-2-light-custom-terminal", "自定义", "#ffffff", "#1f2328"},
		{"tg-3-follow", "跟随外观", "", ""},
	} {
		p := newPlatform(t)
		prefs := p.Preferences()
		prefs.TerminalTheme = v.theme
		if v.bg != "" {
			prefs.Background, prefs.Foreground = v.bg, v.fg
		}
		if e := p.SavePreferences(prefs); e != nil {
			t.Fatal(e)
		}
		web, db := demo(t, p)
		a := appui.New(p)
		a.ShowSettings = func() { p.settingsShown++ }
		// The window draws its menus (the app lets the system do it), so that the terminal's is in the picture.
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetMenuPresentation(ui.PopoverMenus)
			a.View(c)
		}, 1280, 800)
		tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
		tt.SetLocale("zh-Hans")
		one := session(t, p, tt, "s1", "prod-web-01", web)
		session(t, p, tt, "s2", "db-master", db)
		a.Active = 0
		one.Terminal.Feed([]byte("\r\nroot@prod-web-01:~# uptime\r\n 10:42:01 up 12 days,  3:02,  1 user,  load average: 0.42, 0.38, 0.35\r\nroot@prod-web-01:~# "))
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		shot(tt, v.name)
		if v.theme != "Default" {
			continue
		}
		var term ui.Rect
		for _, n := range tt.AccessAll() {
			if n.Name == "Terminal" {
				term = n.Bounds
			}
		}
		if term.W == 0 {
			t.Fatal("no terminal")
		}
		tt.RightClickAt(term.X+term.W/2, term.Y+term.H/3)
		if menu := tt.Menu(); len(menu) == 0 || menu[1] != "粘贴" {
			t.Fatal("the terminal's menu:", menu)
		}
		shot(tt, "tg-4-terminal-menu")
	}
}
