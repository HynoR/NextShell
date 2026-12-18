package kit

import (
	"fmt"
	"math"
	"time"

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

// StatusPill is a session's state: a dot and the word on the state's tint.
func StatusPill(c *ui.Context, text string, col ui.Color) ui.Element {
	tint := float32(.12)
	if c.Theme().Dark {
		tint = .2
	}
	return ui.Row(c).Height(22).Padding(0, 9, 0, 8).Gap(6).AlignItems(ui.Center).Radius(RadiusFull).Background(col.Alpha(tint)).Shrink(0).Children(func() {
		Dot(c, col)
		ui.Text(c, text).FontSize(FontSmall).Bold().TextColor(col).SingleLine()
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

// PingGraph draws the last round trips left to right, broken where one was not answered in time, which a
// red tick marks. The scale reaches at least 50 ms so a steady link stays low and flat.
func PingGraph(c *ui.Context, pings []time.Duration, color ui.Color) {
	t := c.Theme()
	ceiling := 50.0
	for _, d := range pings {
		ceiling = max(ceiling, 1.2*float64(d)/float64(time.Millisecond))
	}
	ui.Box(c).FillWidth().Height(20).Label("PING 曲线").PassThrough().Draw(func(p *ui.Painter, r ui.Rect) {
		x, y := chart.NewLinear(0, float64(len(pings)-1)), chart.NewLinear(0, ceiling)
		xs, ys := make([]float32, len(pings)), make([]float32, len(pings))
		for i, d := range pings {
			xs[i], ys[i] = x.At(float64(i)), float32(math.NaN())
			if d > 0 {
				ys[i] = y.At(float64(d) / float64(time.Millisecond))
			}
		}
		in := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}
		for i, d := range pings {
			if d == 0 {
				px := chart.X(in, xs[i])
				p.Line(px, r.Y, px, r.Y+r.H, 1, t.Danger)
			}
		}
		p.StrokePath(chart.Line(in, xs, ys, chart.CurveLinear), 1.5, color)
	})
}

func ReadOnlyTag(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Text(c, "只读").NoWrap().Shrink(0).FontSize(FontCaption).TextColor(t.TextMuted).Padding(0, 6).Radius(RadiusFull).Border(1, t.Border).Tooltip("共享空间只有管理员能修改，你可以连接其中的主机")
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

// MeterRow is a metric's name and value over its bar, amber from 70% and red from 90%. The text and the bar
// are colored by the whole number shown, so 69.6% and 70.1%, which both read "70%", are both amber.
func MeterRow(c *ui.Context, name string, percent float64, detail string, color ui.Color) ui.Element {
	percent = math.RoundToEven(percent) // what %.0f prints
	return ui.Column(c.Key("meter-" + name)).FillWidth().Gap(3).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			Muted(c, name).Grow(1)
			if detail != "" {
				ui.Text(c, detail).Font("monospace").FontSize(FontCaption).TextColor(c.Theme().TextMuted).SingleLine()
			}
			if detail != "—" {
				ui.Text(c, fmt.Sprintf("%.0f%%", percent)).Font("monospace").FontSize(FontSmall).Bold().SingleLine().Width(38).TextAlign(ui.End).TextColor(meterTextColor(c.Theme(), percent))
			}
		})
		ui.Meter(c, percent, 0, 100, meterLevels(c.Theme(), color)).Label(name).FillWidth().Height(6).Radius(RadiusFull)
	})
}

// DirtyDot marks a document with edits not saved: the orange dot of its tab, in the editor window too.
func DirtyDot(c *ui.Context) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(RadiusFull).Shrink(0).Background(c.Theme().Warning).Label("未保存")
}

// Count is how many of something there are: ui.Badge, the one look of a count (StatusPill is for a
// state's word, Pill for a short tag). A count that needs a look (pending, failed) takes col for its
// number; a zero col keeps the text's.
func Count(c *ui.Context, n int, col ui.Color) ui.Element {
	b := ui.Badge(c, fmt.Sprint(n))
	if col != (ui.Color{}) {
		b.TextColor(col)
	}
	return b
}
