package appui

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
	"nextshell.dev/v2/internal/appui/kit"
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
	// A failed sample counts against failSession; stopAfter in a row stop its sampling until a retry,
	// a reconnect (a new session) or a good sample.
	fails       int
	failSession string
	failErr     error
	nic         string         // the interface 网络 shows, in the left column and the 监控 tab; allNICs for all
	disks       []monitor.Disk // realDisks of snap
	columnDisks ui.ListState   // their list in the left column
	tabDisks    ui.ListState   // and in the 监控 tab
	// What its process and network tabs show: a filter, a choice or a PID of one host means nothing on another.
	filter, netFilter        string
	processList, networkList ui.ListState
	processRow, networkRow   int
	detail                   int // PID shown in the process drawer
}

type monitorState struct {
	hosts              map[string]*hostMonitor // by hostKey
	watching, detailed map[string]bool         // sessions sampled lightly, and with the full probe
	tools              []toolTab
	tool               string // key of the shown tool tab; "" while a terminal shows
	trace              traceState
	processSort        ui.SortOrder
	netSort            ui.SortOrder
}

const (
	allNICs     = "全部网卡"
	cachedAfter = 6 * time.Second // a sample older than this is shown as 缓存数据
	stopAfter   = 3               // failed samples in a row before a server is left alone
	pingKeep    = 54              // round trips kept: the bars that the left column is wide enough for
)

func (s *monitorState) init() {
	s.hosts = map[string]*hostMonitor{}
	s.watching, s.detailed = map[string]bool{}, map[string]bool{}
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

// rehome gives an unsaved host's data and tool tabs, which are its session's, to the one that reconnected it.
func (s *monitorState) rehome(old, next string) {
	if old == next {
		return
	}
	rekey(s.hosts, old, next)
	for i, t := range s.tools {
		if t.host == old {
			s.tools[i].host = next
			if s.tool == t.key() {
				s.tool = s.tools[i].key()
			}
		}
	}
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
	h = &hostMonitor{processRow: -1, networkRow: -1}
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
	h.snap, h.disks = snap, realDisks(snap.Disks)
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

// monitorOff turns the server's monitoring off for good.
func (a *App) monitorOff(s *Session) {
	a.setMonitor(s, false, "已关闭此主机的状态监控，可在主机设置中重新开启", "")
}

// monitorEnable turns the server's monitoring on for good, so later sessions of it are sampled too. A server
// given up on before is tried again.
func (a *App) monitorEnable(s *Session) {
	if a.setMonitor(s, true, "已开启此主机的状态监控", "已开启状态监控，仅本次会话有效") {
		if h := a.monitor.hosts[hostKey(s)]; h != nil {
			h.fails = 0
		}
	}
}

// setMonitor saves the switch with the session's host and says saved, or says unsaved for a session without
// a record. The open sessions' own copies follow only what was saved; it reports whether the switch changed.
func (a *App) setMonitor(s *Session, on bool, saved, unsaved string) bool {
	msg := unsaved
	if cc, ok := a.host(s.Connection.ID); ok && s.Connection.ID != "" {
		cc.Monitor = on
		if e := a.P.SaveConnection(cc, nil); e != nil {
			a.fail(e)
			return false
		}
		a.reload()
		msg = saved
	}
	s.Connection.Monitor = on
	for _, o := range a.Tabs {
		if hostKey(o) == hostKey(s) {
			o.Connection.Monitor = on
		}
	}
	a.report(nil, msg)
	return true
}

// monitorLocked says the host is in a space that may only be read, so its switch cannot be saved here.
func (a *App) monitorLocked(s *Session) bool {
	cc, ok := a.host(s.Connection.ID)
	return ok && a.readOnly(cc.ScopeID())
}

const monitorLockedText = "只有空间管理员可以开启"

func (a *App) monitorEnableButton(c *ui.Context, s *Session) {
	if ui.Button(c, "开启状态监控").Clicked() {
		a.later(func() { a.monitorEnable(s) })
	}
}

// monitorOffState fills a panel of a host whose monitoring is off, with the way to turn it on.
func (a *App) monitorOffState(c *ui.Context, s *Session) {
	if a.monitorLocked(s) {
		kit.EmptyState(c, "状态监控已关闭", monitorLockedText)
		return
	}
	kit.EmptyStateWith(c, "", "状态监控已关闭", "", func() { a.monitorEnableButton(c, s) })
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
		msg := ui.Text(c, "无法获取主机状态，"+why).FontSize(kit.FontSmall).Wrap()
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
			if kit.Ghost(c, "关闭状态监控", "").Tooltip("可在主机设置中重新开启").Clicked() {
				a.later(func() { a.monitorOff(s) })
			}
		})
	})
}

// cached says whether what the host shows is old: from another session, or not renewed for a while.
func (a *App) cached(s *Session, h *hostMonitor) bool {
	return h.session != s.ID || time.Since(h.snap.At) > cachedAfter
}

// watchMonitor samples the active connected SSH session while the left column or the 监控 tab shows it,
// and every host with a process or network tab open, with the full probe, until the tab closes.
func (a *App) watchMonitor() {
	s := &a.monitor
	light, full := map[string]bool{}, map[string]bool{}
	tab := !a.layout.benchHidden && a.layout.bench == benchMonitor
	if r := a.remote(); r != nil && a.sampling(r) && (!a.layout.leftHidden || tab) {
		light[r.ID] = true
	}
	for _, t := range s.tools {
		if r := a.toolSession(t); r != nil && a.sampling(r) {
			light[r.ID], full[r.ID] = true, true
		}
	}
	syncSet(s.detailed, full, a.P.WatchMonitorDetail)
	syncSet(s.watching, light, func(id string, on bool) {
		if on {
			a.P.RefreshMonitor(id)
		}
		a.P.WatchMonitor(id, on)
	})
}

// syncSet makes have equal want: set(id, false) for each id it drops, then set(id, true) for each it adds.
func syncSet(have, want map[string]bool, set func(id string, on bool)) {
	for id := range have {
		if !want[id] {
			set(id, false)
			delete(have, id)
		}
	}
	for id := range want {
		if !have[id] {
			set(id, true)
			have[id] = true
		}
	}
}

const (
	monitorWide = 720 // the least panel width for the four sections side by side
	monitorPair = 440 // and for two

	monitorHeadH = 22            // a section's name and value
	monitorSubH  = 16            // the line under them: Swap, the upload
	monitorEndsH = 14            // the ends of a chart's time
	monitorPlotH = 72            // a chart where the panel scrolls; it grows to fill a taller pane
	monitorGap   = 4             // between a section's lines
	monitorPadY  = 2 * kit.Space // above and below the panel's content
	monitorTopH  = 24            // the line of the system
)

// monitorPanel is the workbench's 监控 tab: the system on one line, then CPU, memory, network and disks side
// by side; two by two, or one under the other, where the panel is narrower.
func (a *App) monitorPanel(c *ui.Context) {
	sess := a.remote()
	if sess == nil {
		kit.EmptyState(c, "监控仅支持远程会话", "切换到远程会话的标签页")
		return
	}
	h := a.monitor.hosts[hostKey(sess)]
	switch {
	case !a.monitorOn(sess):
		a.monitorOffState(c, sess)
	case a.monitorStopped(sess):
		ui.Column(c).Fill().Padding(24).Center().Children(func() { a.monitorUnreadable(c, sess, true) })
	case h == nil || h.snap.At.IsZero():
		reading(c)
	default:
		scroll := ui.Scroll(c.Key("monitor")).Grow(1).FillWidth()
		// LayoutBounds is the previous frame's: the first one is laid out wide, and the next one right.
		pane := scroll.LayoutBounds()
		if pane.W <= 0 {
			c.Invalidate()
			pane.W = monitorWide
		}
		scroll.Children(func() {
			ui.Column(c).FillWidth().Padding(monitorPadY, 14).Gap(2 * kit.Space).Children(func() {
				a.monitorTop(c, sess, h)
				a.monitorSections(c, h, pane.W, pane.H-2*monitorPadY-monitorTopH-2*kit.Space)
			})
		})
	}
}

// monitorTop is what the server is and its load, with the ways to its processes and connections.
func (a *App) monitorTop(c *ui.Context, sess *Session, h *hostMonitor) {
	t := c.Theme()
	info := strings.ReplaceAll(h.snap.Info, "\n", " · ")
	load := loadAverages(h.snap.Load)
	if load != "" && !strings.Contains(info, load) {
		load = "负载 " + load
	} else {
		load = ""
	}
	ui.Row(c).FillWidth().Height(monitorTopH).Gap(3 * kit.Space).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			if info != "" {
				kit.Muted(c, info).SingleLine().MinWidth(0).Shrink(1).Tooltip(info)
			}
			if load != "" { // apart, so a long system name does not cut it
				if info != "" {
					kit.Muted(c, "·")
				}
				kit.Muted(c, load).SingleLine().Shrink(0)
			}
			if a.cached(sess, h) {
				kit.CachedChip(c)
			}
		})
		if a.P.Exited(sess.ID) {
			return
		}
		ui.Row(c).Shrink(0).Gap(kit.Space).Children(func() {
			for _, b := range []struct{ label, icon, tool string }{{"进程", "cpu", toolProcess}, {"网络连接", "proxies", toolNetwork}} {
				if kit.Ghost(c, b.label, b.icon).Height(monitorTopH).Padding(0, 8).FontSize(kit.FontSmall).TextColor(t.TextMuted).Clicked() {
					a.later(func() { a.openTool(b.tool, sess) })
				}
			}
		})
	})
}

// loadAverages is the three averages of /proc/loadavg, without the counts of processes after them.
func loadAverages(s string) string {
	f := strings.Fields(s)
	return strings.Join(f[:min(len(f), 3)], " ")
}

// monitorSections lays the four sections out in as many columns as width holds. Side by side, their charts
// take the height left, within reason; every section is as high as the others, so all charts line up.
func (a *App) monitorSections(c *ui.Context, h *hostMonitor, width, height float32) {
	m := h.snap
	columns := 4
	switch {
	case width < monitorPair:
		columns = 1
	case width < monitorWide:
		columns = 2
	}
	const around = monitorHeadH + monitorSubH + monitorEndsH + 3*monitorGap
	plot := float32(monitorPlotH)
	if columns == 4 {
		plot = min(max(height-around, 56), 180)
	}
	total := around + plot
	percent := func(v float64) string { return fmt.Sprintf("%.0f%%", v) }
	pts := h.history.Points
	sections := []func(){
		func() {
			cpu, shown := -1.0, "—"
			if m.HasDelta {
				cpu, shown = m.CPUPercent, percent(m.CPUPercent)
			}
			sectionHead(c, "CPU", nil, headFigure(c, shown, kit.MeterInk(c.Theme(), cpu)))
			sectionSub(c, "", nil)
			historyChart(c, "CPU 曲线", pts, plot, 100, percent, chartLine{"cpu", "", c.Theme().Accent})
		},
		func() {
			mem := memoryRatio(m.MemoryTotal, m.MemoryAvailable) * 100
			size := kit.FontBody
			if a.Prefs.MonitorUsage {
				size = kit.FontSmall // two sizes fit the narrowest section
			}
			sectionHead(c, "内存", nil, func() {
				a.usageFigure(c, "内存", mem, usage(m.MemoryTotal, m.MemoryAvailable), kit.MeterInk(c.Theme(), mem), size)
			})
			if m.SwapTotal > 0 {
				sectionSub(c, "Swap", func() {
					a.usageFigure(c, "Swap", memoryRatio(m.SwapTotal, m.SwapFree)*100, usage(m.SwapTotal, m.SwapFree), c.Theme().TextMuted, kit.FontSmall)
				})
			} else {
				sectionSub(c, "", nil)
			}
			historyChart(c, "内存曲线", pts, plot, 100, percent, chartLine{"swap", "Swap ", c.Theme().TextMuted.Alpha(.6)}, chartLine{"memory", "", c.Theme().Accent})
		},
		func() { networkSection(c, h, plot) },
		func() { a.diskSection(c, h, total) },
	}
	ui.Column(c).FillWidth().Gap(4 * kit.Space).Children(func() {
		for from := 0; from < len(sections); from += columns {
			ui.Row(c).FillWidth().Gap(6 * kit.Space).AlignItems(ui.Start).Children(func() {
				for i := from; i < from+columns; i++ {
					ui.Column(c.Key(i)).Grow(1).Basis(0).MinWidth(0).Height(total).Gap(monitorGap).Children(sections[i])
				}
			})
		}
	})
}

// sectionHead is a section's name, what is beside it, as a choice, and its figure at the right; nil for none.
func sectionHead(c *ui.Context, name string, beside, figure func()) {
	ui.Row(c).FillWidth().Height(monitorHeadH).Gap(6).AlignItems(ui.Center).Children(func() {
		kit.Muted(c, name).SingleLine().Shrink(0)
		ui.Row(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
			if beside != nil {
				beside()
			}
		})
		if figure != nil {
			figure()
		}
	})
}

func headFigure(c *ui.Context, value string, ink ui.Color) func() {
	return func() { kit.Figure(c, value, ink).FontSize(kit.FontBody).Shrink(0) }
}

// sectionSub is a quieter line of a section. Empty, it keeps its room, so the charts beside it line up.
func sectionSub(c *ui.Context, name string, figure func()) {
	ui.Row(c).FillWidth().Height(monitorSubH).Gap(6).AlignItems(ui.Center).Children(func() {
		if name != "" {
			kit.Muted(c, name).SingleLine().Shrink(0)
		}
		ui.Spacer(c).Grow(1)
		if figure != nil {
			figure()
		}
	})
}

// usage is what is used of total bytes, over the total.
func usage(total, free uint64) string {
	return humanSize(int64(total-min(free, total))) + " / " + humanSize(int64(total))
}

// diskUsage is a disk's used and total as df counts them, apart from what it keeps for root.
func diskUsage(d monitor.Disk) string {
	return humanSize(int64(d.UsedKB)*1024) + " / " + humanSize(int64(d.TotalKB)*1024)
}

// usageForms is a reading in percent and in real use: the one shown, as the MonitorUsage preference says, the
// other, and what a click on it does.
func (a *App) usageForms(percent float64, use string) (shown, other, action string) {
	pc := fmt.Sprintf("%.0f%%", percent)
	if a.Prefs.MonitorUsage {
		return use, pc, "显示百分比"
	}
	return pc, use, "显示用量"
}

// toggleUsage switches memory, swap and the disks between the two forms, everywhere, for good.
func (a *App) toggleUsage() {
	p := a.Prefs
	p.MonitorUsage = !p.MonitorUsage
	if e := a.P.SavePreferences(p); e != nil {
		a.fail(e)
		return
	}
	a.Prefs, a.settings.draft.MonitorUsage = p, p.MonitorUsage
}

// usageFigure is a section's figure that a click switches between the two forms; the other is its tooltip.
func (a *App) usageFigure(c *ui.Context, name string, percent float64, use string, ink ui.Color, size float32) {
	shown, other, action := a.usageForms(percent, use)
	if kit.FigureButton(c, name+"，"+action, other, shown, ink, size) {
		a.later(a.toggleUsage)
	}
}

// interfaces are what 网络 can show, allNICs first and then every interface in the history; nil when there is
// nothing to choose. A chosen one that is gone from the history falls back to all.
func (h *hostMonitor) interfaces() []string {
	known := map[string]bool{}
	for _, p := range h.history.Points {
		for key := range p.Values {
			if n, ok := strings.CutPrefix(key, "rx:"); ok {
				known[n] = true
			}
		}
	}
	if !known[h.nic] {
		h.nic = allNICs
	}
	if len(known) < 2 {
		return nil
	}
	return append([]string{allNICs}, slices.Sorted(maps.Keys(known))...)
}

// traffic is the present rate of the interface chosen, or of all, and what its keys in the history end in.
func (h *hostMonitor) traffic() (now monitor.InterfaceRate, suffix string) {
	if h.nic != allNICs {
		return h.snap.Interfaces[h.nic], ":" + h.nic
	}
	m := h.snap
	return monitor.InterfaceRate{RXPerSecond: m.RXPerSecond, TXPerSecond: m.TXPerSecond, HasDelta: m.HasNetworkDelta}, ""
}

// networkSection is the traffic of every interface, or of the one chosen.
func networkSection(c *ui.Context, h *hostMonitor, plot float32) {
	t := c.Theme()
	var choice func()
	if names := h.interfaces(); names != nil {
		choice = func() { kit.CompactSelect(c, "网卡", &h.nic, names, allNICs) }
	}
	now, suffix := h.traffic()
	down, up, downInk, upInk := "↓ —", "↑ —", t.TextMuted, t.TextMuted // then in the lines' colors
	if now.HasDelta {
		down, up = "↓ "+shortRate(now.RXPerSecond)+"/s", "↑ "+shortRate(now.TXPerSecond)+"/s"
		downInk, upInk = kit.AccentInk(t), kit.SecondTone(t)
	}
	sectionHead(c, "网络", choice, headFigure(c, down, downInk))
	sectionSub(c, "", func() { kit.Figure(c, up, upInk) })
	rate := func(v float64) string { return shortRate(v*1024) + "/s" }
	historyChart(c, "网络曲线", h.history.Points, plot, 0, rate, chartLine{"tx" + suffix, "↑ ", kit.SecondTone(t)}, chartLine{"rx" + suffix, "↓ ", t.Accent})
}

const (
	diskRowH    = 36 // a disk in the 监控 tab: its name over its bar, and the room between two
	diskRowPadY = 4
	diskRowPadX = 6 // what a figure's button reaches past it
)

// diskSection is every disk's use, in a list of its own no higher than the sections beside it, so a server of
// many mounts keeps the charts in view. How many there are shows once they do not all fit.
func (a *App) diskSection(c *ui.Context, h *hostMonitor, height float32) {
	disks, room := h.disks, height-monitorHeadH-monitorGap
	var count func()
	if full := float32(len(disks)) * diskRowH; full > room {
		count = func() { kit.Muted(c, strconv.Itoa(len(disks))).SingleLine() }
	} else {
		room = full
	}
	sectionHead(c, "磁盘", count, nil)
	ui.List(c, &h.tabDisks, len(disks), func(i int) {
		d := disks[i]
		shown, other, action := a.usageForms(d.UsedPercent, diskUsage(d))
		tip := fmt.Sprintf("%s\n%s\n%s，可用 %s", d.Mount, d.Device, diskUsage(d), humanSize(int64(d.AvailableKB)*1024))
		if a.Prefs.MonitorUsage {
			tip += "\n已用 " + other
		}
		ui.Box(c).FillWidth().Height(diskRowH).Padding(diskRowPadY, diskRowPadX).Tooltip(tip).Children(func() {
			if kit.FigureCover(c, d.Mount+"，"+action, tip, shown, kit.MeterInk(c.Theme(), d.UsedPercent), kit.FontSmall, diskRowPadY, diskRowPadX).Clicked() {
				a.later(a.toggleUsage)
			}
			ui.Box(c).FillWidth().IgnoreInput(true).Children(func() { kit.MeterFigures(c, d.Mount, shown, d.UsedPercent, nil) })
		})
	}).Label("磁盘列表").AlignSelf(ui.Stretch).Margin(0, -diskRowPadX).Height(room)
}

// realDisks is the disks of df's lines as the app lists them: the root first, then the fullest, by the whole
// percent shown, then by name. Mounts that are no disk to fill up are left out, and a disk mounted several
// times is listed once, at the root or its shortest path. With nothing else left, every mount with a size is.
func realDisks(all []monitor.Disk) []monitor.Disk {
	type source struct { // the size too: a name as /dev/fuse stands for several
		device string
		total  uint64
	}
	var sized, out []monitor.Disk
	at := map[source]int{} // in out
	for _, d := range all {
		if d.TotalKB == 0 {
			continue
		}
		sized = append(sized, d)
		if pseudoMount(d) {
			continue
		}
		k := source{d.Device, d.TotalKB}
		if i, seen := at[k]; !seen {
			at[k] = len(out)
			out = append(out, d)
		} else if len(d.Mount) < len(out[i].Mount) { // nothing is shorter than /
			out[i] = d
		}
	}
	if len(out) == 0 {
		out = sized
	}
	slices.SortStableFunc(out, func(x, y monitor.Disk) int {
		if x, y := x.Mount == "/", y.Mount == "/"; x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(math.RoundToEven(y.UsedPercent), math.RoundToEven(x.UsedPercent)), cmp.Compare(x.Mount, y.Mount))
	})
	return out
}

// pseudoMount says a mount is no disk of the server: memory, a snap's image, or a container's own mounts. The
// root always is one, whatever it is on, and so is a network share. Removable disks are under /run/media.
func pseudoMount(d monitor.Disk) bool {
	if d.Mount == "/" || strings.Contains(d.Device, ":/") || strings.HasPrefix(d.Device, "//") {
		return false
	}
	switch d.Device {
	case "tmpfs", "devtmpfs", "ramfs", "udev", "dev", "run", "shm", "none", "efivarfs", "overlay":
		return true
	}
	under := func(dirs ...string) bool {
		return slices.ContainsFunc(dirs, func(dir string) bool { return strings.HasPrefix(d.Mount, dir) })
	}
	return under("/snap/", "/var/lib/snapd/snap/") && strings.HasPrefix(d.Device, "/dev/loop") ||
		under("/var/lib/docker/", "/var/lib/containers/", "/run/") && !under("/run/media/")
}

func reading(c *ui.Context) { kit.Loading(c, "正在读取主机状态…") }

// monitorSidebar is the left column's readings, straight under the address: CPU, memory and swap as bars, and
// the network over its graph; the disks are at the column's bottom (sidebarDisks). The bars open the
// workbench's 监控 tab, which has the rest (the system, load, the history); the processes and connections are
// in the command palette and that tab. It returns the host whose readings it shows, nil when it shows none.
func (a *App) monitorSidebar(c *ui.Context, sess *Session) *hostMonitor {
	h := a.monitor.hosts[hostKey(sess)]
	has := h != nil && !h.snap.At.IsZero()
	cached := has && a.cached(sess, h)
	if has && !cached {
		c.After(time.Until(h.snap.At.Add(cachedAfter)) + 100*time.Millisecond) // flip to 缓存数据 if samples stop
	}
	if a.monitorBody(c, sess, h, has, cached) {
		return h
	}
	return nil
}

// sidebarNote is a sentence in the column where the readings would be, as far in as their text, with room
// before the 延迟 row under it.
func sidebarNote(c *ui.Context, body func()) {
	ui.Column(c).FillWidth().Padding(6, 4, 10, 4).Gap(6).Children(body)
}

// monitorBody is the readings, or a note of why there are none; it reports whether it is the readings.
func (a *App) monitorBody(c *ui.Context, sess *Session, h *hostMonitor, has, cached bool) bool {
	t := c.Theme()
	switch {
	case sess.Local:
		sidebarNote(c, func() { kit.Muted(c, "本地终端不支持状态监控") })
		return false
	case !a.monitorOn(sess):
		sidebarNote(c, func() {
			kit.Muted(c, "状态监控已关闭")
			if a.monitorLocked(sess) {
				kit.Muted(c, monitorLockedText)
				return
			}
			ui.Row(c).Children(func() { a.monitorEnableButton(c, sess) }) // the row keeps it to its own width
		})
		return false
	}
	// A disconnect is told by the session card just above; the figures stay, and turn 缓存数据 once old.
	if a.monitorStopped(sess) {
		sidebarNote(c, func() { a.monitorUnreadable(c, sess, false) })
		return false
	}
	if !has {
		sidebarNote(c, func() {
			if a.P.Exited(sess.ID) { // nothing was read: the column says why it is empty
				kit.Muted(c, "连接已断开") // why the monitor is empty: a sentence, not the status word
			} else {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c)
					kit.Muted(c, "正在读取主机状态…")
				})
			}
		})
		return false
	}
	m := h.snap
	var chip func()
	if cached {
		chip = func() { kit.CachedChip(c) }
	}
	cpu, cpuTip := -1.0, "正在计算"
	if m.HasDelta {
		cpu, cpuTip = m.CPUPercent, ""
	}
	if load := loadAverages(m.Load); load != "" {
		cpuTip = "负载 " + load
	}
	a.monitorRow(c, "CPU", cpuTip, nil, func() { kit.MeterLine(c, "CPU", cpu, chip) })
	a.usageRow(c, "内存", "", memoryRatio(m.MemoryTotal, m.MemoryAvailable)*100, usage(m.MemoryTotal, m.MemoryAvailable))
	if m.SwapTotal > 0 {
		a.usageRow(c, "Swap", "", memoryRatio(m.SwapTotal, m.SwapFree)*100, usage(m.SwapTotal, m.SwapFree))
	}
	ui.Box(c).Height(8) // the bars above, the graphs below
	a.networkRow(c, h)
	if len(m.Warnings) > 0 {
		ui.Text(c, "部分信息无法读取").FontSize(kit.FontCaption).TextColor(t.Warning).Padding(2, 4).Tooltip(strings.Join(m.Warnings, "\n"))
	}
	return true
}

// usageRow is a reading of memory or a disk. Its figure switches between the two forms; the rest of the row
// opens the 监控 tab. The tooltip is the form not shown, after about, when given.
func (a *App) usageRow(c *ui.Context, name, about string, percent float64, use string) {
	shown, tip, action := a.usageForms(percent, use)
	if about != "" {
		tip = about + "\n" + tip
	}
	a.monitorRow(c, name, tip, func(ui.Element) {
		if kit.FigureCover(c, name+"，"+action, tip, shown, kit.MeterInk(c.Theme(), percent), kit.FontSmall, sidebarRowY, sidebarRowX).Clicked() {
			a.later(a.toggleUsage)
		}
	}, func() { kit.MeterFigures(c, name, shown, percent, nil) })
}

// monitorRow is a row of the column that opens the workbench's 监控 tab.
func (a *App) monitorRow(c *ui.Context, name, tip string, over func(ui.Element), body func()) {
	if a.sidebarRow(c, name+"，查看监控", tip, over, body) {
		a.showBench(benchMonitor)
	}
}

const sidebarRowY, sidebarRowX = 9, 4 // a row's padding

// sidebarRow is a row of the column that is clicked as a whole, and reports a click. over, when given, gets
// the row's button, and adds what lies over it.
func (a *App) sidebarRow(c *ui.Context, label, tip string, over func(ui.Element), body func()) (clicked bool) {
	row := ui.Box(c).FillWidth()
	row.Children(func() {
		b := kit.RowCover(c, row, label, tip)
		clicked = b.Clicked()
		if over != nil {
			over(b)
		}
		ui.Column(c).FillWidth().Padding(sidebarRowY, sidebarRowX).IgnoreInput(true).Children(body)
	})
	return clicked
}

// barsRow is the content of a row with a graph: its name and figure over the bars.
func barsRow(c *ui.Context, name string, figure func(), label string, bars []kit.Bar, ceiling float64) {
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			kit.Muted(c, name).SingleLine().Grow(1).MinWidth(0)
			figure()
		})
		kit.Bars(c, label, bars, ceiling)
	})
}

// sidebarDiskH is a row of the column's disks: a bar's row, and the gap between the rows above.
const sidebarDiskH = 46

// sidebarDisks is the group at the column's bottom edge: every disk of the server, by its mount. It is at most
// about five rows high, fewer in a low column, and scrolls beyond that, which the half row and the count tell.
func (a *App) sidebarDisks(c *ui.Context, h *hostMonitor, column float32) {
	disks := h.disks
	if len(disks) == 0 {
		return
	}
	row := func(name string, d monitor.Disk) {
		ui.Box(c).FillWidth().Height(sidebarDiskH).Padding(0, 8).Children(func() {
			a.usageRow(c, name, d.Mount, d.UsedPercent, diskUsage(d))
		})
	}
	ui.Column(c).FillWidth().Shrink(0).Padding(6, 0, 8, 0).BorderColor(c.Theme().Border).BorderWidth(1, 0, 0, 0).Children(func() {
		if len(disks) == 1 {
			row("磁盘", disks[0])
			return
		}
		rows := float32(5.5)
		if column > 0 {
			rows = min(rows, max(float32(int(column*.25/sidebarDiskH)), 1)+.5)
		}
		head := "磁盘"
		if n := float32(len(disks)); n > rows {
			head += "  " + strconv.Itoa(len(disks))
		} else {
			rows = n
		}
		kit.Muted(c, head).FontSize(kit.FontCaption).Padding(6, 12, 2, 12)
		ui.List(c, &h.columnDisks, len(disks), func(i int) { row(disks[i].Mount, disks[i]) }).Label("磁盘列表").FillWidth().Height(rows * sidebarDiskH)
	})
}

// networkRow is the upload and download of every interface, or of the one chosen, over a bar per
// sample with the upload on the download. It opens a menu of the interfaces, or the 监控
// tab where there is nothing to choose.
func (a *App) networkRow(c *ui.Context, h *hostMonitor) {
	names := h.interfaces()
	now, suffix := h.traffic()
	t := c.Theme()
	bars, peak := trafficBars(t, h.history.Points, suffix)
	name, tip := "网络", "" // the figures are on the row
	if h.nic != allNICs {
		name += " " + h.nic
	}
	if len(bars) > 0 {
		tip = "峰值 " + shortRate(peak*1024) + "/s"
	}
	figure := func() {
		if !now.HasDelta {
			kit.Figure(c, "—", t.TextMuted).Shrink(0)
			return
		}
		ui.RichText(c, // in the bars' colors, as their legend
			ui.Span{Text: "↑" + shortRate(now.TXPerSecond), Color: kit.SecondTone(t)},
			ui.Span{Text: " ↓" + shortRate(now.RXPerSecond), Color: kit.AccentInk(t)},
		).Font("monospace").FontSize(kit.FontSmall).SingleLine().Shrink(0)
	}
	body := func() { barsRow(c, name, figure, "网络柱状图", bars, max(peak, idleRate)) }
	if names == nil {
		a.monitorRow(c, "网络", tip, nil, body)
		return
	}
	a.sidebarRow(c, "网络，选择网卡", tip, func(b ui.Element) {
		b.PopoverMenuButton(func(m *ui.Menu) {
			for _, n := range names {
				if m.Item(n).Checked(n == h.nic).Chosen() {
					h.nic = n
				}
			}
		})
	}, body)
}

const (
	idleRate  = 16.0             // KiB/s a network graph reaches at least, so a quiet link stays low and flat
	sampleGap = 10 * time.Second // samples further apart than this have a pause between them
)

// trafficBars is a bar per sample, upload on download, in KiB/s, since the last pause in sampling, which bars
// side by side could not show, and the peak of the two together. suffix is that of traffic.
func trafficBars(t *ui.Theme, all []monitor.Point, suffix string) (bars []kit.Bar, peak float64) {
	for i, p := range all {
		if i > 0 && p.At.Sub(all[i-1].At) > sampleGap {
			bars, peak = nil, 0
		}
		if down, up := p.Value("rx"+suffix), p.Value("tx"+suffix); !math.IsNaN(down + up) {
			bars = append(bars, kit.Bar{Value: down, Top: up, Color: t.Accent})
			peak = max(peak, down+up)
		}
	}
	return bars, peak
}

// shortRate is a rate per second in the fewest characters: 512B, 7.4K, 214K, 1.2M.
func shortRate(v float64) string {
	units := []string{"B", "K", "M", "G", "T"}
	i := 0
	for v >= 1000 && i < len(units)-1 { // 1000, not 1024: "1012K" would read wider than "1.0M"
		v /= 1024
		i++
	}
	if i > 0 && v < 9.95 {
		return fmt.Sprintf("%.1f%s", v, units[i])
	}
	return fmt.Sprintf("%.0f%s", v, units[i])
}

// seriesXY is one series of the history as chart positions, with a gap where samples are far apart.
func seriesXY(pts []monitor.Point, key string, x chart.Time, y chart.Linear) (xs, ys []float32) {
	for j, point := range pts {
		if j > 0 && point.At.Sub(pts[j-1].At) > sampleGap {
			xs = append(xs, x.At(point.At.Add(-time.Nanosecond)))
			ys = append(ys, float32(math.NaN()))
		}
		xs = append(xs, x.At(point.At))
		ys = append(ys, y.At(point.Value(key)))
	}
	return xs, ys
}

// chartLine is one line of a history chart: its key in the history, what its peak is told with, and its
// color.
type chartLine struct {
	key, mark string
	color     ui.Color
}

// historyChart draws lines over a baseline and the time they span, up to ceiling, or their own peak for 0.
// Its tooltip tells the peaks, as there is no scale to read them from.
func historyChart(c *ui.Context, label string, pts []monitor.Point, height float32, ceiling float64, unit func(float64) string, lines ...chartLine) {
	t := c.Theme()
	top, tip := max(ceiling, idleRate), "峰值"
	for _, line := range slices.Backward(lines) { // the first one named is the one drawn on top
		peak := -1.0
		for _, p := range pts {
			if v := p.Value(line.key); v > peak { // never for NaN
				peak = v
			}
		}
		if peak >= 0 {
			tip += " " + line.mark + unit(peak)
		}
		if ceiling == 0 {
			top = max(top, peak)
		}
	}
	plot := ui.Box(c).FillWidth().Height(height).Label(label)
	if tip != "峰值" {
		plot.Tooltip(tip)
	}
	plot.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Line(r.X, r.Y+r.H-.5, r.X+r.W, r.Y+r.H-.5, 1, t.Border)
		if len(pts) < 2 {
			return
		}
		x, y := chart.NewTime(pts[0].At, pts[len(pts)-1].At), chart.NewLinear(0, top)
		in := ui.Rect{X: r.X, Y: r.Y + 1, W: r.W, H: r.H - 3} // the strokes clear of the top and the baseline
		for _, line := range lines {
			xs, ys := seriesXY(pts, line.key, x, y)
			p.StrokePath(chart.Line(in, xs, ys, chart.CurveLinear), 1.5, line.color)
		}
	})
	from, to := "", ""
	if len(pts) > 0 {
		from, to = agoLabel(time.Since(pts[0].At)), agoLabel(time.Since(pts[len(pts)-1].At))
	}
	if from == to {
		from = ""
	}
	ui.Row(c).FillWidth().Height(monitorEndsH).AlignItems(ui.Center).Children(func() {
		ui.Text(c, from).FontSize(kit.FontMicro).TextColor(t.TextMuted).SingleLine()
		ui.Spacer(c).Grow(1)
		ui.Text(c, to).FontSize(kit.FontMicro).TextColor(t.TextMuted).SingleLine()
	})
}

// agoLabel is how long ago a chart's end was sampled; 现在 for as long as a sample is not old.
func agoLabel(d time.Duration) string {
	switch {
	case d <= cachedAfter:
		return "现在"
	case d < time.Minute:
		return fmt.Sprintf("%d 秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时前", int(d.Hours()))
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
		r := 0
		switch order.Column {
		case "PID":
			r = a.PID - b.PID
		case "内存":
			r = cmp.Compare(a.MemoryMB, b.MemoryMB)
		case "命令":
			r = strings.Compare(a.Command, b.Command)
		case "用户":
			r = strings.Compare(a.User, b.User)
		default:
			r = cmp.Compare(a.CPU, b.CPU)
		}
		if r == 0 {
			return a.PID < b.PID
		}
		if order.Descending {
			return r > 0
		}
		return r < 0
	})
	return out
}

// toolSearch is a tool tab's first line: its filter, and 缓存数据 when what it lists is old. The tab names
// the tool, so the view does not repeat it.
func toolSearch(c *ui.Context, cached bool, field func() ui.Element) {
	kit.PanelToolbar(c).Children(func() {
		field().Grow(1).MinWidth(0)
		if cached {
			kit.CachedChip(c)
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

// processTable lists the processes of h, called host, through its session id.
func (a *App) processTable(c *ui.Context, id, host string, h *hostMonitor, cached bool) {
	s := &a.monitor
	processes := h.full.Processes
	if len(processes) == 0 && slices.ContainsFunc(h.full.Warnings, func(w string) bool { return strings.HasPrefix(w, monitor.NoProcesses) }) {
		kit.EmptyState(c, monitor.NoProcesses, "服务器没有完整版的 ps 命令（procps）") // BusyBox's lacks the options the probe uses
		return
	}
	toolSearch(c, cached, func() ui.Element {
		return kit.SearchKeys(c, ui.SearchField(c, &h.filter).Label("搜索进程").Placeholder("搜索 PID / 用户 / 命令"))
	})
	rows := filteredProcesses(processes, h.filter, s.processSort)
	h.processList.Sort = &s.processSort
	h.processList.Selected = &h.processRow
	h.processList.KeepOffset = true
	h.processList.Key = func(i int) any { return rows[i].PID }
	h.processList.Label = func(i int) string { return rows[i].Command }
	h.processList.CellMenu = func(m *ui.Menu, row, col int) {
		if row < 0 || row >= len(rows) {
			return
		}
		v := rows[row]
		if m.Item("详细信息").Chosen() {
			h.detail = v.PID
		}
		if m.Item("复制命令行").Chosen() {
			a.copy(v.Command, "命令行")
		}
		m.Submenu("发送信号", func(m *ui.Menu) {
			for _, sig := range []string{"TERM", "KILL", "STOP", "CONT"} {
				if m.Item(sig).Chosen() {
					a.later(func() {
						a.confirmDanger(fmt.Sprintf("向 %s 的进程 %d 发送 %s？", host, v.PID, sig), v.Command+"\n该信号可能终止或挂起此进程。", "发送 "+sig, func() { a.P.SignalProcess(id, v.PID, sig) })
					})
				}
			}
		})
	}
	cols := []ui.TableColumn{{Title: "PID", Width: 72, Sortable: true, Align: ui.End}, {Title: "用户", Width: 96, Sortable: true}, {Title: "CPU", Width: 68, Sortable: true, Align: ui.End}, {Title: "内存", Width: 72, Sortable: true, Align: ui.End}, {Title: "命令", Sortable: true}}
	table := ui.Table(c.Key("process-table"), &h.processList, cols, len(rows), func(row, col int) {
		v := rows[row]
		text := []string{strconv.Itoa(v.PID), v.User, fmt.Sprintf("%.1f%%", v.CPU), procMemory(v.MemoryMB), v.Command}[col]
		cell := ui.Text(c, text).SingleLine().FontSize(kit.FontSmall)
		switch col {
		case 0, 2, 3: // numbers line up in monospace
			cell.Font("monospace")
		case 4:
			cell.Tooltip(v.Command)
		}
	}).Grow(1).FillWidth()
	if table.Submitted() && h.processRow >= 0 && h.processRow < len(rows) {
		h.detail = rows[h.processRow].PID
	}
	if h.detail != 0 {
		a.processDrawer(c, id, host, h)
	}
	kit.Muted(c, fmt.Sprintf("%d / %d 个进程", len(rows), len(processes))).Padding(4, 10)
}

// connState is a connection's state as ss or netstat name it, in words; one it does not know stays as it is.
func connState(s string) string {
	switch strings.ReplaceAll(strings.ToUpper(s), "_", "-") {
	case "LISTEN", "UNCONN":
		return "监听"
	case "ESTAB", "ESTABLISHED":
		return "已建立"
	case "SYN-SENT":
		return "连接中"
	case "SYN-RECV":
		return "接入中"
	case "FIN-WAIT-1", "FIN-WAIT-2", "FIN-WAIT1", "FIN-WAIT2", "LAST-ACK", "CLOSING":
		return "关闭中"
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
		r := 0
		switch order.Column {
		case "协议":
			listen := func(v monitor.Network) bool { return v.Listener || connState(v.State) == "监听" }
			if r = btoi(listen(b)) - btoi(listen(a)); r == 0 {
				if r = strings.Compare(a.Protocol, b.Protocol); r == 0 {
					r = a.LocalPort - b.LocalPort
				}
			}
		case "本地":
			r = addr(a.LocalIP, a.LocalPort, b.LocalIP, b.LocalPort)
		case "远端":
			r = addr(a.RemoteIP, a.RemotePort, b.RemoteIP, b.RemotePort)
		case "进程":
			// The hidden processes stay last in either direction, so this returns before the flip.
			if d := btoi(a.PID == 0) - btoi(b.PID == 0); d != 0 {
				return d
			}
			r = strings.Compare(a.Process, b.Process)
		}
		if order.Descending {
			return -r
		}
		return r
	})
}

func (a *App) networkTable(c *ui.Context, sess *Session, h *hostMonitor, cached bool) {
	s := &a.monitor
	network := h.full.Network
	toolSearch(c, cached, func() ui.Element {
		return kit.SearchKeys(c, ui.SearchField(c, &h.netFilter).Label("搜索网络连接").Placeholder("搜索端口 / 地址 / 进程"))
	})
	var rows []monitor.Network
	q := strings.ToLower(strings.TrimSpace(h.netFilter))
	for _, v := range network {
		if strings.Contains(strings.ToLower(fmt.Sprintf("%s %s %s %s:%d %s:%d %s %s %d %s", v.Protocol, v.State, connState(v.State), v.LocalIP, v.LocalPort, v.RemoteIP, v.RemotePort, endpoint(v.LocalIP, v.LocalPort), endpoint(v.RemoteIP, v.RemotePort), v.PID, v.Process)), q) {
			rows = append(rows, v)
		}
	}
	sortedNetwork(rows, s.netSort)
	h.networkList.Sort = &s.netSort
	h.networkList.Selected = &h.networkRow
	h.networkList.Key = func(i int) any {
		v := rows[i]
		return fmt.Sprintf("%s|%s|%d|%s|%d|%d", v.Protocol, v.LocalIP, v.LocalPort, v.RemoteIP, v.RemotePort, v.PID)
	}
	h.networkList.CellMenu = func(m *ui.Menu, row, col int) {
		if row < 0 || row >= len(rows) {
			return
		}
		v := rows[row]
		if m.Item("复制本地地址").Chosen() {
			a.copy(endpoint(v.LocalIP, v.LocalPort), "本地地址")
		}
		if v.RemotePort != 0 && m.Item("复制远端地址").Chosen() {
			a.copy(endpoint(v.RemoteIP, v.RemotePort), "远端地址")
		}
		if sess != nil && v.PID != 0 && m.Item("在进程管理器中查看").Chosen() {
			a.later(func() {
				h.detail = v.PID
				a.openTool(toolProcess, sess)
			})
		}
	}
	cols := []ui.TableColumn{{Title: "协议", Width: 96, Sortable: true}, {Title: "本地", Sortable: true}, {Title: "远端", Sortable: true}, {Title: "进程", Width: 160, Sortable: true}}
	ui.Table(c.Key("network-table"), &h.networkList, cols, len(rows), func(row, col int) {
		v := rows[row]
		text := []string{v.Protocol + " " + connState(v.State), endpoint(v.LocalIP, v.LocalPort), endpoint(v.RemoteIP, v.RemotePort), processLabel(v)}[col]
		tip := fmt.Sprintf("%d 个连接 · %d 个对端", v.Connections, v.UniqueIPs)
		if col == 3 && v.PID == 0 {
			tip = hiddenProcess
		}
		cell := ui.Text(c, text).SingleLine().FontSize(kit.FontSmall).Tooltip(tip)
		if col == 1 || col == 2 {
			cell.Font("monospace")
		}
	}).Grow(1).FillWidth()
	count := fmt.Sprintf("%d / %d 条", len(rows), len(network))
	if slices.ContainsFunc(network, func(v monitor.Network) bool { return v.PID == 0 }) {
		count += " · 「—」表示其他用户的进程，查看需要 root 权限"
	}
	kit.Muted(c, count).Padding(4, 10)
}

// processDrawer details one process under the table; it follows the PID
// across samples and says so when the process is gone.
func (a *App) processDrawer(c *ui.Context, id, host string, h *hostMonitor) {
	processes := h.full.Processes
	t := c.Theme()
	i := slices.IndexFunc(processes, func(v monitor.Process) bool { return v.PID == h.detail })
	// The workbench can be low: the drawer scrolls rather than push its buttons out of the window.
	// Its header is a panel header like any other, above the hairline of the table's end.
	ui.Column(c).FillWidth().Shrink(1).MinHeight(0).Background(t.Surface).BorderColor(t.Border).BorderWidth(1, 0, 0, 0).Label("进程详情").Children(func() {
		kit.PanelHeader(c, ui.Color{}).Children(func() {
			kit.PanelTitle(c, fmt.Sprintf("进程 %d", h.detail)).Grow(1)
			if kit.IconButton(c, "关闭详情", "close").Clicked() {
				h.detail = 0
			}
		})
		ui.Scroll(c).FillWidth().MaxHeight(224).Shrink(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Padding(10, 12).Gap(6).Children(func() {
				if i < 0 {
					kit.Muted(c, "进程已退出")
					return
				}
				v := processes[i]
				ui.Scroll(c).FillWidth().MaxHeight(72).Children(func() {
					ui.Text(c, v.Command).Font("monospace").FontSize(kit.FontSmall).Wrap().Selectable().Label("命令行")
				})
				started := h.full.At.Add(-time.Duration(v.Elapsed) * time.Second)
				for _, kv := range [][2]string{
					{"用户", v.User},
					{"启动时间", started.Format("2006-01-02 15:04:05") + "（已运行 " + uptime(time.Duration(v.Elapsed)*time.Second) + "）"},
					{"CPU / 内存", fmt.Sprintf("%.1f%% / %.0f MB（%.1f%%）", v.CPU, v.MemoryMB, v.MemoryPercent)},
					{"父进程 · 状态", fmt.Sprintf("%d · %s · nice %d", v.PPID, v.State, v.Nice)},
				} {
					ui.Row(c).FillWidth().Gap(8).Children(func() {
						ui.Text(c, kv[0]).FontSize(kit.FontSmall).TextColor(t.TextMuted).Width(84)
						ui.Text(c, kv[1]).FontSize(kit.FontSmall).SingleLine().Grow(1).MinWidth(0)
					})
				}
				ui.Row(c).Gap(8).Children(func() {
					if ui.Button(c, "复制命令行").Clicked() {
						a.copy(v.Command, "命令行")
					}
					if kit.DangerSecondary(c, "结束进程…").Clicked() {
						a.confirmDanger(fmt.Sprintf("向 %s 的进程 %d 发送 TERM？", host, v.PID), v.Command+"\nTERM 信号会结束此进程。", "发送 TERM", func() { a.P.SignalProcess(id, v.PID, "TERM") })
					}
				})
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
