package appui_test

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

// secondaryBar is the room the window controls take in the settings, manager and editor windows, whose
// title bar is hidden as the main window's (macOS, the lights at 14,13).
var secondaryBar = ui.TitleBar{Height: 28, Left: 72, Bottom: 29}

// demo fills a profile with the hosts, folders and snippets the screenshots show.
func demo(t *testing.T, p *fakePlatform) (web, db model.Connection) {
	t.Helper()
	prod := model.Folder{ID: p.NewID(), Name: "生产"}
	test := model.Folder{ID: p.NewID(), Name: "测试"}
	cache := model.Folder{ID: p.NewID(), Name: "缓存", ParentID: prod.ID}
	for _, f := range []model.Folder{prod, test, cache} {
		if e := p.SaveFolder(f); e != nil {
			t.Fatal(e)
		}
	}
	web = saveHost(t, p, model.Connection{Name: "prod-web-01", Host: "10.0.0.1", User: "root", FolderID: prod.ID, Favorite: true, Tags: []string{"web"}, Color: "#ef4444"})
	saveHost(t, p, model.Connection{Name: "prod-web-02", Host: "10.0.0.2", User: "root", FolderID: prod.ID})
	db = saveHost(t, p, model.Connection{Name: "db-master", Host: "10.0.2.10", User: "postgres", FolderID: prod.ID, Color: "#a855f7"})
	saveHost(t, p, model.Connection{Name: "test-01", Host: "10.1.0.5", User: "dev", FolderID: test.ID})
	saveHost(t, p, model.Connection{Name: "redis-01", Host: "10.0.3.1", User: "root", FolderID: cache.ID})
	ops := model.Credential{ID: p.NewID(), Name: "运维账号", User: "ops", Auth: "password"}
	if e := p.SaveCredential(ops, nil); e != nil {
		t.Fatal(e)
	}
	deploy, e := p.GenerateKey("deploy", "ed25519", "")
	if e != nil {
		t.Fatal(e)
	}
	saveHost(t, p, model.Connection{Name: "bastion", Host: "jump.example.com", CredentialID: ops.ID})
	saveHost(t, p, model.Connection{Name: "build-01", Host: "10.0.5.3", User: "ci", Auth: "key", KeyID: deploy.ID, FolderID: test.ID})
	saveHost(t, p, model.Connection{Name: "legacy-box", Host: "10.8.0.2", User: "root", Auth: "key", NeedsKeyRebind: true, OriginalAuth: "key", SourceKeyRef: &model.KeyReference{Name: "old-ops"}})
	saveHost(t, p, model.Connection{Name: "old-jump", Host: "10.9.0.1", User: "ops", Deleted: true})
	saveHost(t, p, model.Connection{Name: "staging-02", Host: "10.1.0.9", User: "dev", Deleted: true})
	for _, c := range []model.Command{
		{Name: "重启 nginx", Group: "Web", Text: "sudo systemctl restart nginx"},
		{Name: "查看日志", Group: "Web", Text: "tail -f /var/log/nginx/error.log"},
		{Name: "磁盘占用", Group: "系统", Text: "df -h"},
		{Name: "查找进程", Group: "系统", Text: "ps aux | grep [#name]"},
	} {
		c.ID = p.NewID()
		if e := p.SaveCommand(c); e != nil {
			t.Fatal(e)
		}
	}
	return web, db
}

// titled shows the tab strip with SSH tabs to similar hosts whose shells all set the same kind of title,
// and a local terminal running a program: SSH tabs read as the connections, each with its host's color,
// the program title is the address tooltip on the session card, and the local tab follows its program.
func titled(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := newPlatform(t)
	web, db := demo(t, p)
	a, tt := start(p)
	for i, c := range []model.Connection{web, saveHost(t, p, model.Connection{Name: "prod-web-02", Host: "10.0.0.2", User: "root"}), db} {
		s := session(t, p, tt, "t"+string(rune('1'+i)), c.Name, c)
		s.Terminal.Feed([]byte("\x1b]0;" + c.User + "@" + c.Name + ": ~\x07\r\n" + c.User + "@" + c.Name + ":~# "))
	}
	local := session(t, p, tt, "tl", "本地终端", model.Connection{})
	local.Terminal.Feed([]byte("\x1b]0;vim notes.txt\x07"))
	a.Active = 1
	tt.Frame()
	shot(tt, "02d-tab-titles")
}

// tabRows shows tabs that do not fit on one row wrapping onto three, the selected one on the first row.
func tabRows(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := newPlatform(t)
	a, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	names := []string{"prod-web", "db-master", "redis", "build", "staging", "bastion", "test", "gateway", "kafka", "es-node"}
	for i := range 20 {
		c := saveHost(t, p, model.Connection{Name: fmt.Sprintf("%s-%02d", names[i%len(names)], i/len(names)+1), Host: fmt.Sprintf("10.0.0.%d", i+1), User: "root"})
		session(t, p, tt, fmt.Sprint("r", i), c.Name, c)
	}
	a.Active = 3
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	shot(tt, "02d-tab-rows")
}

// batchHostKey shows the first-seen host key of a batch of five: 全部取消 and 全部信任 at the left.
func batchHostKey(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	_, p, tt, mt := manyHosts(t, 5)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	menuPick(t, mt, "机房", "连接全部（5 个主机）")
	_, done := prompt(p, tt, appui.Prompt{Kind: appui.PromptHostKey, Many: true, Title: "首次连接，请核对主机指纹", Host: "h01 · 10.0.0.1:22", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"})
	defer close(done)
	shot(tt, "11c-host-key-batch")
}

func monitorSnapshot(at time.Time, i int) monitor.Snapshot {
	return monitor.Snapshot{At: at, Info: "Ubuntu 24.04 LTS · 4 核 · 运行 12 天", Load: "0.42 0.38 0.35", HasDelta: true, HasNetworkDelta: true, CPUPercent: float64(20 + i*3%40), MemoryTotal: 8 << 30, MemoryAvailable: uint64(3+i%2) << 30, SwapTotal: 2 << 30, SwapFree: 1843 << 20, RXPerSecond: float64(120000 + i*9000), TXPerSecond: float64(40000 + i*3000),
		Interfaces: map[string]monitor.InterfaceRate{"eth0": {RXPerSecond: float64(120000 + i*9000), TXPerSecond: float64(40000 + i*3000), HasDelta: true}, "docker0": {RXPerSecond: 1500, TXPerSecond: 800, HasDelta: true}},
		Disks:      []monitor.Disk{{Device: "/dev/sda1", Mount: "/", TotalKB: 80 << 20, UsedKB: 59 << 20, UsedPercent: 74}},
		Detail:     true,
		Processes:  []monitor.Process{{PID: 812, User: "www", CPU: 12.5, MemoryMB: 140, Command: "nginx: worker process"}, {PID: 1, User: "root", CPU: 0.1, MemoryMB: 12, Command: "/sbin/init"}, {PID: 2201, User: "postgres", CPU: 4.2, MemoryMB: 610, Command: "postgres: checkpointer", Elapsed: 7260, PPID: 2190, State: "Ss", MemoryPercent: 3.8}},
		Network:    []monitor.Network{{Protocol: "tcp", State: "LISTEN", LocalIP: "0.0.0.0", LocalPort: 443, PID: 812, Process: "nginx", Connections: 32, UniqueIPs: 9}, {Protocol: "tcp", State: "ESTAB", LocalIP: "10.0.0.1", LocalPort: 22, RemoteIP: "10.0.9.4", RemotePort: 51022, PID: 990, Process: "sshd", Connections: 1, UniqueIPs: 1}}}
}

// monitorShots shows the left column's graphs and the 监控 tab on a server with a life: idle, then a download,
// a long upload and a few spikes, with a pause in the sampling before them and one ping lost.
func monitorShots(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := newPlatform(t)
	a, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, p, tt, "m1", "prod-web-01", saveHost(t, p, model.Connection{Name: "prod-web-01", Host: "10.0.0.1", User: "root"}))
	cpu := []float64{12, 9, 14, 11, 35, 62, 48, 22, 15, 12, 18, 13, 10, 41, 55, 58, 52, 47, 30, 16, 12, 14, 11, 24}
	down := []float64{6, 9, 5, 12, 2100, 3700, 3300, 900, 40, 12, 8, 7, 60, 90, 130, 110, 95, 80, 20, 9, 420, 760, 180, 144}
	up := []float64{3, 4, 2, 5, 60, 110, 95, 30, 8, 5, 4, 3, 1400, 2600, 2900, 2750, 2300, 700, 40, 6, 30, 45, 20, 48}
	ping := []int{182, 175, 190, 178, 210, 260, 0, 231, 196, 184, 179, 188, 205, 240, 312, 287, 236, 201, 190, 186, 215, 198, 226, 243}
	const n = 44
	now := time.Now()
	for i := range n {
		at := now.Add(time.Duration(i-n) * 2 * time.Second)
		if i < 14 {
			at = at.Add(-40 * time.Second) // then the sampling paused
		}
		k := (i + len(cpu)*2 - n) % len(cpu)
		latency := ping[k]
		if i < n/2 { // the one lost is in the last round
			latency = max(latency, 192)
		}
		s := monitorSnapshot(at, 0)
		s.Info, s.Load = "Linux 6.8.0-45-generic #45-Ubuntu SMP PREEMPT_DYNAMIC x86_64 GNU/Linux\nprod-web-01", "0.42 0.38 0.35 2/310 48122"
		s.CPUPercent, s.RXPerSecond, s.TXPerSecond = cpu[k], down[k]*1024, up[k]*1024
		s.MemoryAvailable = uint64(4<<30) - uint64(cpu[k])*(9<<20)
		s.Interfaces["eth0"] = monitor.InterfaceRate{RXPerSecond: s.RXPerSecond, TXPerSecond: s.TXPerSecond, HasDelta: true}
		s.Disks = append(s.Disks, monitor.Disk{Device: "/dev/sdb1", Mount: "/var/lib/postgresql", TotalKB: 500 << 20, UsedKB: 420 << 20, UsedPercent: 84}, monitor.Disk{Device: "/dev/sdc1", Mount: "/backup", TotalKB: 1 << 30, UsedKB: 300 << 20, UsedPercent: 29})
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "m1", Snapshot: s, Latency: time.Duration(latency) * time.Millisecond}})
	}
	tt.Frame()
	tt.Move(700, 300)
	shot(tt, "02j-sidebar-graphs")
	for _, row := range [][2]string{{"网络，选择网卡", "network"}, {"CPU，查看监控", "cpu"}} {
		r, ok := tt.Find(row[0])
		if !ok {
			t.Fatal("no row", row[0], tt.Texts())
		}
		tt.Move(700, 300)
		tt.Move(r.X+r.W/2, r.Y+r.H/2)
		tt.Advance(time.Second) // the tooltip too
		shot(tt, "02j-sidebar-hover-"+row[1])
	}
	press := func(name string) {
		if e := tt.Click(name); e != nil {
			t.Fatal(e)
		}
		tt.Frame()
	}
	press("内存，显示用量")
	tt.Move(700, 300)
	shot(tt, "02j-sidebar-usage")
	r, _ := tt.Find("内存，显示百分比")
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(time.Second)
	shot(tt, "02j-sidebar-usage-hover")
	press("/，显示百分比")
	press("网络，选择网卡")
	shot(tt, "02j-sidebar-network-menu")
	if e := tt.ChooseMenuItem("eth0"); e != nil {
		t.Fatal(e)
	}
	tt.Move(700, 300)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	tt.Frame()
	shot(tt, "02k-bench-monitor")
	a.Prefs.Accent = "orange"
	shot(tt, "02k-bench-monitor-accent-orange")
	a.Prefs.Accent = ""
	tt.SetSize(1280, 1100)
	tt.Frame()
	shot(tt, "02k-bench-monitor-1280x1100")
	tt.SetSize(900, 800)
	tt.Frame()
	shot(tt, "02k-bench-monitor-narrow")

	// Many disks and interfaces, and a Swap in use: in a short window, and in the 监控 tab.
	more := func(disks int) {
		now = now.Add(time.Second)
		s := monitorSnapshot(now, 0)
		s.MemoryTotal, s.MemoryAvailable, s.SwapFree = 126<<30, 25<<30, 700<<20
		for i := range 40 {
			s.Interfaces[fmt.Sprintf("veth%06x", i*7919)] = monitor.InterfaceRate{RXPerSecond: 900, TXPerSecond: 400, HasDelta: true}
		}
		for i := range disks - 1 {
			full := uint64(i * 37 % 100)
			s.Disks = append(s.Disks, monitor.Disk{Device: fmt.Sprintf("/dev/mapper/vg0-data%02d", i), Mount: fmt.Sprintf("/srv/%s%02d", []string{"db", "kubernetes/volumes/production/persistent-volume-claims/pvc-"}[i%2], i), TotalKB: 500 << 20, UsedKB: full * 5 << 20, AvailableKB: (100 - full) * 5 << 20, UsedPercent: float64(full)})
		}
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "m1", Snapshot: s, Latency: 23 * time.Millisecond}})
		tt.Frame()
	}
	for i := range 20 {
		more(40 - i%2)
	}
	for _, width := range []int{1280, 1005, 980} { // four sections side by side, at their narrowest, and two by two
		tt.SetSize(width, 800)
		tt.Frame()
		tt.Move(500, 200)
		shot(tt, fmt.Sprintf("02k-bench-monitor-40-disks-%d", width))
		if width == 1005 { // a long name is cut, and the rate is not
			press("网络，选择网卡")
			if e := tt.ChooseMenuItem("veth001eef"); e != nil {
				t.Fatal(e)
			}
			tt.Move(500, 200)
			shot(tt, "02k-bench-monitor-long-interface")
		}
		a.Prefs.MonitorUsage = true
		shot(tt, fmt.Sprintf("02k-bench-monitor-40-disks-usage-%d", width))
		if width == 1005 {
			for name, label := range map[string]string{"figure": "内存，显示百分比", "disk": "/srv/db08"} {
				for _, at := range tt.AccessAll() { // the tab's, which come after the column's
					if at.Name == label || at.Name == label+"，显示百分比" {
						r = at.Bounds
					}
				}
				tt.Move(r.X+10, r.Y+r.H/2)
				tt.Advance(time.Second)
				shot(tt, "02k-bench-monitor-hover-"+name)
			}
		}
		a.Prefs.MonitorUsage = false
	}
	tt.Key(appMod(), ui.KeyJ) // folds the workbench
	more(8)
	tt.SetSize(900, 560)
	tt.Frame()
	shot(tt, "02j-sidebar-short-8-disks")
	press("网络，选择网卡")
	shot(tt, "02j-sidebar-short-network-menu")
}

// barShots shows the left column's bars at work: mixed traffic and a round trip around 112 ms with one lost and
// one far out, by themselves and with other main colors, and just three samples.
func barShots(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := newPlatform(t)
	a, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	down := []float64{420, 760, 1180, 900, 640, 0, 0, 310, 1450, 1720, 980, 260, 90, 540}
	up := []float64{180, 640, 320, 1100, 1300, 0, 12, 700, 260, 410, 1240, 880, 60, 380}
	ping := []int{110, 114, 108, 112, 119, 96, 111, 113, 109, 131, 112, 98, 115}
	for _, n := range []int{60, 3} {
		id := fmt.Sprint("bars", n)
		session(t, p, tt, id, id, saveHost(t, p, model.Connection{Name: id, Host: fmt.Sprint("10.0.1.", n), User: "root"}))
		now := time.Now()
		for i := range n {
			s := monitorSnapshot(now.Add(time.Duration(i-n)*2*time.Second), 0)
			s.RXPerSecond, s.TXPerSecond = down[(i+13)%len(down)]*1024, up[(i+13)%len(up)]*1024
			latency := ping[i%len(ping)]
			switch i {
			case 34:
				latency = 1240
			case 47:
				latency = 0
			}
			p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: id, Snapshot: s, Latency: time.Duration(latency) * time.Millisecond}})
		}
		tt.Frame()
		tt.Move(700, 300)
		if n == 3 {
			shot(tt, "02j-sidebar-bars-3-samples")
			break
		}
		for _, accent := range kit.AccentPresets {
			a.Prefs.Accent = accent.ID
			shot(tt, "02j-sidebar-bars-"+accent.ID)
		}
		a.Prefs.Accent = ""
	}
}

// TestScreenshots renders every main screen, light and dark, into $NEXTSHELL_SHOTS.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	if e := os.MkdirAll(dir, 0o755); e != nil {
		t.Fatal(e)
	}
	shot := func(tt *ui.Tester, name string) {
		t.Helper()
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			tt.Frame()
			mode := "light"
			if dark {
				mode = "dark"
			}
			f, e := os.Create(filepath.Join(dir, name+"-"+mode+".png"))
			if e != nil {
				t.Fatal(e)
			}
			if e = png.Encode(f, tt.Image()); e != nil {
				t.Fatal(e)
			}
			f.Close()
		}
		tt.SetDark(false)
	}

	p := newPlatform(t)
	web, db := demo(t, p)
	a, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(tt, "01-welcome")
	_, _, empty := fixture(t) // a profile with no hosts: the first run
	shot(empty, "01b-welcome-first-run")

	one := session(t, p, tt, "s1", "prod-web-01", web)
	session(t, p, tt, "s2", "db-master", db)
	a.Active = 0
	one.Terminal.Feed([]byte("\r\nroot@prod-web-01:~# uptime\r\n 10:42:01 up 12 days,  3:02,  1 user,  load average: 0.42, 0.38, 0.35\r\nroot@prod-web-01:~# "))
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	now := time.Now()
	p.events = append(p.events, appui.Event{Files: &appui.FileListing{Session: "s1", Path: "/var/log", Entries: []sftpfs.Entry{
		{Name: "nginx", Path: "/var/log/nginx", Directory: true, Mode: "drwxr-xr-x", Modified: now.Add(-26 * time.Hour)},
		{Name: "apt", Path: "/var/log/apt", Directory: true, Mode: "drwxr-xr-x", Modified: now.Add(-50 * time.Hour)},
		{Name: "syslog", Path: "/var/log/syslog", Size: 2200000, Mode: "-rw-r-----", Modified: now.Add(-time.Hour)},
		{Name: "auth.log", Path: "/var/log/auth.log", Size: 81000, Mode: "-rw-r-----", Modified: now.Add(-2 * time.Hour)},
		{Name: "kern.log", Path: "/var/log/kern.log", Size: 4096, Mode: "-rw-r-----", Modified: now.AddDate(0, -2, 0)},
		{Name: "dpkg.log", Path: "/var/log/dpkg.log", Size: 12400, Mode: "-rw-r--r--", Modified: now.AddDate(0, 0, -3)},
	}}})
	for i := range 12 {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "s1", Snapshot: monitorSnapshot(now.Add(time.Duration(i-12)*2*time.Second), i), Latency: 18 * time.Millisecond}})
	}
	tt.Frame()
	click(t, tt, "SFTP")
	tt.Frame()
	// The connected workspace, as the 1.x reference: session card, live status, terminal, SFTP.
	shot(tt, "02-main-connected")
	tt.SetSize(1440, 900)
	shot(tt, "02-main-connected-1440")
	tt.SetSize(1000, 650)
	shot(tt, "02-main-connected-small")
	tt.SetSize(1280, 800)
	// The same window in two other main colors.
	for _, accent := range []string{"violet", "orange"} {
		a.Prefs.Accent = accent
		shot(tt, "02h-main-accent-"+accent)
	}
	a.Prefs.Accent = ""
	titled(t, shot)
	tabRows(t, shot)
	batchHostKey(t, shot)
	workspaceTools(t, shot)
	p.events = append(p.events, appui.Event{Files: &appui.FileListing{Session: "s1", Path: "/var/log/nginx", Entries: []sftpfs.Entry{
		{Name: "archive", Path: "/var/log/nginx/archive", Directory: true, Mode: "drwxr-xr-x", Modified: now.Add(-26 * time.Hour)},
		{Name: "access.log.10", Path: "/var/log/nginx/access.log.10", Size: 900000, Mode: "-rw-r-----", Modified: now.Add(-240 * time.Hour)},
		{Name: "access.log.2", Path: "/var/log/nginx/access.log.2", Size: 2200000, Mode: "-rw-r-----", Modified: now.Add(-48 * time.Hour)},
		{Name: "access.log", Path: "/var/log/nginx/access.log", Size: 5100000, Mode: "-rw-r-----", Modified: now.Add(-time.Minute)},
	}}})
	tt.Frame()
	shot(tt, "02b-files-breadcrumbs-natural-order")
	// Selected rows, where the accent fill carries the text.
	click(t, tt, "选择 access.log.2")
	if e := tt.ClickWith(ui.Cmd, "选择 access.log"); e != nil {
		t.Fatal(e)
	}
	shot(tt, "02c-selected-rows")
	tt.Key(0, ui.KeyEscape)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	shot(tt, "03-monitor-tab")
	// The process manager is a tab of its own, beside the host's terminal; the network manager too.
	palette(tt, "进程管理器")
	shot(tt, "04-process-manager-tab")
	palette(tt, "网络管理器")
	click(t, tt, "tcp 已建立")
	shot(tt, "04a-network-manager-tab")
	click(t, tt, "进程 · prod-web-01")
	dblclick(t, tt, "postgres: checkpointer")
	shot(tt, "04b-process-drawer")
	click(t, tt, "关闭详情")
	click(t, tt, "关闭标签页 进程 · prod-web-01")
	click(t, tt, "关闭标签页 网络 · prod-web-01")
	// Another host that has not sent anything for minutes: its last data, labeled, until a fresh sample.
	for i := range 12 {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "s2", Snapshot: monitorSnapshot(now.Add(-6*time.Minute+time.Duration(i)*2*time.Second), i+5), Latency: 42 * time.Millisecond}})
	}
	tt.Frame()
	a.Active = 1
	tt.Frame()
	shot(tt, "02e-monitor-cached")
	a.Active = 0
	tt.Frame()
	// The route trace opens from the 延迟 row.
	ping := &servicesPlatform{fakePlatform: p}
	pa := appui.New(ping)
	ptt := ui.NewTester(pa.View, 1280, 800)
	ptt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, p, ptt, "s1", "prod-web-01", web)
	// Round trips that wander, one of them unanswered, for the card's graph.
	for i, ms := range []int{18, 22, 15, 40, 0, 19, 24, 17, 31, 21, 16, 18} {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "s1", Snapshot: monitorSnapshot(time.Now().Add(time.Duration(i-12)*2*time.Second), i), Latency: time.Duration(ms) * time.Millisecond}})
	}
	ptt.Frame()
	shot(ptt, "02f-ping-card")
	click(t, ptt, "延迟 18 ms，点击路由追踪")
	p.events = append(p.events, appui.Event{Diagnostic: &appui.DiagnosticResult{ID: "current", Kind: "traceroute", Text: "NextTrace v1.7.6\n192.168.1.20 -> 10.0.0.1, 30 hops max, 28 byte packets, ICMP mode\n1|192.168.1.1||1.21||RFC1918|||||0.0000|0.0000\n1|192.168.1.1||1.30||RFC1918|||||0.0000|0.0000\n2|*||||||\n2|10.255.0.1||4.80||RFC1918|||||0.0000|0.0000\n3|203.0.113.9||12.40||RFC5737|||||0.0000|0.0000\n4|10.0.0.1||18.10||RFC1918|||||0.0000|0.0000"}})
	ptt.Frame()
	shot(ptt, "02g-route-trace-drawer")
	// A server the probe cannot read (not Linux): after three failed samples it is left alone, said in the left
	// column and in the 监控 tab, with the way to turn its monitoring off.
	_, bp, btt := fixture(t)
	btt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	router := saveHost(t, bp, model.Connection{Name: "edge-router", Host: "10.0.0.254", User: "admin"})
	session(t, bp, btt, "s9", "edge-router", router)
	for range 3 {
		bp.events = append(bp.events, appui.Event{Monitor: &appui.MonitorResult{Session: "s9", Err: fmt.Errorf("%w: Process exited with status 44", monitor.ErrUnsupported)}})
	}
	btt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	shot(btt, "02h-monitor-unreadable")
	// A host whose monitoring is off (a bulk import): the left column and the 监控 tab offer to turn it on.
	_, op, ott := fixture(t)
	ott.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, op, ott, "s10", "imported-web-01", saveHost(t, op, model.Connection{ID: "h10", Name: "imported-web-01", Host: "10.0.0.31", User: "root"}))
	ott.Key(ui.Cmd|ui.Shift, ui.KeyM)
	shot(ott, "02h-monitor-off")
	// A server filling up: memory amber, / red, and a second disk past 80% gets a row of its own.
	_, fp, ftt := fixture(t)
	ftt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, fp, ftt, "s7", "prod-db-02", saveHost(t, fp, model.Connection{Name: "prod-db-02", Host: "10.0.0.12", Port: 2222, User: "postgres", Monitor: true}))
	for i := range 12 {
		snap := monitorSnapshot(time.Now().Add(time.Duration(i-12)*2*time.Second), i)
		snap.MemoryAvailable = 1400 << 20
		snap.Disks = []monitor.Disk{{Device: "/dev/sda1", Mount: "/", TotalKB: 80 << 20, UsedKB: 75 << 20, UsedPercent: 93}, {Device: "/dev/sdb1", Mount: "/var/lib/postgresql", TotalKB: 500 << 20, UsedKB: 420 << 20, UsedPercent: 84}, {Device: "/dev/sdc1", Mount: "/backup", TotalKB: 1 << 30, UsedKB: 300 << 20, UsedPercent: 29}}
		fp.events = append(fp.events, appui.Event{Monitor: &appui.MonitorResult{Session: "s7", Snapshot: snap, Latency: 140 * time.Millisecond}})
	}
	ftt.Frame()
	shot(ftt, "02i-monitor-full-disks")
	monitorShots(t, shot)
	barShots(t, shot)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	shot(tt, "05-snippets")
	click(t, tt, "SFTP")

	p.jobs = []transfer.Job{
		{ID: "1", Label: "上传 release.tar.gz → /srv/app", State: "running", Bytes: 48 << 20, Total: 120 << 20, Attempt: 1, Started: now.Add(-20 * time.Second)},
		{ID: "2", Label: "下载 /var/log/syslog", State: "done", Bytes: 2200000, Attempt: 1, Started: now.Add(-time.Minute), Finished: now.Add(-50 * time.Second)},
		{ID: "3", Label: "上传 config.yaml → /etc/app", State: "failed", Error: "sftp: \"permission denied\" (SSH_FX_PERMISSION_DENIED)", Attempt: 1},
		{ID: "4", Label: "下载 /var/log/journal → ~/Downloads", State: "running", Bytes: 9 << 20, Attempt: 1, Started: now.Add(-5 * time.Second)},
	}
	tt.Frame()
	shot(tt, "06a-activity-strip")
	click(t, tt, "1 个传输失败，2 个进行中")
	shot(tt, "06-activity-transfers")
	click(t, tt, "收起活动栏")

	tt.Key(appMod(), ui.KeyK)
	tt.Type("prod")
	shot(tt, "07-palette")
	tt.Key(0, ui.KeyEscape)

	// Folded: the left column keeps the status dot, the workbench keeps its tabs.
	tt.Key(appMod(), ui.KeyB)
	tt.Key(appMod(), ui.KeyJ)
	shot(tt, "07b-folded")
	tt.Key(appMod(), ui.KeyB)
	tt.Key(appMod(), ui.KeyJ)

	// The connection manager: folders, host tiles (legacy-box lacks its key), the card, several hosts
	// chosen, the batch binding with its preview, the host form, and the keys, proxies and credentials.
	mt := ui.NewTester(a.ManagerView, 1200, 760)
	mt.SetTitleBar(secondaryBar) // the window controls over its title strip, as in the app
	shot(mt, "16-manager")
	click(t, mt, "prod-web-01")
	shot(mt, "16b-manager-host")
	if e := mt.ClickWith(ui.Cmd, "db-master"); e != nil {
		t.Fatal(e)
	}
	shot(mt, "16c-manager-multiselect")
	click(t, mt, "绑定认证…")
	choose(t, mt, "使用凭据", "运维账号")
	shot(mt, "16d-manager-batch-preview")
	click(t, mt, "取消")
	click(t, mt, "取消选择")
	if e := mt.RightClick("prod-web-02"); e != nil {
		t.Fatal(e)
	}
	if e := mt.ChooseMenuItem("编辑…"); e != nil {
		t.Fatal(e)
	}
	shot(mt, "08-host-editor")
	click(t, mt, "标签与备注")
	mt.Advance(time.Second)
	click(t, mt, "蓝")
	shot(mt, "08b-host-editor-color")
	click(t, mt, "标签与备注")
	mt.Advance(time.Second)
	choose(t, mt, "认证方式", "密钥")
	click(t, mt, "网络")
	click(t, mt, "终端")
	mt.Advance(time.Second)
	shot(mt, "09-host-editor-key-sections")
	choose(t, mt, "使用凭据", "运维账号")
	shot(mt, "10-host-editor-credential")
	click(t, mt, "取消")
	click(t, mt, "放弃") // the form has an edit: the credential
	click(t, mt, "密钥")
	click(t, mt, "deploy")
	shot(mt, "18-manager-keys")
	click(t, mt, "凭据")
	click(t, mt, "运维账号")
	shot(mt, "19-manager-credentials")
	click(t, mt, "新建凭据…")
	shot(mt, "19b-credential-dialog")
	click(t, mt, "取消")
	click(t, mt, "全部主机")
	hostKeyShots(t, shot)

	answers := make(chan []string, 1)
	done := make(chan struct{})
	defer close(done)
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptHostKey, Title: "首次连接，请核对主机指纹", Host: "10.0.0.1:22", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8", Answers: answers, Done: done}})
	tt.Frame()
	shot(tt, "11-host-key")
	click(t, tt, "信任并连接")
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptHostKeyChanged, Title: "主机指纹已变化", Host: "10.0.0.1:22", OldFingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8", Fingerprint: "SHA256:Q2V4Zm9vYmFyYmF6cXV4MTIzNDU2Nzg5MGFiY2RlZg", Answers: make(chan []string, 1), Done: done}})
	tt.Frame()
	shot(tt, "12-host-key-changed")
	click(t, tt, "断开")
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "root@10.0.0.1:22", Questions: []string{"密码"}, CanRemember: true, Answers: make(chan []string, 1), Done: done}})
	tt.Frame()
	shot(tt, "13-password")
	click(t, tt, "取消")
	// The same dialogs when an agent's session_open raised them.
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptHostKey, ByAgent: true, Title: "首次连接，请核对主机指纹", Host: "10.0.0.1:22", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8", Answers: make(chan []string, 1), Done: done}})
	tt.Frame()
	shot(tt, "11b-host-key-by-agent")
	click(t, tt, "取消")
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, ByAgent: true, Title: "输入密码", Host: "root@10.0.0.1:22", Questions: []string{"密码"}, CanRemember: true, Answers: make(chan []string, 1), Done: done}})
	tt.Frame()
	shot(tt, "13b-password-by-agent")
	click(t, tt, "取消")
	// A keyboard-interactive login with a one-time code: each of the server's questions labels its box.
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Title: "服务器认证", Host: "root@10.0.0.1:22", Message: "Two-factor authentication is required.", Questions: []string{"Password: ", "Verification code: "}, Echo: []bool{false, true}, Answers: make(chan []string, 1), Done: done}})
	tt.Frame()
	shot(tt, "13d-keyboard-interactive")
	click(t, tt, "取消")
	// A refused login offers another user, method or key, saved to the host.
	p.events = append(p.events, appui.Event{Failed: db.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password]"})
	tt.Frame()
	shot(tt, "13c-auth-retry")
	click(t, tt, "取消")

	shown := 0
	a.ShowEditor = func(appui.Window) { shown++ }
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "s1", Document: remoteedit.Document{Path: "/etc/nginx/nginx.conf", Text: "user www-data;\nworker_processes auto;\n\nevents {\n    worker_connections 768;\n}\n"}}})
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "s1", Document: remoteedit.Document{Path: "/etc/hosts", Text: "127.0.0.1 localhost\n"}}})
	tt.Frame()
	// The editor is a tab of the main window, with the unsaved dot; closing it asks; 在新窗口打开 moves it out.
	click(t, tt, "nginx.conf")
	tt.Type("# edited\n")
	tt.Move(640, 420) // the dot shows while the pointer is elsewhere
	shot(tt, "32-editor-tab-dirty")
	click(t, tt, "关闭标签页 nginx.conf")
	shot(tt, "32b-editor-close-dirty")
	click(t, tt, "取消")
	click(t, tt, "在新窗口打开")
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 960, 640)
	shot(ed, "14-editor-window")
	if a.EditorMayClose(appui.EditorWindow) {
		t.Fatal("dirty editor closed")
	}
	shot(ed, "14b-editor-close-guard")
	tt.Frame()

	// A dropped connection: the card and the tab offer to reconnect; with the left column folded, a line
	// under the terminal does. (The ping card above reused the id s1: point it back at this terminal.)
	p.terminals[one.ID] = one.Terminal
	a.Active = 0
	a.Tabs[0].Terminal.Close()
	<-one.Terminal.Done()
	tt.Frame()
	shot(tt, "17-disconnected")
	tt.Key(appMod(), ui.KeyB)
	shot(tt, "17b-disconnected-folded")
	tt.Key(appMod(), ui.KeyB)
	// Closing a connected tab asks first; the + opens a menu of the local terminal, recent hosts and the manager.
	click(t, tt, "关闭标签页 db-master")
	shot(tt, "30-close-confirm")
	click(t, tt, "取消")
	click(t, tt, "新建标签页")
	shot(tt, "31-plus-menu")
	tt.CloseMenu()

	sp := &servicesPlatform{fakePlatform: p, auto: agent.AutoApproval{On: true, Expires: now.Add(42 * time.Minute)}}
	sp.agent = appui.AgentOverview{Pending: []agent.Pending{{ID: "r", Client: "claude", Tool: "exec", Summary: "systemctl restart nginx", ExpiresAt: now.Add(time.Minute)}}}
	sa := appui.New(sp)
	stt := ui.NewTester(sa.View, 1280, 800)
	stt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, p, stt, "s9", "prod-web-01", web)
	shot(stt, "15-auto-approve-status")
	click(t, stt, "Agent 待批准 1")
	shot(stt, "15b-agent-activity")
	// The activity bar: badges when folded, the agent's feed with a request to approve, and the live edits.
	ap, att := newActivity(t)
	att.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(att, "24a-activity-strip-badges")
	click(t, att, "Agent 待批准 1")
	shot(att, "24b-activity-agent-feed")
	ap.agent = appui.AgentOverview{URL: ap.agent.URL}
	shot(att, "24c-activity-live-edits")
	sst := ui.NewTester(sa.SettingsView, 880, 900)
	sp.agent.URL = "http://127.0.0.1:7801/mcp"
	click(t, sst, "Agent")
	shot(sst, "21-settings-agent-auto-approve")
	sp.agent, sp.auto, sp.always = appui.AgentOverview{}, agent.AutoApproval{}, true
	sst.Frame()
	sst.Advance(time.Second)
	shot(sst, "21b-settings-agent-off-always-kept")
	sp.agent.URL = "http://127.0.0.1:7801/mcp"
	sst.Frame()
	click(t, sst, "显示")
	shot(sst, "21c-settings-agent-on")
	click(t, sst, "云同步")
	shot(sst, "21d-settings-cloud-signed-out")
	sp.sync = appui.SyncOverview{SignedIn: true, Server: "https://panel.example.com", User: "alice", Role: "admin", State: "idle", LastSync: "09:41:12"}
	shot(sst, "21e-settings-cloud-signed-in")
	chooseEditor(t, sa, sst)
	shot(sst, "21f-settings-files-editor")
	kp := &keysPlatform{fakePlatform: p, keys: []model.HostKey{{Address: "10.0.0.1:22", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"}, {Address: "jump.example.com:22", Fingerprint: "SHA256:Q2V4Zm9vYmFyYmF6cXV4MTIzNDU2Nzg5MGFiY2RlZg"}}}
	kst := ui.NewTester(appui.New(kp).SettingsView, 880, 1500)
	click(t, kst, "终端")
	shot(kst, "22-settings-terminal-ssh-groups")

	click(t, kst, "心跳间隔（秒）")
	kst.Type("999")
	shot(kst, "22b-settings-terminal-heartbeat-error")
	flip(t, kst, "SSH 心跳")
	kst.Advance(time.Second)
	shot(kst, "22c-settings-terminal-heartbeat-off")

	a.Version, a.ProfilePath = "2.0.0-rc1", "/Users/me/Library/Application Support/NextShell-v2/nextshell.db"
	st := ui.NewTester(a.SettingsView, 880, 640)
	st.SetTitleBar(secondaryBar)
	for i, section := range []string{"通用", "终端", "文件", "Agent", "关于"} {
		click(t, st, section)
		shot(st, "20-settings-"+string(rune('a'+i))+"-"+section)
	}

	// 目录跟踪 below the fold of the settings window: 手动 by default, then 自动 with its plain description.
	tst := ui.NewTester(appui.New(p).SettingsView, 880, 1000)
	click(t, tst, "终端")
	shot(tst, "23-settings-terminal-shell-manual")
	click(t, tst, "自动")
	shot(tst, "23b-settings-terminal-shell-auto")
}

// workspaceTools shows the SFTP tree with a folder opened beside the one listed, the command bar
// recalling history, the find bar over the scrollback, and a 连接中 tab and page with their cancel.
func workspaceTools(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := newPlatform(t)
	web, _ := demo(t, p)
	if e := p.SaveHistory([]string{"systemctl status nginx", "tail -n 50 /var/log/nginx/error.log", "df -h"}); e != nil {
		t.Fatal(e)
	}
	_, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	s := session(t, p, tt, "s1", "prod-web-01", web)
	for i := range 40 {
		s.Terminal.Feed([]byte(fmt.Sprintf("\r\n[%02d] GET /api/health 200", i)))
		if i == 12 || i == 31 {
			s.Terminal.Feed([]byte("\r\n[error] upstream timed out while reading response header"))
		}
	}
	s.Terminal.Feed([]byte("\r\nroot@prod-web-01:~# "))
	click(t, tt, "SFTP")
	dir := func(name, at string) sftpfs.Entry {
		return sftpfs.Entry{Name: name, Path: at + "/" + name, Directory: true, Mode: "drwxr-xr-x"}
	}
	p.events = append(p.events,
		appui.Event{Files: &appui.FileListing{Session: "s1", Path: "/var/log", Entries: []sftpfs.Entry{dir("apt", "/var/log"), dir("nginx", "/var/log"), {Name: "syslog", Path: "/var/log/syslog", Size: 2200000, Mode: "-rw-r-----"}, {Name: "auth.log", Path: "/var/log/auth.log", Size: 81000, Mode: "-rw-r-----"}}}})
	tt.Frame() // the tree asks for the folders above
	p.events = append(p.events,
		appui.Event{Files: &appui.FileListing{Session: "s1", Path: "/", Entries: []sftpfs.Entry{dir("etc", ""), dir("home", ""), dir("opt", ""), dir("var", "")}}},
		appui.Event{Files: &appui.FileListing{Session: "s1", Path: "/var", Entries: []sftpfs.Entry{dir("cache", "/var"), dir("lib", "/var"), dir("log", "/var"), dir("www", "/var")}}})
	tt.Frame()
	tt.Frame()
	tt.SetSize(1280, 900)
	shot(tt, "24-sftp-tree")
	tt.SetSize(1280, 800)
	click(t, tt, "命令输入")
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyUp)
	shot(tt, "25-command-bar-history")
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyF)
	tt.Type("error")
	for range 5 {
		tt.Frame()
	}
	shot(tt, "26-find-bar")
	tt.Key(0, ui.KeyEscape)
	// A host connecting for the first time: its tab closes to cancel; alone, the page offers it too.
	connect := func(tt *ui.Tester) {
		if !tt.HasText("快速连接主机") { // the home page's field has the keyboard
			tt.Type("db-master")
			tt.Key(0, ui.KeyEnter)
			return
		}
		click(t, tt, "快速连接主机")
		tt.Type("db-master")
		tt.Key(0, ui.KeyEnter)
	}
	connect(tt)
	shot(tt, "27-connecting-tab-cancel")
	_, ctt := start(p)
	ctt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	connect(ctt)
	shot(ctt, "27b-connecting-page-cancel")
}
