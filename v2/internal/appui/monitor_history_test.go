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
		ui.Column(c).Fill().Children(func() { a.monitorSections(c, a.monitor.hosts["one"], 1100, 200) })
	}, 1100, 1000)
	tt.Frame()
	// The latest rates, with the left column's arrows.
	if !tt.HasText("↓ 2.5K/s") || !tt.HasText("↑ 5.0K/s") {
		t.Fatal(tt.Texts())
	}
	if len(tt.Image().Pix) == 0 {
		t.Fatal("no image")
	}
	// One interface needs no choice.
	if tt.HasText("网卡") {
		t.Fatal(tt.Texts())
	}
}

// The left column's network line is upload and download together, since the last pause in sampling only.
func TestTrafficLineSumsAndStartsAfterTheLastGap(t *testing.T) {
	base := time.Unix(1700000000, 0)
	at := func(s int, rx, tx float64) monitor.Point {
		return monitor.Point{At: base.Add(time.Duration(s) * time.Second), Values: map[string]float64{"rx": rx, "tx": tx}}
	}
	pts, peak := trafficLine([]monitor.Point{at(0, 900, 900), at(2, 1, 1), {At: base.Add(60 * time.Second)}, at(62, 10, 300), at(64, 20, 5)})
	if len(pts) != 2 || pts[0].Value != 310 || pts[1].Value != 25 || peak != 310 {
		t.Fatal(pts, peak)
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
