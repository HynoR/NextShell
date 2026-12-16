package appui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
	"nextshell.dev/v2/internal/diagnostics"
)

// traceState is the route-trace drawer: the host traced and what the trace printed.
type traceState struct {
	drawer           ui.Handle
	open, busy       bool
	name, host, text string
	id               string // the diagnostic the text answers
	list             ui.ListState
}

// pingCard is the left column's 延迟 line: the round trip to the server, over a graph of the last ones,
// which opens the route trace.
func (a *App) pingCard(c *ui.Context, s *Session) {
	if s.Local {
		return
	}
	t := c.Theme()
	value, color := "—", t.TextMuted
	h := a.monitor.hosts[hostKey(s)]
	live := h != nil && h.latency > 0 && a.sampling(s) && !a.cached(s, h)
	if live {
		ms := float64(h.latency) / float64(time.Millisecond)
		value = fmt.Sprintf("%.0f ms", max(ms, 1))
		color = pingColor(t, ms)
	}
	tip := a.pingTip(s, h, live) + " · 点击路由追踪"
	b := ui.ButtonBase(c).Label("PING 延迟 "+value+"，点击路由追踪").Tooltip(tip).Column().FillWidth().Padding(10, 12).Gap(6).BorderColor(t.Border).BorderWidth(1, 0, 0, 0)
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(8, 8).Radius(4).Background(color)
			sectionLabel(c, "PING 延迟").Grow(1)
			ui.Text(c, value).Font("monospace").FontSize(12).Bold().TextColor(color).SingleLine()
			ui.Icon(c, appIcons["chevron-right"]).FontSize(12).TextColor(t.TextMuted)
		})
		if live && len(h.pings) >= 2 {
			pingGraph(c, h.pings, color)
		}
	})
	if b.Clicked() {
		a.openTrace(s)
	}
}

// pingColor is a round trip's color: green under 100 ms, amber under 300, then red.
func pingColor(t *ui.Theme, ms float64) ui.Color {
	switch {
	case ms < 100:
		return t.Success
	case ms < 300:
		return t.Warning
	}
	return t.Danger
}

// pingTip is the PING card's tooltip: the last round trips at a glance, or why it shows none.
func (a *App) pingTip(s *Session, h *hostMonitor, live bool) string {
	switch {
	case a.P.Exited(s.ID):
		return "连接已断开"
	case !a.monitorOn(s):
		return "本主机未开启状态监控"
	case a.monitorStopped(s):
		return "无法读取主机状态"
	case h == nil || h.snap.At.IsZero():
		return "等待首次测量"
	case a.cached(s, h):
		return "暂无最新测量"
	case !live:
		return "服务器未在时限内应答"
	}
	var lo, hi, sum time.Duration
	n, lost := 0, 0
	for _, d := range h.pings {
		if d == 0 {
			lost++
			continue
		}
		if n == 0 || d < lo {
			lo = d
		}
		hi, sum, n = max(hi, d), sum+d, n+1
	}
	if n == 0 {
		return "服务器未在时限内应答"
	}
	ms := func(d time.Duration) float64 { return max(float64(d)/float64(time.Millisecond), 1) }
	tip := fmt.Sprintf("最近 %d 次：最低 %.0f / 平均 %.0f / 最高 %.0f ms", len(h.pings), ms(lo), ms(sum/time.Duration(n)), ms(hi))
	if lost > 0 {
		tip += fmt.Sprintf("，超时 %d 次", lost)
	}
	return tip
}

// pingGraph draws the last round trips left to right, broken where one was not answered in time, which a
// red tick marks. The scale reaches at least 50 ms so a steady link stays low and flat.
func pingGraph(c *ui.Context, pings []time.Duration, color ui.Color) {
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

func (a *App) openTrace(s *Session) {
	tr := &a.monitor.trace
	tr.open, tr.name, tr.host = true, orDefault(s.Connection.Name, s.Title), s.Connection.Host
	a.startTrace()
}
func (a *App) startTrace() {
	tr := &a.monitor.trace
	tr.id = a.P.Diagnose("traceroute", tr.host)
	tr.busy, tr.text = tr.id != "", ""
}

// traceDrawer slides over the main window beside the left column while a route trace is open.
func (a *App) traceDrawer(c *ui.Context) {
	tr := &a.monitor.trace
	if !tr.open {
		return
	}
	t := c.Theme()
	if c.Shortcut(0, ui.KeyEscape) {
		tr.open = false
		a.P.CancelDiagnostic()
		return
	}
	// The drawer sits beside the left column. That column is not drawn without a session, so the drawer starts at the window's edge.
	inset := float32(leftWidth)
	if a.current() == nil {
		inset = 0
	}
	ui.Overlay(c, func() {
		ui.Column(c).Absolute().Top(max(c.TitleBar().Height, 44)).Bottom(0).Left(inset).Width(440).Padding(14).Gap(10).Background(t.Surface).BorderColor(t.Border).BorderWidth(0, 1, 0, 1).Shadow(8, 0, 24, 0, ui.RGBA(0, 0, 0, .25)).Label("路由追踪").Bind(&tr.drawer).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "路由追踪 · "+tr.name).Bold().SingleLine().Grow(1).MinWidth(0)
				if iconButton(c, "关闭路由追踪", "close").Clicked() {
					tr.open = false
					a.P.CancelDiagnostic()
				}
			})
			muted(c, "目标地址："+tr.host)
			if tr.busy {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c)
					muted(c, "正在追踪路由…")
				})
			}
			missing := !tr.busy && (strings.Contains(tr.text, "executable file not found") || strings.Contains(tr.text, "no such file or directory"))
			if missing {
				ui.Text(c, "未找到 nexttrace，安装后在「设置 → 网络工具」中配置路径").FillWidth()
			}
			hops, notes := diagnostics.ParseTrace(tr.text)
			if len(hops) > 0 && !missing {
				// nexttrace's lines, one per probe, as a table of hops; what it said around them stays above.
				if len(notes) > 0 {
					muted(c, strings.Join(notes, "\n")).FontSize(11).Wrap().Selectable().FillWidth()
				}
				a.hopTable(c, hops)
			} else {
				ui.Scroll(c).Grow(1).FillWidth().Children(func() {
					if tr.text != "" && !missing {
						ui.Text(c, tr.text).Font("monospace").FontSize(12).Wrap().Selectable().FillWidth().Padding(8).Radius(6).Background(t.Background).Label("路由追踪结果")
					}
				})
			}
			ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
				if len(hops) > 0 && !tr.busy && ghost(c, "复制原始输出", "").Clicked() {
					a.P.CopyText(tr.text)
					a.toast("已复制原始输出")
				}
				if missing && ui.Button(c, "打开设置").Clicked() {
					a.later(func() { a.openSettings("网络工具") })
				}
				if tr.busy && ui.Button(c, "停止").Clicked() {
					a.P.CancelDiagnostic()
				}
				if !tr.busy && ui.PrimaryButton(c, "重新追踪").Clicked() {
					a.startTrace()
				}
			})
		})
	})
}

// hopTable is the route, one row per TTL: the addresses that answered, each probe's round trip and what
// nexttrace knows of the address.
func (a *App) hopTable(c *ui.Context, hops []diagnostics.Hop) {
	cols := []ui.TableColumn{{Title: "跳", Width: 36, Align: ui.End}, {Title: "地址"}, {Title: "延迟（ms）", Width: 130}, {Title: "说明", Width: 92}}
	ui.Table(c.Key("trace-hops"), &a.monitor.trace.list, cols, len(hops), func(row, col int) {
		h := hops[row]
		text := []string{strconv.Itoa(h.TTL), hopAddress(h), hopRTTs(h), h.Note}[col]
		e := ui.Text(c, text).FontSize(12).SingleLine()
		if col == 1 || col == 2 {
			e.Font("monospace")
		}
		if h.Timeout() {
			e.TextColor(c.Theme().TextMuted)
		}
		if col == 1 && len(h.IPs) > 1 || col == 3 && h.Note != "" {
			e.Tooltip(text)
		}
	}).Grow(1).FillWidth().Label("路由追踪结果")
}

// hopAddress is the hop's address, the first one with a count of the others, or * when none answered.
func hopAddress(h diagnostics.Hop) string {
	switch len(h.IPs) {
	case 0:
		return "*"
	case 1:
		return h.IPs[0]
	}
	return fmt.Sprintf("%s 等 %d 个", h.IPs[0], len(h.IPs))
}

// hopRTTs is each probe's round trip, * for one unanswered.
func hopRTTs(h diagnostics.Hop) string {
	parts := make([]string, len(h.RTTs))
	for i, v := range h.RTTs {
		parts[i] = "*"
		if v >= 0 {
			parts[i] = strconv.FormatFloat(v, 'f', 2, 64)
		}
	}
	return strings.Join(parts, " / ")
}
