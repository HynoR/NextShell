package appui

import (
	"fmt"
	"slices"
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

// The left column's network bars are upload on download, since the last pause in sampling only.
func TestTrafficBarsStackAndStartAfterTheLastGap(t *testing.T) {
	base := time.Unix(1700000000, 0)
	at := func(s int, rx, tx float64) monitor.Point {
		return monitor.Point{At: base.Add(time.Duration(s) * time.Second), Values: map[string]float64{"rx": rx, "tx": tx}}
	}
	bars, peak := trafficBars(ui.LightTheme(), []monitor.Point{at(0, 900, 900), at(2, 1, 1), {At: base.Add(60 * time.Second)}, at(62, 10, 300), at(64, 20, 5)}, "")
	if len(bars) != 2 || bars[0].Value != 10 || bars[0].Top != 300 || bars[1].Value != 20 || bars[1].Top != 5 || peak != 310 {
		t.Fatal(bars, peak)
	}
}

// The latency graph reaches 50 ms at least and its slowest answer, unless that one stands far out.
func TestPingBars(t *testing.T) {
	th := kit.DesignTheme(ui.LightTheme(), "浅色", "", false)
	ms := func(vs ...int) (out []time.Duration) {
		for _, v := range vs {
			out = append(out, time.Duration(v)*time.Millisecond)
		}
		return out
	}
	for name, v := range map[string]struct {
		pings []time.Duration
		want  float64
	}{
		"none":        {nil, 50},
		"all lost":    {ms(0, 0), 50},
		"quick":       {ms(18, 20, 19), 50},
		"few":         {ms(112, 118, 900), 900},
		"one outlier": {ms(110, 112, 120, 110, 0, 114, 112, 900, 111, 113, 112), 180},
		"wide":        {ms(180, 200, 220, 190, 210, 230, 250, 240, 260, 312), 312},
	} {
		if bars, ceiling := pingBars(th, v.pings); ceiling != v.want || len(bars) != len(v.pings) {
			t.Errorf("%s: %d bars up to %v, want %v", name, len(bars), ceiling, v.want)
		}
	}
	bars, _ := pingBars(th, ms(99, 100, 299, 300, 0))
	warning, critical := kit.MeterColors(th)
	for i, want := range []ui.Color{th.Accent, warning, warning, critical} {
		if bars[i].Color != want || bars[i].Lost {
			t.Errorf("bar %d: %+v, want the color %v", i, bars[i], want)
		}
	}
	if !bars[4].Lost {
		t.Error("the unanswered one is not lost")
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
		if i%9 == 0 {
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

// The disks the app lists of df's lines, and their order.
func TestRealDisks(t *testing.T) {
	d := func(device, mount string, total uint64, percent float64) monitor.Disk {
		return monitor.Disk{Device: device, Mount: mount, TotalKB: total, UsedPercent: percent}
	}
	for name, v := range map[string]struct {
		in   []monitor.Disk
		want []string
	}{
		"debian": {[]monitor.Disk{d("udev", "/dev", 9, 0), d("tmpfs", "/run", 9, 1), d("/dev/vda1", "/", 80, 74), d("tmpfs", "/dev/shm", 9, 0), d("tmpfs", "/run/lock", 9, 0), d("efivarfs", "/sys/firmware/efi/efivars", 9, 50), d("/dev/vda15", "/boot/efi", 9, 10), d("tmpfs", "/run/user/0", 9, 0)},
			[]string{"/", "/boot/efi"}},
		"snap": {[]monitor.Disk{d("/dev/loop0", "/snap/core/1", 9, 100), d("/dev/loop1", "/var/lib/snapd/snap/x/2", 9, 100), d("/dev/loop2", "/mnt/image", 9, 5), d("/dev/sda1", "/", 80, 1)},
			[]string{"/", "/mnt/image"}},
		"docker host": {[]monitor.Disk{d("/dev/sda1", "/", 80, 1), d("overlay", "/var/lib/docker/overlay2/a/merged", 80, 1), d("shm", "/var/lib/docker/containers/a/mounts/shm", 9, 0), d("/dev/mapper/docker-1", "/var/lib/docker/devicemapper/mnt/a", 9, 3), d("fuse-overlayfs", "/var/lib/containers/storage/overlay/b/merged", 80, 1), d("/dev/sdb1", "/var/lib/docker", 90, 60)},
			[]string{"/", "/var/lib/docker"}},
		"in a container": {[]monitor.Disk{d("overlay", "/", 80, 40), d("tmpfs", "/dev", 9, 0), d("shm", "/dev/shm", 9, 0), d("/dev/vda1", "/etc/hosts", 80, 40)},
			[]string{"/", "/etc/hosts"}},
		"network and removable": {[]monitor.Disk{d("nas:/vol", "/run/nas", 90, 20), d("//nas/share", "/mnt/share", 90, 30), d("/dev/sdc1", "/run/media/u/usb", 9, 4), d("/dev/sda1", "/", 80, 1)},
			[]string{"/", "/mnt/share", "/run/nas", "/run/media/u/usb"}},
		"mounted twice": {[]monitor.Disk{d("/dev/sda1", "/srv/bind", 80, 9), d("/dev/sda1", "/", 80, 9), d("/dev/sdb1", "/data/long/bind", 70, 5), d("/dev/sdb1", "/data", 70, 5)},
			[]string{"/", "/data"}},
		"order": {[]monitor.Disk{d("a", "/b", 1, 50.4), d("b", "/a", 1, 49.6), d("c", "/full", 1, 97), d("d", "/", 1, 3), d("e", "/none", 0, 100)},
			[]string{"/", "/full", "/a", "/b"}},
		"nothing left": {[]monitor.Disk{d("tmpfs", "/tmp", 9, 1), d("none", "/x", 0, 0), d("tmpfs", "/run", 9, 2)},
			[]string{"/run", "/tmp"}},
		"none": {nil, nil},
	} {
		var got []string
		for _, x := range realDisks(v.in) {
			got = append(got, x.Mount)
		}
		if !slices.Equal(got, v.want) {
			t.Errorf("%s: %q, want %q", name, got, v.want)
		}
	}
}
