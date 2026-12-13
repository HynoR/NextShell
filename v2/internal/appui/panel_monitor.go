package appui

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
	"nextshell.dev/v2/internal/monitor"
)

// hostMonitor is what the app knows of one host's server, kept per host (not per tab) so a reconnected or
// switched-back host shows its last data at once, until a fresh sample replaces it.
type hostMonitor struct {
	history    monitor.History
	snap, full monitor.Snapshot // the last sample, and the last one with processes and connections
	session    string           // the session that sent snap
	latency    time.Duration    // 0 when unknown
	pings      []time.Duration  // the last pingKeep round trips, oldest first; 0 is one not answered in time
	nic        string           // the interface the left column shows
	// A failed sample counts against failSession; stopAfter in a row stop its sampling until a retry,
	// a reconnect (a new session) or a good sample.
	fails       int
	failSession string
	failErr     error
}

type monitorState struct {
	hosts                         map[string]*hostMonitor // by hostKey
	watching, detailed            map[string]bool         // sessions sampled lightly, and with the full probe
	tools                         []toolTab
	tool                          string // key of the shown tool tab; "" while a terminal shows
	trace                         traceState
	filter, netFilter             string
	processList, networkList      ui.ListState
	processRow, networkRow        int
	processSort                   ui.SortOrder
	netSort                       ui.SortOrder
	detail                        int // PID shown in the process drawer
	historyDisk, historyInterface string
}

const (
	allNICs     = "全部网卡"
	cachedAfter = 6 * time.Second // a sample older than this is shown as 缓存数据
	stopAfter   = 3               // failed samples in a row before a server is left alone
	pingKeep    = 60              // round trips the PING card's graph keeps
)

func (s *monitorState) init() {
	s.hosts = map[string]*hostMonitor{}
	s.watching, s.detailed = map[string]bool{}, map[string]bool{}
	s.processRow, s.networkRow = -1, -1
	s.processSort = ui.SortOrder{Column: "CPU", Descending: true}
	s.netSort = ui.SortOrder{Column: "协议"} // listeners first
}

// hostKey names the host a session belongs to: its saved connection, or the session when it has none.
func hostKey(s *Session) string { return orDefault(s.Connection.ID, s.ID) }
func (a *App) hostKeyOf(session string) string {
	if i := a.tabIndex(session); i >= 0 {
		return hostKey(a.Tabs[i])
	}
	return session
}

func (s *monitorState) handle(a *App, e Event) {
	if d := e.Diagnostic; d != nil && d.ID == s.trace.id {
		s.trace.busy, s.trace.text = false, d.Text
	}
	m := e.Monitor
	if m == nil {
		return
	}
	key := a.hostKeyOf(m.Session)
	if m.Err != nil {
		h := s.entry(key)
		if h.failSession != m.Session {
			h.failSession, h.fails = m.Session, 0
		}
		if h.fails++; h.fails == stopAfter {
			a.logErr("无法读取主机状态", m.Err)
		}
		h.failErr = m.Err
		return
	}
	if h := s.record(key, m.Snapshot); h != nil {
		h.session, h.latency, h.fails = m.Session, m.Latency, 0
		if h.pings = append(h.pings, m.Latency); len(h.pings) > pingKeep {
			h.pings = h.pings[len(h.pings)-pingKeep:]
		}
	}
}

// entry is the host's record, made when it has none, for at most 32 hosts, dropping the stalest.
func (s *monitorState) entry(key string) *hostMonitor {
	h := s.hosts[key]
	if h != nil {
		return h
	}
	if len(s.hosts) >= 32 {
		oldest := ""
		var at time.Time
		for key, o := range s.hosts {
			if len(o.history.Points) == 0 {
				oldest = key
				break
			}
			last := o.history.Points[len(o.history.Points)-1].At
			if at.IsZero() || last.Before(at) {
				at, oldest = last, key
			}
		}
		delete(s.hosts, oldest)
	}
	h = &hostMonitor{}
	s.hosts[key] = h
	return h
}

// record keeps the sample as the host's latest and in its history.
// It returns nil for a sample older than the last.
func (s *monitorState) record(key string, snap monitor.Snapshot) *hostMonitor {
	h := s.entry(key)
	if !h.history.Append(snap) {
		return nil
	}
	h.snap = snap
	if snap.Detail {
		h.full = snap
	}
	return h
}

// monitorOn is the host's monitoring switch as saved now, so turning it off takes effect on open tabs.
func (a *App) monitorOn(s *Session) bool {
	if cc, ok := a.host(s.Connection.ID); ok && s.Connection.ID != "" {
		return cc.Monitor
	}
	return s.Connection.Monitor
}

// sampling says whether the session's server is being sampled: connected, its switch on, and not given up on.
func (a *App) sampling(s *Session) bool {
	return !s.Local && !a.P.Exited(s.ID) && a.monitorOn(s) && !a.monitorStopped(s)
}

// monitorStopped says the connected session's server failed stopAfter samples in a row: it is left alone, and
// the panels offer to turn its monitoring off or to try again.
func (a *App) monitorStopped(s *Session) bool {
	h := a.monitor.hosts[hostKey(s)]
	return h != nil && h.fails >= stopAfter && h.failSession == s.ID && !a.P.Exited(s.ID)
}

// monitorOff turns the server's monitoring off for good: its saved connection, and this session's own copy.
func (a *App) monitorOff(s *Session) {
	s.Connection.Monitor = false
	if cc, ok := a.host(s.Connection.ID); ok && s.Connection.ID != "" {
		cc.Monitor = false
		a.report(a.P.SaveConnection(cc, nil), "已关闭此主机的状态监控，可在主机设置中重新开启")
		a.reload()
	}
}

// monitorUnreadable is what the panels show in place of a server's status once it is given up on.
// centered is for the panels that center it; the sidebar's section keeps it to the left.
func (a *App) monitorUnreadable(c *ui.Context, s *Session, centered bool) {
	why := "连接超时或无响应"
	h := a.monitor.hosts[hostKey(s)]
	unsupported := h != nil && errors.Is(h.failErr, monitor.ErrUnsupported)
	if unsupported {
		why = "仅支持 Linux"
	}
	col := ui.Column(c).FillWidth().MaxWidth(280).Gap(8)
	if centered {
		col.AlignItems(ui.Center)
	}
	col.Children(func() {
		msg := ui.Text(c, "无法获取主机状态，"+why).FontSize(12).Wrap()
		if centered {
			msg.TextAlign(ui.Center)
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			// A server that is not Linux will not answer a retry either: it is offered, but not as the main action.
			retry := ui.PrimaryButton
			if unsupported {
				retry = ui.Button
			}
			if retry(c, "重试").Clicked() {
				a.later(func() {
					if h := a.monitor.hosts[hostKey(s)]; h != nil {
						h.fails = 0
					}
				})
			}
			if ghost(c, "关闭状态监控", "").Tooltip("不再读取此主机的状态，可在主机设置中重新开启").Clicked() {
				a.later(func() { a.monitorOff(s) })
			}
		})
	})
}

// cached says whether what the host shows is old: from another session, or not renewed for a while.
func (a *App) cached(s *Session, h *hostMonitor) bool {
	return h.session != s.ID || time.Since(h.snap.At) > cachedAfter
}

// watchMonitor samples the active connected SSH session while the left column or the 系统信息 tab shows it,
// and every host with a process or network tab open, with the full probe, until the tab closes.
func (a *App) watchMonitor() {
	s := &a.monitor
	light, full := map[string]bool{}, map[string]bool{}
	sysinfo := !a.layout.benchHidden && a.layout.bench == benchSysinfo
	if r := a.remote(); r != nil && a.sampling(r) && (!a.layout.leftHidden || sysinfo) {
		light[r.ID] = true
	}
	for _, t := range s.tools {
		if r := a.toolSession(t); r != nil && a.sampling(r) {
			light[r.ID], full[r.ID] = true, true
		}
	}
	for id := range s.detailed {
		if !full[id] {
			a.P.WatchMonitorDetail(id, false)
			delete(s.detailed, id)
		}
	}
	for id := range full {
		if !s.detailed[id] {
			a.P.WatchMonitorDetail(id, true)
			s.detailed[id] = true
		}
	}
	for id := range s.watching {
		if !light[id] {
			a.P.WatchMonitor(id, false)
			delete(s.watching, id)
		}
	}
	for id := range light {
		if !s.watching[id] {
			a.P.RefreshMonitor(id)
			a.P.WatchMonitor(id, true)
			s.watching[id] = true
		}
	}
}

// sysinfoPanel is the workbench's 系统信息 tab: static facts on the left, history
// charts on the right, stacked when the panel is narrower than about 720.
func (a *App) sysinfoPanel(c *ui.Context) {
	sess := a.remote()
	if sess == nil {
		emptyState(c, "状态监控仅支持远程会话", "切换到远程会话的标签页")
		return
	}
	h := a.monitor.hosts[hostKey(sess)]
	switch {
	case !a.monitorOn(sess):
		emptyState(c, "状态监控已关闭", "可在主机设置中开启「状态监控」")
	case a.monitorStopped(sess):
		ui.Column(c).Fill().Padding(24).Center().Children(func() { a.monitorUnreadable(c, sess, true) })
	case h == nil || h.snap.At.IsZero():
		reading(c)
	default:
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			// The right padding keeps the overlay scrollbar off the second chart column's legend and plot.
			body := ui.Column(c.Key("sysinfo")).FillWidth().Padding(8, 14, 8, 8).Gap(12)
			// LayoutBounds is the previous frame. The first frame has no width and stays side by side.
			// 720 leaves the charts room beside the 360-wide facts for two 260-wide columns, or one; narrower
			// than that, the facts and the charts stack. The tab names the panel, so it has no title of its own.
			w := body.LayoutBounds().W
			if w <= 0 {
				c.Invalidate()
			}
			wide := w == 0 || w >= 720
			cached := a.cached(sess, h)
			body.Children(func() {
				if !wide {
					systemInfo(c, h)
					a.monitorHistory(c, h, cached)
					return
				}
				ui.Row(c).FillWidth().Gap(4 * Space).AlignItems(ui.Start).Children(func() {
					ui.Column(c).Width(360).Shrink(0).Children(func() { systemInfo(c, h) })
					ui.Column(c).Grow(1).MinWidth(0).Gap(12).Children(func() { a.monitorHistory(c, h, cached) })
				})
			})
		})
	}
}

// systemInfo is the static part: the system, its memory, swap and disks.
// Load changes with every sample, so the left column shows it and this list does not.
func systemInfo(c *ui.Context, h *hostMonitor) {
	t := c.Theme()
	m := h.snap
	rows := [][2]string{{"系统", strings.ReplaceAll(m.Info, "\n", " · ")}, {"内存", humanSize(int64(m.MemoryTotal))}}
	if m.SwapTotal > 0 {
		rows = append(rows, [2]string{"交换", humanSize(int64(m.SwapTotal))})
	}
	for _, d := range m.Disks {
		rows = append(rows, [2]string{"磁盘 " + d.Mount, fmt.Sprintf("%s / %s（%.0f%%）", humanSize(int64(d.UsedKB)*1024), humanSize(int64(d.TotalKB)*1024), d.UsedPercent)})
	}
	ui.Column(c).FillWidth().Gap(2 * Space).Children(func() {
		for _, kv := range rows {
			if kv[1] == "" {
				continue
			}
			ui.Row(c).FillWidth().Gap(8).Children(func() {
				ui.Text(c, kv[0]).FontSize(12).TextColor(t.TextMuted).Width(96).SingleLine()
				ui.Text(c, kv[1]).Font("monospace").FontSize(12).Wrap().Selectable().Grow(1).MinWidth(0)
			})
		}
	})
}

func reading(c *ui.Context) {
	ui.Column(c).Fill().Center().Gap(8).Children(func() {
		ui.Spinner(c)
		muted(c, "正在读取主机状态…")
	})
}

// cachedChip marks what is shown as old data.
func cachedChip(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Text(c, "缓存数据").FontSize(11).TextColor(t.Warning).SingleLine().Padding(1, 6).Radius(4).Background(t.Warning.Alpha(.14)).Label("缓存数据")
}

// Metric colors: CPU blue, memory green, swap indigo, disk cyan; upload orange, download green. A name it
// does not know is the accent.
func metricColor(t *ui.Theme, name string) ui.Color {
	dark := map[string]string{"cpu": "#4d9fff", "mem": "#34d399", "swap": "#818cf8", "disk": "#22d3ee", "up": "#fb923c", "down": "#34d399"}
	light := map[string]string{"cpu": "#2563eb", "mem": "#059669", "swap": "#4f46e5", "disk": "#0e7490", "up": "#c2410c", "down": "#047857"}
	colors := light
	if t.Dark {
		colors = dark
	}
	if hex, ok := colors[name]; ok {
		return ui.Hex(hex)
	}
	return t.Accent
}

// monitorSidebar is the left column's 系统监控: a section that folds, with the system line, load, bars for
// CPU, memory, swap and disk, one interface's network and its graph, and the process and network buttons.
func (a *App) monitorSidebar(c *ui.Context, sess *Session) {
	t := c.Theme()
	h := a.monitor.hosts[hostKey(sess)]
	has := h != nil && !h.snap.At.IsZero()
	cached := has && a.cached(sess, h)
	if has && !cached {
		c.After(time.Until(h.snap.At.Add(cachedAfter)) + 100*time.Millisecond) // flip to 缓存数据 if samples stop
	}
	open := &a.layout.monOpen
	parts := ui.CollapsibleBase(c, open)
	parts.Trigger.FillWidth().Padding(2, 0).Gap(4).AlignItems(ui.Center).Label("状态监控")
	parts.Trigger.Children(func() {
		icon := "chevron-right"
		if *open {
			icon = "chevron-down"
		}
		ui.Icon(c, appIcons[icon]).FontSize(12).TextColor(t.TextMuted)
		sectionLabel(c, "状态监控").Grow(1)
		if cached {
			cachedChip(c)
		}
	})
	parts.Panel(func() { a.monitorBody(c, sess, h, has) }).FillWidth().Gap(10)
}

func (a *App) monitorBody(c *ui.Context, sess *Session, h *hostMonitor, has bool) {
	t := c.Theme()
	switch {
	case sess.Local:
		muted(c, "本地终端不支持状态监控")
		return
	case !a.monitorOn(sess):
		muted(c, "状态监控已关闭")
		muted(c, "可在主机设置中开启")
		return
	}
	// A disconnect is told by the session card just above; the figures stay, and turn 缓存数据 once old.
	exited := a.P.Exited(sess.ID)
	if a.monitorStopped(sess) {
		a.monitorUnreadable(c, sess, false)
		return
	}
	if !has {
		if exited { // nothing was read: the section says why it is empty
			muted(c, "连接已断开")
		} else {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c)
				muted(c, "正在读取主机状态…")
			})
		}
		return
	}
	m := h.snap
	if m.Info != "" {
		line := strings.ReplaceAll(m.Info, "\n", " · ")
		muted(c, line).SingleLine().FillWidth().MinWidth(0).Tooltip(line)
	}
	if m.Load != "" {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			muted(c, "负载").Grow(1)
			ui.Text(c, m.Load).Font("monospace").FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
	}
	used := func(total, free uint64) string {
		return humanSize(int64(total-min(free, total))) + " / " + humanSize(int64(total))
	}
	if m.HasDelta {
		meterRow(c, "CPU", m.CPUPercent, "", metricColor(t, "cpu"))
	} else {
		meterRow(c, "CPU", 0, "—", metricColor(t, "cpu"))
	}
	meterRow(c, "内存", memoryRatio(m.MemoryTotal, m.MemoryAvailable)*100, used(m.MemoryTotal, m.MemoryAvailable), metricColor(t, "mem"))
	if m.SwapTotal > 0 {
		meterRow(c, "交换", memoryRatio(m.SwapTotal, m.SwapFree)*100, used(m.SwapTotal, m.SwapFree), metricColor(t, "swap"))
	} else {
		meterRow(c, "交换", 0, "未启用", metricColor(t, "swap"))
	}
	for i, d := range m.Disks {
		if d.Mount == "/" || i == len(m.Disks)-1 && !slices.ContainsFunc(m.Disks, func(d monitor.Disk) bool { return d.Mount == "/" }) {
			meterRow(c, "磁盘", d.UsedPercent, humanSize(int64(d.UsedKB)*1024)+" / "+humanSize(int64(d.TotalKB)*1024), metricColor(t, "disk")).Tooltip(d.Mount + "  " + d.Device)
			break
		}
	}
	a.networkRows(c, h)
	if len(m.Warnings) > 0 {
		ui.Text(c, "部分信息无法读取").FontSize(11).TextColor(t.Warning).Tooltip(strings.Join(m.Warnings, "\n"))
	}
	if exited {
		return
	}
	ui.Row(c).FillWidth().Gap(6).Padding(4, 0, 0, 0).Children(func() {
		for _, v := range []struct{ label, icon, kind string }{{"进程管理器", "cpu", toolProcess}, {"网络管理器", "globe", toolNetwork}} {
			b := ui.ButtonBase(c).Label(v.label).Grow(1).Basis(0).Height(28).Gap(4).Radius(t.Radius).Center().Border(1, t.Border)
			if b.Hovered() {
				b.Background(t.SurfaceHover)
			}
			b.Children(func() {
				ui.Icon(c, appIcons[v.icon]).FontSize(13).TextColor(t.TextMuted)
				ui.Text(c, v.label).FontSize(12).SingleLine()
			})
			if b.Clicked() {
				a.openTool(v.kind, sess)
			}
		}
	})
}

// networkRows is the interface choice, its graph and its rates.
func (a *App) networkRows(c *ui.Context, h *hostMonitor) {
	t := c.Theme()
	m := h.snap
	names := make([]string, 0, len(m.Interfaces))
	for name := range m.Interfaces {
		names = append(names, name)
	}
	sort.Strings(names)
	rx, tx, suffix := m.RXPerSecond, m.TXPerSecond, ""
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		muted(c, "网络")
		if len(names) == 0 {
			return
		}
		options := append([]string{allNICs}, names...)
		if !slices.Contains(options, h.nic) {
			h.nic = allNICs
		}
		ui.Spacer(c).Grow(1)
		compactSelect(c, "网卡", &h.nic, options)
	})
	if r, ok := m.Interfaces[h.nic]; ok {
		rx, tx, suffix = r.RXPerSecond, r.TXPerSecond, ":"+h.nic
	}
	netGraph(c, &h.history, suffix)
	ui.Row(c).FillWidth().Gap(8).Children(func() {
		ui.Text(c, "↑ "+humanSize(int64(tx))+"/s").Font("monospace").FontSize(11).TextColor(metricColor(t, "up")).SingleLine().Grow(1)
		ui.Text(c, "↓ "+humanSize(int64(rx))+"/s").Font("monospace").FontSize(11).TextColor(metricColor(t, "down")).SingleLine()
	})
}

// compactSelect is the monitor's small choice of an interface or a disk: the name and an arrow, as high as a
// meter's line, beside a label that says what it chooses, so 全部网卡 shows as 全部.
func compactSelect(c *ui.Context, label string, choice *string, options []string) {
	t := c.Theme()
	sel := ui.SelectBase(c, choice)
	trig := sel.Trigger.Label(label).Height(22).MaxWidth(130).Padding(0, 6).Gap(3).Radius(4).AlignItems(ui.Center).Border(1, t.Border)
	if trig.Hovered() || sel.Open() {
		trig.Background(t.SurfaceHover)
	}
	shown := *choice
	if shown == allNICs {
		shown = "全部"
	}
	trig.Children(func() {
		ui.Text(c, shown).Font("monospace").FontSize(12).TextColor(t.TextMuted).SingleLine().MinWidth(0).Shrink(1)
		ui.Icon(c, appIcons["chevron-down"]).FontSize(11).TextColor(t.TextMuted)
	})
	sel.Popup(func(panel ui.Element) {
		panel.Padding(4).Background(t.Surface).Border(1, t.Border).Radius(6).MinWidth(120).Shadow(0, 4, 12, 0, ui.RGBA(0, 0, 0, .18))
		// A host with many interfaces (containers' veth) lists them in a scroll rather than past the window.
		ui.Scroll(c).FillWidth().MaxHeight(260).Children(func() {
			for _, opt := range options {
				item := sel.Item(opt).Padding(4, 8).Radius(4)
				switch {
				case item.Highlighted():
					item.Background(t.Accent).TextColor(t.AccentText)
				case opt == *choice:
					item.Background(t.SurfaceHover)
				}
				item.Children(func() { ui.Text(c, opt).FontSize(12).SingleLine() })
			}
		})
	})
}

// netGraph draws the last samples' upload and download of one interface (all when suffix is empty), on a
// scale that keeps an idle link flat. Its top right corner names the scale's top edge, a round number
// above the recent peak, so it is not read as a third copy of the live figures below the graph.
func netGraph(c *ui.Context, h *monitor.History, suffix string) {
	t := c.Theme()
	pts := h.Points
	ceiling := 16.0 // KiB/s
	for _, pt := range pts {
		ceiling = max(ceiling, nanZero(pt.Value("rx"+suffix)), nanZero(pt.Value("tx"+suffix)))
	}
	// The peak stays at or under two thirds of the height, below the scale's label.
	scale := chart.NewLinear(0, ceiling*1.5).Nice(2)
	box := ui.Box(c).FillWidth().Height(44).Radius(4).Background(t.Background).Border(1, t.Border).Clip().Label("网络曲线")
	box.Children(func() {
		if len(pts) < 2 {
			ui.Column(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).Center().PassThrough().Children(func() {
				ui.Text(c, "正在采集…").FontSize(10).TextColor(t.TextMuted).SingleLine()
			})
			return
		}
		ui.Text(c, humanSize(int64(scale.Hi*1024))+"/s").Font("monospace").FontSize(9).TextColor(t.TextMuted).SingleLine().Absolute().Top(1).Right(4).Tooltip("曲线顶部对应的速率")
	})
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		if len(pts) < 2 {
			return
		}
		x, y := chart.NewTime(pts[0].At, pts[len(pts)-1].At), scale
		for _, line := range []struct {
			key   string
			color ui.Color
		}{{"rx" + suffix, metricColor(t, "down")}, {"tx" + suffix, metricColor(t, "up")}} {
			xs, ys := seriesXY(pts, line.key, x, y)
			p.StrokePath(chart.Line(ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}, xs, ys, chart.CurveLinear), 1.5, line.color)
		}
	})
}

func nanZero(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

// seriesXY is one series of the history as chart positions, with a gap where samples are far apart.
func seriesXY(pts []monitor.Point, key string, x chart.Time, y chart.Linear) (xs, ys []float32) {
	for j, point := range pts {
		if j > 0 && point.At.Sub(pts[j-1].At) > 10*time.Second {
			xs = append(xs, x.At(point.At.Add(-time.Nanosecond)))
			ys = append(ys, float32(math.NaN()))
		}
		xs = append(xs, x.At(point.At))
		ys = append(ys, y.At(point.Value(key)))
	}
	return xs, ys
}

// meterRow is a metric's name and value over its bar, amber from 70% and red from 90%. The text and the bar
// are colored by the whole number shown, so 69.6% and 70.1%, which both read "70%", are both amber.
func meterRow(c *ui.Context, name string, percent float64, detail string, color ui.Color) ui.Element {
	percent = math.RoundToEven(percent) // what %.0f prints
	return ui.Column(c.Key("meter-" + name)).FillWidth().Gap(3).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			muted(c, name).Grow(1)
			if detail != "" {
				ui.Text(c, detail).Font("monospace").FontSize(11).TextColor(c.Theme().TextMuted).SingleLine()
			}
			if detail != "—" {
				ui.Text(c, fmt.Sprintf("%.0f%%", percent)).Font("monospace").FontSize(12).Bold().SingleLine().Width(38).TextAlign(ui.End).TextColor(meterTextColor(c.Theme(), percent))
			}
		})
		ui.Meter(c, clampRatio(percent/100)*100, 0, 100, meterLevels(c.Theme(), color)).Label(name).FillWidth().Height(6).Radius(3)
	})
}

// monitorHistory is the 系统信息 tab's charts, under how many samples they draw and 缓存数据 when cached.
func (a *App) monitorHistory(c *ui.Context, host *hostMonitor, cached bool) {
	s := &a.monitor
	h := &host.history
	summary := "暂无历史数据"
	if len(h.Points) > 0 {
		summary = fmt.Sprintf("最近 %d 次采样", len(h.Points))
	}
	ui.Row(c).Gap(2 * Space).AlignItems(ui.Center).Children(func() {
		muted(c, summary)
		if cached {
			cachedChip(c)
		}
	})
	if len(h.Points) == 0 {
		return
	}
	interfaces, disks := []string{"全部网卡"}, []string{}
	knownNet, knownDisk := map[string]bool{}, map[string]bool{}
	for _, p := range h.Points {
		for key := range p.Values {
			if n, ok := strings.CutPrefix(key, "rx:"); ok && !knownNet[n] {
				knownNet[n] = true
				interfaces = append(interfaces, n)
			}
			if n, ok := strings.CutPrefix(key, "disk:"); ok && !knownDisk[n] {
				knownDisk[n] = true
				disks = append(disks, n)
			}
		}
	}
	sort.Strings(interfaces[1:])
	sort.Strings(disks)
	if s.historyInterface == "" || s.historyInterface != "全部网卡" && !knownNet[s.historyInterface] {
		s.historyInterface = "全部网卡"
	}
	if !knownDisk[s.historyDisk] && len(disks) > 0 {
		s.historyDisk = disks[0]
		if knownDisk["/"] {
			s.historyDisk = "/"
		}
	}
	suffix := ""
	if s.historyInterface != "全部网卡" {
		suffix = ":" + s.historyInterface
	}
	// Two columns of charts where they fit, one under the other where not; each chooses its own interface or disk.
	ui.Row(c).FillWidth().Wrap().Gap(12).AlignItems(ui.End).Children(func() {
		a.historyPlot(c, "CPU · %", h, []historySeries{{"cpu", "CPU", "cpu"}}, 100, nil)
		a.historyPlot(c, "内存 / 交换 · %", h, []historySeries{{"memory", "内存", "mem"}, {"swap", "交换", "swap"}}, 100, nil)
		a.historyPlot(c, "网络 · KiB/s", h, []historySeries{{"rx" + suffix, "↓ 接收", "down"}, {"tx" + suffix, "↑ 发送", "up"}}, 0, func() {
			if len(interfaces) > 1 {
				compactSelect(c, "历史网卡", &s.historyInterface, interfaces)
			}
		})
		if len(disks) > 0 {
			name := s.historyDisk // the mount, unless the choice beside it says which
			if len(disks) > 1 {
				name = "已用"
			}
			a.historyPlot(c, "磁盘占用 · %", h, []historySeries{{"disk:" + s.historyDisk, name, "disk"}}, 100, func() {
				if len(disks) > 1 {
					compactSelect(c, "历史磁盘", &s.historyDisk, disks)
				}
			})
		}
	})
}

// historySeries is one line of a history chart: its key in the history, its name, and its metricColor.
type historySeries struct{ Key, Name, Color string }

// historyPlot is one history chart: its title, the series' latest values, then trailing (a choice of what it
// shows; nil for none) over the lines. It takes half the width where two fit side by side, at least 260.
func (a *App) historyPlot(c *ui.Context, title string, h *monitor.History, series []historySeries, ceiling float64, trailing func()) {
	t := c.Theme()
	first, last := h.Points[0].At, h.Points[len(h.Points)-1].At
	if first.Equal(last) {
		last = last.Add(time.Second)
	}
	x := chart.NewTime(first, last)
	if ceiling == 0 {
		ceiling = 1
		for _, p := range h.Points {
			for _, s := range series {
				if v := p.Value(s.Key); !math.IsNaN(v) && v > ceiling {
					ceiling = v
				}
			}
		}
	}
	y := chart.NewLinear(0, ceiling).Nice(2)
	ui.Column(c.Key(title)).Grow(1).Basis(0).MinWidth(260).Gap(6).Children(func() {
		// The title and its choice, then the values at the right; too narrow for them all, the values wrap
		// under the title rather than cut it.
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).Bold().NoWrap().Shrink(0)
			if trailing != nil {
				trailing()
			}
			ui.Spacer(c).Grow(1)
			ui.Row(c).Gap(10).Shrink(0).Children(func() {
				for _, s := range series {
					latest := h.Points[len(h.Points)-1].Value(s.Key)
					value := "—"
					if !math.IsNaN(latest) {
						value = fmt.Sprintf("%.1f", latest)
					}
					ui.Text(c, s.Name+" "+value).Font("monospace").TextColor(metricColor(t, s.Color)).FontSize(12).NoWrap()
				}
			})
		})
		chart.Plot(c, chart.Axes{Left: y.Ticks(2), Bottom: x.Ticks(3), Label: func(_ chart.Side, tick chart.Tick) {
			ui.Text(c, tick.Label).NoWrap().FontSize(10).TextColor(t.TextMuted)
		}}, func(area ui.Element) {
			type line struct {
				xs, ys []float32
				color  ui.Color
			}
			var lines []line
			for _, s := range series {
				xs, ys := seriesXY(h.Points, s.Key, x, y)
				lines = append(lines, line{xs, ys, metricColor(t, s.Color)})
			}
			area.Draw(func(p *ui.Painter, r ui.Rect) {
				for _, tick := range y.Ticks(2) {
					p.Line(r.X, chart.Y(r, tick.At), r.X+r.W, chart.Y(r, tick.At), 1, t.Border)
				}
				for _, line := range lines {
					p.StrokePath(chart.Line(r, line.xs, line.ys, chart.CurveLinear), 2, line.color)
				}
			})
		}).Label(title).Height(88).FillWidth().Gap(6)
	})
}

func clampRatio(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return min(v, 1)
}
func memoryRatio(total, free uint64) float64 {
	if total == 0 || free > total {
		return 0
	}
	return float64(total-free) / float64(total)
}
func filteredProcesses(vs []monitor.Process, q string, order ui.SortOrder) []monitor.Process {
	q = strings.ToLower(strings.TrimSpace(q))
	out := []monitor.Process{}
	for _, v := range vs {
		if strings.Contains(strings.ToLower(fmt.Sprintf("%d %s %s", v.PID, v.User, v.Command)), q) {
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		cmp := 0
		switch order.Column {
		case "PID":
			cmp = a.PID - b.PID
		case "内存":
			cmp = compare(a.MemoryMB, b.MemoryMB)
		case "命令":
			cmp = strings.Compare(a.Command, b.Command)
		case "用户":
			cmp = strings.Compare(a.User, b.User)
		default:
			cmp = compare(a.CPU, b.CPU)
		}
		if cmp == 0 {
			return a.PID < b.PID
		}
		if order.Descending {
			return cmp > 0
		}
		return cmp < 0
	})
	return out
}
func compare(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// toolSearch is a tool tab's first line: its filter, and 缓存数据 when what it lists is old. The tab names
// the tool, so the view does not repeat it.
func toolSearch(c *ui.Context, cached bool, field func() ui.Element) {
	ui.Row(c).FillWidth().Padding(4, 8).Gap(8).AlignItems(ui.Center).Children(func() {
		field().Grow(1).MinWidth(0)
		if cached {
			cachedChip(c)
		}
	})
}

// procMemory is a process's resident memory, in megabytes or, from what would read 1024M, gigabytes.
func procMemory(mb float64) string {
	if mb >= 1023.5 {
		return fmt.Sprintf("%.1fG", mb/1024)
	}
	return fmt.Sprintf("%.0fM", mb)
}

func (a *App) processTable(c *ui.Context, id string, snap monitor.Snapshot, cached bool) {
	s := &a.monitor
	processes := snap.Processes
	toolSearch(c, cached, func() ui.Element {
		return ui.SearchField(c, &s.filter).Label("过滤进程").Placeholder("PID、用户或命令")
	})
	rows := filteredProcesses(processes, s.filter, s.processSort)
	s.processList.Sort = &s.processSort
	s.processList.Selected = &s.processRow
	s.processList.KeepOffset = true
	s.processList.Key = func(i int) any { return rows[i].PID }
	s.processList.Label = func(i int) string { return rows[i].Command }
	s.processList.CellMenu = func(m *ui.Menu, row, col int) {
		if row < 0 || row >= len(rows) {
			return
		}
		v := rows[row]
		if m.Item("详细信息").Chosen() {
			s.detail = v.PID
		}
		if m.Item("复制命令").Chosen() {
			a.P.CopyText(v.Command)
		}
		m.Submenu("发送信号", func(m *ui.Menu) {
			for _, sig := range []string{"TERM", "KILL", "STOP", "CONT"} {
				if m.Item(sig).Chosen() {
					a.later(func() {
						a.confirmDanger(fmt.Sprintf("向进程 %d 发送 %s", v.PID, sig), v.Command+"\n该信号可能终止或挂起此进程。", "发送 "+sig, func() { a.P.SignalProcess(id, v.PID, sig) })
					})
				}
			}
		})
	}
	cols := []ui.TableColumn{{Title: "PID", Width: 72, Sortable: true, Align: ui.End}, {Title: "用户", Width: 96, Sortable: true}, {Title: "CPU", Width: 68, Sortable: true, Align: ui.End}, {Title: "内存", Width: 72, Sortable: true, Align: ui.End}, {Title: "命令", Sortable: true}}
	table := ui.Table(c.Key("process-table"), &s.processList, cols, len(rows), func(row, col int) {
		v := rows[row]
		text := []string{strconv.Itoa(v.PID), v.User, fmt.Sprintf("%.1f%%", v.CPU), procMemory(v.MemoryMB), v.Command}[col]
		cell := ui.Text(c, text).SingleLine().FontSize(12)
		switch col {
		case 0, 2, 3: // numbers line up in monospace
			cell.Font("monospace")
		case 4:
			cell.Tooltip(v.Command)
		}
	}).Grow(1).FillWidth()
	if table.Submitted() && s.processRow >= 0 && s.processRow < len(rows) {
		s.detail = rows[s.processRow].PID
	}
	if s.detail != 0 {
		a.processDrawer(c, id, snap)
	}
	muted(c, fmt.Sprintf("%d / %d 个进程 · 双击查看详情，右键发送信号", len(rows), len(processes))).Padding(4, 10)
}

// connState is a connection's state as ss or netstat name it, in words; one it does not know stays as it is.
func connState(s string) string {
	switch strings.ReplaceAll(strings.ToUpper(s), "_", "-") {
	case "LISTEN", "UNCONN":
		return "监听"
	case "ESTAB", "ESTABLISHED":
		return "已建立"
	case "SYN-SENT":
		return "正在连接"
	case "SYN-RECV":
		return "正在接入"
	case "FIN-WAIT-1", "FIN-WAIT-2", "FIN-WAIT1", "FIN-WAIT2", "LAST-ACK", "CLOSING":
		return "正在关闭"
	case "CLOSE-WAIT":
		return "等待关闭"
	case "TIME-WAIT":
		return "等待回收"
	case "CLOSED":
		return "已关闭"
	}
	return s
}

// hiddenProcess is why a connection has no process: ss and netstat name only the login user's own.
const hiddenProcess = "仅 root 用户可查看其他用户的进程"

// processLabel is a connection's "PID name", or a dash when the server did not tell.
func processLabel(v monitor.Network) string {
	if v.PID == 0 {
		return "—"
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", v.PID, v.Process))
}

// endpoint is an address as ss writes it: [v6]:port, * for any address, and a listener's unknown peer as *.
func endpoint(ip string, port int) string {
	anyIP := ip == "" || ip == "*" || ip == "0.0.0.0" || ip == "::"
	if strings.Contains(ip, ":") {
		ip = "[" + ip + "]"
	}
	switch {
	case port == 0 && anyIP:
		return "*"
	case port == 0:
		return ip + ":*"
	case ip == "" || ip == "*":
		return fmt.Sprintf("*:%d", port)
	}
	return fmt.Sprintf("%s:%d", ip, port)
}

// sortedNetwork orders the connections by the column clicked: listeners first by 协议, addresses by IP then
// port, processes by name with the hidden ones last.
func sortedNetwork(rows []monitor.Network, order ui.SortOrder) {
	addr := func(ipA string, portA int, ipB string, portB int) int {
		if c := strings.Compare(ipA, ipB); c != 0 {
			return c
		}
		return portA - portB
	}
	slices.SortStableFunc(rows, func(a, b monitor.Network) int {
		cmp := 0
		switch order.Column {
		case "协议":
			listen := func(v monitor.Network) int {
				if v.Listener || connState(v.State) == "监听" {
					return 0
				}
				return 1
			}
			if cmp = listen(a) - listen(b); cmp == 0 {
				if cmp = strings.Compare(a.Protocol, b.Protocol); cmp == 0 {
					cmp = a.LocalPort - b.LocalPort
				}
			}
		case "本地":
			cmp = addr(a.LocalIP, a.LocalPort, b.LocalIP, b.LocalPort)
		case "远端":
			cmp = addr(a.RemoteIP, a.RemotePort, b.RemoteIP, b.RemotePort)
		case "进程":
			if (a.PID == 0) != (b.PID == 0) {
				if a.PID == 0 {
					return 1
				}
				return -1
			}
			cmp = strings.Compare(a.Process, b.Process)
		}
		if order.Descending {
			return -cmp
		}
		return cmp
	})
}

func (a *App) networkTable(c *ui.Context, sess *Session, network []monitor.Network, cached bool) {
	s := &a.monitor
	toolSearch(c, cached, func() ui.Element {
		return ui.SearchField(c, &s.netFilter).Label("过滤网络连接").Placeholder("端口、地址或进程")
	})
	var rows []monitor.Network
	q := strings.ToLower(strings.TrimSpace(s.netFilter))
	for _, v := range network {
		if strings.Contains(strings.ToLower(fmt.Sprintf("%s %s %s %s:%d %s:%d %s %s %d %s", v.Protocol, v.State, connState(v.State), v.LocalIP, v.LocalPort, v.RemoteIP, v.RemotePort, endpoint(v.LocalIP, v.LocalPort), endpoint(v.RemoteIP, v.RemotePort), v.PID, v.Process)), q) {
			rows = append(rows, v)
		}
	}
	sortedNetwork(rows, s.netSort)
	s.networkList.Sort = &s.netSort
	s.networkList.Selected = &s.networkRow
	s.networkList.Key = func(i int) any {
		v := rows[i]
		return fmt.Sprintf("%s|%s|%d|%s|%d|%d", v.Protocol, v.LocalIP, v.LocalPort, v.RemoteIP, v.RemotePort, v.PID)
	}
	s.networkList.CellMenu = func(m *ui.Menu, row, col int) {
		if row < 0 || row >= len(rows) {
			return
		}
		v := rows[row]
		if m.Item("复制本地地址").Chosen() {
			a.P.CopyText(endpoint(v.LocalIP, v.LocalPort))
		}
		if v.RemotePort != 0 && m.Item("复制远端地址").Chosen() {
			a.P.CopyText(endpoint(v.RemoteIP, v.RemotePort))
		}
		if sess != nil && v.PID != 0 && m.Item("在进程管理器中查看").Chosen() {
			a.later(func() {
				s.detail = v.PID
				a.openTool(toolProcess, sess)
			})
		}
	}
	cols := []ui.TableColumn{{Title: "协议", Width: 96, Sortable: true}, {Title: "本地", Sortable: true}, {Title: "远端", Sortable: true}, {Title: "进程", Width: 160, Sortable: true}}
	ui.Table(c.Key("network-table"), &s.networkList, cols, len(rows), func(row, col int) {
		v := rows[row]
		text := []string{v.Protocol + " " + connState(v.State), endpoint(v.LocalIP, v.LocalPort), endpoint(v.RemoteIP, v.RemotePort), processLabel(v)}[col]
		tip := fmt.Sprintf("%d 个连接 · %d 个对端", v.Connections, v.UniqueIPs)
		if col == 3 && v.PID == 0 {
			tip = hiddenProcess
		}
		cell := ui.Text(c, text).SingleLine().FontSize(12).Tooltip(tip)
		if col == 1 || col == 2 {
			cell.Font("monospace")
		}
	}).Grow(1).FillWidth()
	count := fmt.Sprintf("%d / %d 条 · 右键复制地址", len(rows), len(network))
	if slices.ContainsFunc(network, func(v monitor.Network) bool { return v.PID == 0 }) {
		count += " · 「—」表示其他用户的进程，查看需要 root 权限"
	}
	muted(c, count).Padding(4, 10)
}

// processDrawer details one process under the table; it follows the PID
// across samples and says so when the process is gone.
func (a *App) processDrawer(c *ui.Context, id string, snap monitor.Snapshot) {
	s := &a.monitor
	processes := snap.Processes
	t := c.Theme()
	i := slices.IndexFunc(processes, func(v monitor.Process) bool { return v.PID == s.detail })
	// The workbench can be low: the drawer scrolls rather than push its buttons out of the window.
	ui.Scroll(c).FillWidth().MaxHeight(260).Shrink(1).MinHeight(0).Background(t.Surface).BorderColor(t.Border).BorderWidth(1, 0, 0, 0).Children(func() {
		ui.Column(c).FillWidth().Padding(10).Gap(6).Label("进程详情").Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("进程 %d", s.detail)).Bold().Grow(1)
				if iconButton(c, "关闭详情", "close").Clicked() {
					s.detail = 0
				}
			})
			if i < 0 {
				muted(c, "进程已退出")
				return
			}
			v := processes[i]
			ui.Scroll(c).FillWidth().MaxHeight(72).Children(func() {
				ui.Text(c, v.Command).Font("monospace").FontSize(12).Wrap().Selectable().Label("命令行")
			})
			started := snap.At.Add(-time.Duration(v.Elapsed) * time.Second)
			for _, kv := range [][2]string{
				{"用户", v.User},
				{"启动时间", started.Format("2006-01-02 15:04:05") + "（已运行 " + uptime(time.Duration(v.Elapsed)*time.Second) + "）"},
				{"CPU / 内存", fmt.Sprintf("%.1f%% / %.0f MB（%.1f%%）", v.CPU, v.MemoryMB, v.MemoryPercent)},
				{"父进程 · 状态", fmt.Sprintf("%d · %s · nice %d", v.PPID, v.State, v.Nice)},
			} {
				ui.Row(c).FillWidth().Gap(8).Children(func() {
					ui.Text(c, kv[0]).FontSize(12).TextColor(t.TextMuted).Width(84)
					ui.Text(c, kv[1]).FontSize(12).SingleLine().Grow(1).MinWidth(0)
				})
			}
			ui.Row(c).Gap(8).Children(func() {
				if ui.Button(c, "复制命令行").Clicked() {
					a.P.CopyText(v.Command)
					a.toast("已复制命令行")
				}
				if ui.Button(c, "结束进程…").Clicked() {
					a.confirmDanger(fmt.Sprintf("向进程 %d 发送 TERM", v.PID), v.Command+"\nTERM 信号会结束此进程。", "发送 TERM", func() { a.P.SignalProcess(id, v.PID, "TERM") })
				}
			})
		})
	})
}
func uptime(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d 天", int(d.Hours()/24))
}
