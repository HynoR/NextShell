package kit

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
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

// SparklineH is the height of a Sparkline, which a row without data yet keeps too.
const SparklineH = 36

// SparkPoint is one reading of a Sparkline: where it lies along the line, and its value. Lost is a reading
// that was asked for and did not come.
type SparkPoint struct {
	At, Value float64
	Lost      bool
}

// Sparkline is the left column's graph: the last readings as one thin line in the accent, from 0 up to
// ceiling, with nothing around it. It breaks at a lost reading, which a short red tick on its floor marks.
// With fewer than two points it only keeps its room, so the first line does not move what is below.
func Sparkline(c *ui.Context, label string, pts []SparkPoint, ceiling float64) ui.Element {
	t := c.Theme()
	box := ui.Box(c).FillWidth().Height(SparklineH).Label(label).PassThrough()
	if len(pts) < 2 {
		return box
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		in := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2} // the stroke's own width, not cut at the edges
		x, y := chart.NewLinear(pts[0].At, pts[len(pts)-1].At), chart.NewLinear(0, ceiling)
		xs, ys := make([]float32, len(pts)), make([]float32, len(pts))
		for i, pt := range pts {
			xs[i], ys[i] = x.At(pt.At), y.At(pt.Value)
			if pt.Lost {
				ys[i] = float32(math.NaN())
				px := chart.X(in, xs[i])
				p.Line(px, in.Y+in.H-6, px, in.Y+in.H, 2, t.Danger)
			}
		}
		for i, pt := range pts { // a reading between two lost ones has no line to be on
			if !pt.Lost && (i == 0 || pts[i-1].Lost) && (i == len(pts)-1 || pts[i+1].Lost) {
				p.Fill(ui.Rect{X: chart.X(in, xs[i]) - 1, Y: chart.Y(in, ys[i]) - 1, W: 2, H: 2}, t.Accent, 1)
			}
		}
		p.StrokePath(chart.Line(in, xs, ys, chart.CurveLinear), 1.5, t.Accent)
	})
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
