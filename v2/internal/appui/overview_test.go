package appui_test

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"nextshell.dev/v2/internal/appui"
)

// TestOverviewSheet writes the picture to look at before the look of the app changes
// (docs/v2/UI-SPEC.md, rule 4): the home page with many hosts and with two, a session, the connection
// manager, the settings and the keys, as overview-light.png and overview-dark.png in $NEXTSHELL_OVERVIEW.
func TestOverviewSheet(t *testing.T) {
	out := os.Getenv("NEXTSHELL_OVERVIEW")
	if out == "" {
		t.Skip("set NEXTSHELL_OVERVIEW=<dir> to render the overview sheets")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	shots := t.TempDir()
	t.Setenv("NEXTSHELL_SHOTS", shots)
	TestScreenshots(t)
	TestHomeShots(t)
	for _, mode := range []string{"light", "dark"} {
		var pics []image.Image
		for _, name := range []string{"home-130", "home-2", "02-main-connected", "16b-manager-host", "20-settings-a-窗口行为", "18-manager-keys"} {
			f, err := os.Open(filepath.Join(shots, name+"-"+mode+".png"))
			if err != nil {
				t.Fatal(err)
			}
			pic, err := png.Decode(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			pics = append(pics, withLights(pic))
		}
		appui.WriteSheet(t, filepath.Join(out, "overview-"+mode+".png"), appui.ComposeSheet(pics, 2))
	}
}

// withLights draws a stand-in for the window controls where macOS puts them (the close button's corner at
// 14,13, 12 across, 20 apart): the views leave that room, and the sheet shows what goes in it.
func withLights(pic image.Image) image.Image {
	out := image.NewRGBA(pic.Bounds())
	draw.Draw(out, out.Bounds(), pic, pic.Bounds().Min, draw.Src)
	lights := []color.RGBA{{0xff, 0x5f, 0x57, 0xff}, {0xfe, 0xbc, 0x2e, 0xff}, {0x28, 0xc8, 0x40, 0xff}}
	for i, col := range lights {
		cx, cy := 14+6+20*i, 13+6
		for y := cy - 6; y <= cy+6; y++ {
			for x := cx - 6; x <= cx+6; x++ {
				if dx, dy := x-cx, y-cy; dx*dx+dy*dy <= 36 {
					out.Set(out.Bounds().Min.X+x, out.Bounds().Min.Y+y, col)
				}
			}
		}
	}
	return out
}
