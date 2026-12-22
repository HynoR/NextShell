package appui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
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

// pingCard is the left column's 延迟 row, the last of its readings: the round trip to the server, over a
// graph of the last ones, which opens the route trace.
func (a *App) pingCard(c *ui.Context, s *Session) {
	if s.Local {
		return
	}
	t := c.Theme()
	value, color := "—", t.TextMuted
	h := a.monitor.hosts[hostKey(s)]
	fresh := h != nil && a.sampling(s) && !a.cached(s, h)
	live := fresh && h.latency > 0
	if live {
		ms := float64(h.latency) / float64(time.Millisecond)
		value = fmt.Sprintf("%.0f ms", max(ms, 1))
		color = pingColor(ms, t.Text, t.Warning, t.Danger)
	}
	var bars []kit.Bar
	ceiling := 0.0
	if fresh { // an unanswered last one still shows
		bars, ceiling = pingBars(t, h.pings)
	}
	tip := a.pingTip(s, h, live) + "\n点击追踪路由"
	if a.sidebarRow(c, "延迟 "+value+"，点击路由追踪", tip, nil, func() {
		barsRow(c, "延迟", func() { kit.Figure(c, value, color).Shrink(0) }, "延迟柱状图", bars, ceiling)
	}) {
		a.openTrace(s)
	}
}

// pingBars is a bar per round trip and the ms the graph reaches: at least 50, so a quick link stays low, and at
// most half as much again as the 90th percentile, so one slow answer is cut at the top and the others keep
// their height.
func pingBars(t *ui.Theme, pings []time.Duration) (bars []kit.Bar, ceiling float64) {
	warning, critical := kit.MeterColors(t) // as the bars above
	var answered []float64
	for _, d := range pings {
		ms := float64(d) / float64(time.Millisecond)
		bars = append(bars, kit.Bar{Value: ms, Color: pingColor(ms, t.Accent, warning, critical), Lost: d == 0})
		if d > 0 {
			answered = append(answered, ms)
		}
	}
	if n := len(answered); n > 0 {
		slices.Sort(answered)
		ceiling = min(answered[n-1], 1.5*answered[(n*9+9)/10-1])
	}
	return bars, max(ceiling, 50)
}

// pingColor is a round trip's color of three: calm under 100 ms, warning under 300, then critical.
func pingColor(ms float64, calm, warning, critical ui.Color) ui.Color {
	switch {
	case ms < 100:
		return calm
	case ms < 300:
		return warning
	}
	return critical
}

// pingTip is the PING card's tooltip: the last round trips at a glance, or why it shows none.
func (a *App) pingTip(s *Session, h *hostMonitor, live bool) string {
	switch {
	case a.P.Exited(s.ID):
		return "已断开"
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
	tip := fmt.Sprintf("%.0f 到 %.0f ms，平均 %.0f ms", ms(lo), ms(hi), ms(sum/time.Duration(n)))
	if lost > 0 {
		tip += fmt.Sprintf("，超时 %d 次", lost)
	}
	return tip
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
		kit.Drawer(c, ui.Column(c)).Absolute().Top(max(c.TitleBar().Height, 44)).Bottom(0).Left(inset).Width(440).Padding(14).Gap(10).Label("路由追踪").Bind(&tr.drawer).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "路由追踪 · "+tr.name).Bold().SingleLine().Grow(1).MinWidth(0)
				if kit.IconButton(c, "关闭路由追踪", "close").Clicked() {
					tr.open = false
					a.P.CancelDiagnostic()
				}
			})
			kit.Muted(c, "目标地址："+tr.host)
			if tr.busy {
				kit.LoadingLine(c, "正在追踪路由…")
			}
			missing := !tr.busy && (strings.Contains(tr.text, "executable file not found") || strings.Contains(tr.text, "no such file or directory"))
			if missing {
				ui.Text(c, "未找到 nexttrace，安装后在「设置 → 终端」中配置路径").FillWidth()
			}
			hops, notes := diagnostics.ParseTrace(tr.text)
			if len(hops) > 0 && !missing {
				// nexttrace's lines, one per probe, as a table of hops; what it said around them stays above.
				if len(notes) > 0 {
					kit.Muted(c, strings.Join(notes, "\n")).FontSize(kit.FontCaption).Wrap().Selectable().FillWidth()
				}
				a.hopTable(c, hops)
			} else {
				ui.Scroll(c).Grow(1).FillWidth().Children(func() {
					if tr.text != "" && !missing {
						kit.CodeBox(c).Children(func() {
							ui.Text(c, tr.text).Font("monospace").FontSize(kit.FontSmall).Wrap().Selectable().FillWidth().Label("路由追踪结果")
						})
					}
				})
			}
			ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
				if len(hops) > 0 && !tr.busy && kit.Ghost(c, "复制原始输出", "").Clicked() {
					a.copy(tr.text, "原始输出")
				}
				if missing && ui.Button(c, "打开设置").Clicked() {
					a.later(a.openNexttrace)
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
		e := ui.Text(c, text).FontSize(kit.FontSmall).SingleLine()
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
