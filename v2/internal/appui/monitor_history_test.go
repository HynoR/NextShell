package appui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/monitor"
)

func TestHistoryNativeChartRenderingAndSessionIsolation(t *testing.T) {
	a := &App{}
	a.monitor.init()
	base := time.Unix(1700000000, 0)
	for i := range 6 {
		a.monitor.record("one", monitor.Snapshot{At: base.Add(time.Duration(i) * 2 * time.Second), HasDelta: i > 0, HasNetworkDelta: i > 0, CPUPercent: float64(10 + i), MemoryTotal: 1024, MemoryAvailable: 512, RXPerSecond: float64(512 * i), TXPerSecond: float64(1024 * i), Interfaces: map[string]monitor.InterfaceRate{"eth0": {HasDelta: i > 0, RXPerSecond: float64(512 * i)}}, Disks: []monitor.Disk{{Mount: "/", TotalKB: 100, UsedPercent: 50}}})
	}
	a.monitor.record("two", monitor.Snapshot{At: base, MemoryTotal: 100, MemoryAvailable: 80})
	if len(a.monitor.hosts["one"].history.Points) != 6 || a.monitor.hosts["two"].history.Points[0].Value("memory") != 20 {
		t.Fatal("mixed session histories")
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.monitorHistory(c, a.monitor.hosts["one"], false) })
	}, 1100, 1000)
	tt.Frame()
	// The network series read with the left column's arrows, as they are drawn in its colors.
	if !tt.HasText("CPU · %") || !tt.HasText("磁盘占用 · %") || !tt.HasText("↓ 接收 2.5") || !tt.HasText("↑ 发送 5.0") {
		t.Fatal(tt.Texts())
	}
	if len(tt.Image().Pix) == 0 {
		t.Fatal("no image")
	}
	// The network chart chooses its interface in its own header; one disk needs no choice.
	if e := tt.Click("历史网卡"); e != nil {
		t.Fatal(e)
	}
	if e := tt.Click("eth0"); e != nil {
		t.Fatal(e)
	}
	if a.monitor.historyInterface != "eth0" || !tt.HasText("↑ 发送 0.0") || tt.HasText("历史磁盘") || tt.HasText("缓存数据") {
		t.Fatal(a.monitor.historyInterface, tt.Texts())
	}
	cached := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.monitorHistory(c, a.monitor.hosts["one"], true) })
	}, 1100, 1000)
	cached.Frame()
	if !cached.HasText("最近 6 次采样") || !cached.HasText("缓存数据") {
		t.Fatal(cached.Texts())
	}
}
func TestMonitorHistorySessionRetentionBound(t *testing.T) {
	a := &App{}
	a.monitor.init()
	for i := range 50 {
		a.monitor.record(time.Unix(int64(i), 0).String(), monitor.Snapshot{At: time.Unix(int64(i), 0)})
	}
	if len(a.monitor.hosts) != 32 {
		t.Fatal(len(a.monitor.hosts))
	}
}

// The PING card's graph keeps the last pingKeep round trips per host, the unanswered ones (0) too, and none
// from a sample older than the last.
func TestMonitorPingsKeepLastRoundTrips(t *testing.T) {
	a := &App{}
	a.monitor.init()
	base := time.Unix(1700000000, 0)
	for i := range pingKeep + 10 {
		latency := time.Duration(10+i) * time.Millisecond
		if i%7 == 6 {
			latency = 0
		}
		a.monitor.handle(a, Event{Monitor: &MonitorResult{Session: "one", Snapshot: monitor.Snapshot{At: base.Add(time.Duration(i) * 2 * time.Second)}, Latency: latency}})
	}
	h := a.monitor.hosts["one"]
	if len(h.pings) != pingKeep || h.pings[0] != 20*time.Millisecond || h.pings[len(h.pings)-1] != 0 {
		t.Fatal(len(h.pings), h.pings[0], h.pings[len(h.pings)-1])
	}
	a.monitor.handle(a, Event{Monitor: &MonitorResult{Session: "one", Snapshot: monitor.Snapshot{At: base}, Latency: time.Millisecond}})
	if len(h.pings) != pingKeep || h.pings[len(h.pings)-1] != 0 {
		t.Fatal("a stale sample was kept", h.pings[len(h.pings)-1])
	}
}

// A host with many interfaces lists them in a popup that scrolls, so the last one can still be chosen.
func TestCompactSelectScrollsManyOptions(t *testing.T) {
	opts := []string{allNICs}
	for i := range 40 {
		opts = append(opts, fmt.Sprintf("veth%02d", i))
	}
	v := allNICs
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(20).Children(func() { kit.CompactSelect(c, "网卡", &v, opts, allNICs) })
	}, 400, 500)
	tt.Frame()
	if e := tt.Click("网卡"); e != nil {
		t.Fatal(e)
	}
	tt.Scroll(60, 150, 0, 2000)
	if e := tt.Click("veth39"); e != nil {
		t.Fatal(e)
	}
	if v != "veth39" {
		t.Fatal(v)
	}
}
