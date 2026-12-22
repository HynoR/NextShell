package kit

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// The bars keep one width and pitch, end at the right edge, and stand on whole device pixels.
func TestBarRects(t *testing.T) {
	th := DesignTheme(ui.LightTheme(), "浅色", "", false)
	r := ui.Rect{X: 10, Y: 20, W: 216, H: 36}
	at := func(x, y, h float32, col ui.Color) barRect { return barRect{ui.Rect{X: x, Y: y, W: 3, H: h}, col} }
	acc := th.Accent
	for name, v := range map[string]struct {
		bar  Bar
		want []barRect
	}{
		"half":     {Bar{Value: 50, Color: acc}, []barRect{at(223, 38, 18, acc)}},
		"stacked":  {Bar{Value: 25, Top: 50, Color: acc}, []barRect{at(223, 47, 9, acc), at(223, 29, 18, SecondTone(th))}},
		"a little": {Bar{Value: .1, Color: acc}, []barRect{at(223, 55, 1, acc)}},
		"nothing":  {Bar{Color: acc}, []barRect{at(223, 55, 1, idleMark(th))}},
		"at top":   {Bar{Value: 100, Color: acc}, []barRect{at(223, 20, 36, acc)}},
		"past top": {Bar{Value: 900, Color: acc}, []barRect{at(223, 24, 32, acc), at(223, 20, 3, acc)}},
		"lost":     {Bar{Lost: true}, []barRect{at(223, 20, 36, th.Danger.Alpha(.2)), at(223, 53, 3, th.Danger)}},
	} {
		got := barRects(th, r, 1, []Bar{v.bar}, 100)
		if len(got) != len(v.want) {
			t.Errorf("%s: %+v, want %+v", name, got, v.want)
			continue
		}
		for i := range got {
			if got[i] != v.want[i] {
				t.Errorf("%s: %+v, want %+v", name, got[i], v.want[i])
			}
		}
	}
	many := make([]Bar, 80)
	for i := range many {
		many[i] = Bar{Value: 50, Color: acc}
	}
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		got := barRects(th, r, scale, many, 100)
		if len(got) != 54 {
			t.Errorf("scale %v: %d bars", scale, len(got))
		}
		for i, b := range got {
			right := (b.rect.X + b.rect.W) * scale
			if want := (r.X+r.W)*scale - float32(i)*4*scale; right-want > .6 || want-right > .6 {
				t.Errorf("scale %v: bar %d ends at %v, want %v", scale, i, right, want)
			}
		}
	}
}

// Download's accent and upload's second tone read on what they are drawn on, and apart from each other and from
// the colors that have a meaning, with every preset.
func TestSecondTone(t *testing.T) {
	for _, preset := range AccentPresets {
		for _, mode := range []string{"浅色", "深色"} {
			th := DesignTheme(ui.LightTheme(), mode, preset.ID, false)
			tone := SecondTone(th)
			for name, bg := range map[string]ui.Color{"frame": FrameFill(th), "hovered row": th.SurfaceHover, "bar": BarFill(th), "content": ContentFill(th)} {
				if r := Contrast(th.Accent, bg); r < 3 {
					t.Errorf("%s %s: the accent on the %s is %.2f:1, want at least 3:1", preset.ID, mode, name, r)
				}
				for what, ink := range map[string]ui.Color{"accent ink": AccentInk(th), "second tone": tone} {
					if r := Contrast(ink, bg); r < 4.5 {
						t.Errorf("%s %s: %s on the %s is %.2f:1, want at least 4.5:1", preset.ID, mode, what, name, r)
					}
				}
			}
			if r := Contrast(tone, th.Accent); r < 1.4 {
				t.Errorf("%s %s: the two tones are %.2f:1, want at least 1.4:1", preset.ID, mode, r)
			}
			if hue := oklabHue(tone); hue < 190 || hue > 335 {
				t.Errorf("%s %s: hue %.0f is among the red, amber and green", preset.ID, mode, hue)
			}
		}
	}
}
