package kit

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
)

// Pill is a short status word or a count on its own tint; the dark theme needs a stronger tint to show it.
func Pill(c *ui.Context, text string, col ui.Color) ui.Element {
	tint := float32(.12)
	if c.Theme().Dark {
		tint = .2
	}
	return ui.Box(c).Padding(1, 8).Radius(RadiusFull).Background(col.Alpha(tint)).Shrink(0).Children(func() {
		ui.Text(c, text).FontSize(FontCaption).TextColor(col).SingleLine()
	})
}

// Chip is a small square tinted with color, with an icon in that color.
func Chip(c *ui.Context, icon string, color ui.Color, size float32) {
	t := c.Theme()
	ui.Box(c).Size(size, size).Radius(t.Radius).Shrink(0).Center().Background(color.Alpha(.14).Over(t.Surface)).Children(func() {
		ui.Icon(c, Icons[icon]).FontSize(size * .5).TextColor(color)
	})
}

// Faint is a table cell's secondary text, readable on the chosen row too.
func Faint(c *ui.Context, s string, chosen bool) ui.Element {
	return ui.Text(c, s).FontSize(FontSmall).TextColor(MutedOnRow(c.Theme(), chosen)).SingleLine()
}

// BarsH is the height of Bars, which a row without data yet keeps too.
const BarsH = 36

// Bar is one reading of Bars: Value from 0 up, in Color, and Top stacked on it in the second tone. Lost is a
// reading that was asked for and did not come.
type Bar struct {
	Value, Top float64
	Color      ui.Color
	Lost       bool
}

// Bars is the left column's graph: a thin bar per reading, up to ceiling, the newest at the right edge and as
// many before it as the width holds. A reading of 0 is a mark in a quiet color, a lost one a faint red bar
// of the whole height on a red foot, and one past the ceiling is cut, with a gap near its top.
func Bars(c *ui.Context, label string, bars []Bar, ceiling float64) ui.Element {
	return ui.Box(c).FillWidth().Height(BarsH).Label(label).PassThrough().Draw(func(p *ui.Painter, r ui.Rect) {
		for _, b := range barRects(p.Theme(), r, p.Scale(), bars, ceiling) {
			p.Fill(b.rect, b.color, 0)
		}
	})
}

// idleMark is the color of a reading of 0: the border's, deepened, as that alone does not show on the light frame.
func idleMark(t *ui.Theme) ui.Color { return t.Border.Mix(t.TextMuted, .5) }

type barRect struct {
	rect  ui.Rect
	color ui.Color
}

// barRects is what Bars fills in r: bars 3 DIPs wide and 1 apart, on whole device pixels of scale.
func barRects(t *ui.Theme, r ui.Rect, scale float32, bars []Bar, ceiling float64) (out []barRect) {
	px := func(v float32) float32 { return float32(math.Round(float64(v*scale))) / scale }
	pitch, width, foot := px(4), px(3), px(r.Y+r.H)
	height := foot - px(r.Y)
	fill := func(x, from, to float32, col ui.Color) { // from and to are heights above the foot
		if to > from {
			out = append(out, barRect{ui.Rect{X: x, Y: foot - to, W: width, H: to - from}, col})
		}
	}
	x := px(r.X+r.W) - width
	for i := len(bars) - 1; i >= 0 && x >= px(r.X); i, x = i-1, x-pitch {
		b := bars[i]
		all := b.Value + b.Top
		switch {
		case b.Lost:
			fill(x, 0, height, t.Danger.Alpha(.2))
			fill(x, 0, px(3), t.Danger)
		case all <= 0:
			fill(x, 0, px(1), idleMark(t))
		case all > ceiling:
			fill(x, 0, height-px(4), b.Color)
			fill(x, height-px(3), height, b.Color)
		default:
			top := max(px(height*float32(all/ceiling)), px(1))
			low := px(top * float32(b.Value/all))
			fill(x, 0, low, b.Color)
			fill(x, low, top, SecondTone(t))
		}
	}
	return out
}

func ReadOnlyTag(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Text(c, "只读").NoWrap().Shrink(0).FontSize(FontCaption).TextColor(t.TextMuted).Padding(0, 6).Radius(RadiusFull).Border(1, t.Border).Tooltip("可以连接，只有管理员能修改")
}

// Dot is the one light of a connection's state, 8 across, in the state's color as StatusLight draws it.
func Dot(c *ui.Context, color ui.Color) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(RadiusFull).Shrink(0).Background(StatusLight(c.Theme(), color))
}

func Muted(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).FontSize(FontSmall).TextColor(c.Theme().TextMuted)
}

// CachedChip marks what is shown as old data.
func CachedChip(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Text(c, "缓存数据").FontSize(FontCaption).TextColor(t.Warning).SingleLine().Padding(1, 6).Radius(RadiusSmall).Background(t.Warning.Alpha(.14)).Label("缓存数据")
}

// MeterLine is a reading of the left column: its name and percent over a thin bar in the accent, amber from
// 80% and red from 90%. The text and the bar are colored by the whole number shown, so 79.6% and 80.1%, which
// both read "80%", are both amber. A negative percent is no reading yet: "—" over an empty bar. extra, when
// given, sits between the name and the figure (the 缓存数据 chip).
func MeterLine(c *ui.Context, name string, percent float64, extra func()) ui.Element {
	shown := "—"
	if percent >= 0 {
		shown = fmt.Sprintf("%.0f%%", percent)
	}
	return MeterFigures(c, name, shown, percent, extra)
}

// MeterFigures is MeterLine showing other figures than the percent the bar is filled to.
func MeterFigures(c *ui.Context, name, shown string, percent float64, extra func()) ui.Element {
	return ui.Column(c.Key("meter-" + name)).FillWidth().Gap(6).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			Muted(c, name).SingleLine().TruncateMiddle().Grow(1).MinWidth(0) // a mount's end tells it from the others
			if extra != nil {
				extra()
			}
			Figure(c, shown, MeterInk(c.Theme(), percent)).Shrink(0)
		})
		ui.Meter(c, max(math.RoundToEven(percent), 0), 0, 100, meterLevels(c.Theme())).Label(name).FillWidth().Height(4).Radius(RadiusFull)
	})
}

// Figure is a reading's value, at the right of its name.
func Figure(c *ui.Context, s string, ink ui.Color) ui.Element {
	return ui.Text(c, s).Font("monospace").FontSize(FontSmall).TextColor(ink).SingleLine()
}

// MeterInk is the color of a percent's figure, by the whole number that %.0f prints; muted for a negative
// one, which is no reading yet.
func MeterInk(t *ui.Theme, percent float64) ui.Color {
	if percent < 0 {
		return t.TextMuted
	}
	return meterTextColor(t, math.RoundToEven(percent))
}

// DirtyDot marks a document with edits not saved: the orange dot of its tab, in the editor window too.
func DirtyDot(c *ui.Context) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(RadiusFull).Shrink(0).Background(c.Theme().Warning).Label("未保存")
}

// Count is how many of something there are: ui.Badge, the one look of a count (Pill is for a short
// tag or a state's word). A count that needs a look (pending, failed) takes col for its
// number; a zero col keeps the text's.
func Count(c *ui.Context, n int, col ui.Color) ui.Element {
	b := ui.Badge(c, fmt.Sprint(n))
	if col != (ui.Color{}) {
		b.TextColor(col)
	}
	return b
}
