package appui_test

import (
	"image"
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
			pics = append(pics, pic)
		}
		appui.WriteSheet(t, filepath.Join(out, "overview-"+mode+".png"), appui.ComposeSheet(pics, 2))
	}
}
