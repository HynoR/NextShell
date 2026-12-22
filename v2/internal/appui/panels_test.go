package appui_test

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

func listing(p *fakePlatform, tt *ui.Tester, id, dir string, entries ...sftpfs.Entry) {
	p.events = append(p.events, appui.Event{Files: &appui.FileListing{Session: id, Path: dir, Entries: entries}})
	tt.Frame()
}

func TestFilesPanelBrowseClipboardAndOperations(t *testing.T) {
	a, p, tt := fixture(t)
	var picks []appui.FilePick
	var answer []string
	a.PickFiles = func(o appui.FilePick, done func([]string)) { picks = append(picks, o); done(answer) }
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	if len(p.listed) != 1 || p.listed[0] != "one:." {
		t.Fatal("panel did not list the session's home", p.listed)
	}
	listing(p, tt, "one", "/src", sftpfs.Entry{Name: "a.txt", Path: "/src/a.txt", Size: 2048}, sftpfs.Entry{Name: "folder", Path: "/src/folder", Directory: true})
	has(t, tt, "a.txt", "2.0K", "2 项")
	dblclick(t, tt, "打开 folder")
	if p.listed[len(p.listed)-1] != "one:/src/folder" {
		t.Fatal("directory not opened", p.listed)
	}
	click(t, tt, "上级目录")
	if p.listed[len(p.listed)-1] != "one:/" {
		t.Fatal("up", p.listed)
	}
	click(t, tt, "选择 a.txt")
	if e := tt.ClickWith(ui.Cmd, "打开 folder"); e != nil {
		t.Fatal(e)
	}
	has(t, tt, "已选 2 / 2 项")
	tt.Key(ui.Cmd, ui.KeyC)
	has(t, tt, "已复制 2 项，可在其他目录或主机粘贴")

	session(t, p, tt, "two", "two", remoteHost("two"))
	listing(p, tt, "two", "/dest")
	click(t, tt, "粘贴到当前目录")
	if len(p.queued) != 2 {
		t.Fatal("paste", p.queued)
	}
	for _, r := range p.queued {
		if r.Kind != "copy" || r.Session != "one" || r.TargetSession != "two" || !strings.HasPrefix(r.Destination, "/dest/") {
			t.Fatal(r)
		}
	}

	listing(p, tt, "two", "/dest", sftpfs.Entry{Name: "old.log", Path: "/dest/old.log"})
	if e := tt.RightClick("old.log"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("删除…"); e != nil {
		t.Fatal(e)
	}
	click(t, tt, "删除 1 项")
	if len(p.actions) != 1 || p.actions[0] != [3]string{"remove", "/dest/old.log", ""} {
		t.Fatal("delete", p.actions)
	}
	tt.RightClick("old.log")
	if e := tt.ChooseMenuItem("重命名"); e != nil {
		t.Fatal(e)
	}
	has(t, tt, "重命名 old.log")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("new.log")
	tt.Key(0, ui.KeyEnter)
	if p.actions[1] != [3]string{"rename", "/dest/old.log", "/dest/new.log"} {
		t.Fatal("rename", p.actions)
	}
	tt.RightClick("old.log")
	tt.ChooseMenuItem("下载到默认目录")
	if last := p.queued[len(p.queued)-1]; last.Kind != "download" || last.Remote != "/dest/old.log" || !strings.HasSuffix(last.Local, "old.log") {
		t.Fatal("download", last)
	}
	click(t, tt, "更多操作")
	click(t, tt, "新建目录…")
	tt.Type("logs")
	click(t, tt, "创建")
	if p.actions[2] != [3]string{"mkdir", "/dest/logs", ""} {
		t.Fatal("mkdir", p.actions)
	}
	// Enter in the name field creates, as the button does.
	click(t, tt, "更多操作")
	click(t, tt, "新建文件…")
	tt.Type("a.txt")
	tt.Key(0, ui.KeyEnter)
	if len(p.actions) < 4 || p.actions[3] != [3]string{"create", "/dest/a.txt", ""} || tt.HasText("新建文件") {
		t.Fatal("Enter in 新建文件", p.actions)
	}
	click(t, tt, "更多操作")
	click(t, tt, "新建目录…")
	tt.Key(0, ui.KeyEnter) // nothing typed: Enter does nothing, the dialog stays
	if len(p.actions) != 4 || !tt.HasText("新建目录") {
		t.Fatal("Enter with an empty name", p.actions)
	}
	tt.Type("dir2")
	tt.Key(0, ui.KeyEnter)
	if len(p.actions) < 5 || p.actions[4] != [3]string{"mkdir", "/dest/dir2", ""} {
		t.Fatal("Enter in 新建文件夹", p.actions)
	}
	click(t, tt, "更多操作")
	answer = []string{"/tmp/report.pdf", "/tmp/b.txt"}
	click(t, tt, "上传文件…")
	if last := p.queued[len(p.queued)-1]; len(picks) != 1 || !picks[0].Multiple || last.Kind != "upload" || last.Local != "/tmp/b.txt" || p.queued[len(p.queued)-2].Remote != "/dest/report.pdf" {
		t.Fatal("upload", picks, last)
	}
	click(t, tt, "更多操作")
	answer = []string{"/Users/me/site"}
	click(t, tt, "上传文件夹…")
	if last := p.queued[len(p.queued)-1]; !picks[1].Directory || last.Kind != "upload" || last.Remote != "/dest/site" {
		t.Fatal("folder upload", picks, last)
	}
	answer = []string{"/Users/me/saved.log"}
	tt.RightClick("old.log")
	tt.ChooseMenuItem("下载到…")
	if last := p.queued[len(p.queued)-1]; !picks[2].Save || last.Local != "/Users/me/saved.log" || !last.Overwrite {
		t.Fatal("download to", picks, last)
	}
	n := len(p.queued)
	answer = nil // cancelled
	tt.RightClick("old.log")
	tt.ChooseMenuItem("下载到…")
	if len(p.queued) != n {
		t.Fatal("cancelled pick queued", p.queued[n:])
	}
	r, _ := tt.Find("old.log")
	if !tt.DropFiles(r.X+20, r.Y+r.H/2, "/tmp/dropped.bin") {
		t.Fatal("drop not taken")
	}
	tt.Frame()
	if last := p.queued[len(p.queued)-1]; last.Kind != "upload" || last.Local != "/tmp/dropped.bin" || last.Remote != "/dest/dropped.bin" {
		t.Fatal("drop upload", last)
	}
	// Dotfiles show by default; the toolbar hides them.
	listing(p, tt, "two", "/dest", sftpfs.Entry{Name: ".env", Path: "/dest/.env"}, sftpfs.Entry{Name: "app", Path: "/dest/app"})
	has(t, tt, ".env", "2 项")
	click(t, tt, "显示隐藏文件")
	if tt.HasText(".env") || !tt.HasText("1 项") {
		t.Fatal("dotfile shown", tt.Texts())
	}
	click(t, tt, "显示隐藏文件")
	has(t, tt, ".env", "2 项")
	// Breadcrumbs jump to a parent; the path stays editable.
	listing(p, tt, "two", "/var/log/nginx")
	has(t, tt, "var", "log", "nginx")
	click(t, tt, "log")
	if p.listed[len(p.listed)-1] != "two:/var/log" {
		t.Fatal("crumb", p.listed)
	}
	click(t, tt, "输入路径") // the blank end of the address bar takes a typed path
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/opt")
	tt.Key(0, ui.KeyEnter)
	if p.listed[len(p.listed)-1] != "two:/opt" {
		t.Fatal("typed path", p.listed)
	}
	// A local tab has no file panel.
	session(t, p, tt, "local", "local", model.Connection{})
	has(t, tt, "SFTP 仅支持远程会话")
}

func TestRemoteEditorOpensFromFilesAndGuardsDirtyClose(t *testing.T) {
	a, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/etc", sftpfs.Entry{Name: "app.conf", Path: "/etc/app.conf"})
	dblclick(t, tt, "选择 app.conf")
	if len(p.opened) != 1 || p.opened[0] != "/etc/app.conf" {
		t.Fatal("open", p.opened)
	}
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/app.conf", Text: "a=1\n"}}})
	tt.Frame()
	has(t, tt, "/etc/app.conf", "保存", "重新载入")
	if a.DirtyDocumentCount() != 0 {
		t.Fatal("clean document counted dirty")
	}
	tt.Type("x")
	tt.Frame()
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("typing not tracked")
	}
	has(t, tt, "app.conf", "未保存") // the tab: the file's name and the unsaved dot
	click(t, tt, "关闭标签页 app.conf")
	has(t, tt, "关闭未保存的文件")
	click(t, tt, "取消")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("cancel closed")
	}
	click(t, tt, "关闭标签页 app.conf")
	click(t, tt, "不保存")
	if a.DirtyDocumentCount() != 0 || tt.HasText("重新载入") || tt.HasText("关闭标签页 app.conf") {
		t.Fatal("discard")
	}
}

func TestSnippetsPanelSendParamsCreateAndDelete(t *testing.T) {
	p := newPlatform(t)
	p.SaveCommand(model.Command{ID: p.NewID(), Name: "plain", Group: "默认", Text: "uptime"})
	p.SaveCommand(model.Command{ID: p.NewID(), Name: "grep", Group: "默认", Text: "ps aux | grep [#name]"})
	_, tt := start(p)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	dblclick(t, tt, "片段 plain")
	if len(p.sent) != 1 || p.sent[0] != "uptime" {
		t.Fatal(p.sent)
	}
	dblclick(t, tt, "片段 grep")
	has(t, tt, "参数原样替换，不做 shell 转义")
	tt.Type("nginx")
	has(t, tt, "ps aux | grep nginx")
	click(t, tt, "发送")
	if p.sent[1] != "ps aux | grep nginx" {
		t.Fatal(p.sent)
	}
	click(t, tt, "新建片段")
	tt.Type("df")
	click(t, tt, "命令")
	tt.Type("df -h")
	click(t, tt, "保存片段")
	snap, _ := p.Snapshot()
	if len(snap.Commands) != 3 {
		t.Fatal("snippet not saved", snap.Commands)
	}
	tt.RightClick("片段 df")
	tt.ChooseMenuItem("删除…")
	click(t, tt, "删除片段")
	snap, _ = p.Snapshot()
	if len(snap.Commands) != 2 {
		t.Fatal("snippet not deleted")
	}
	tt.RightClick("片段 plain")
	tt.ChooseMenuItem("发送到全部会话…")
	click(t, tt, "发送到 1 个会话")
	if len(p.sent) != 3 {
		t.Fatal("broadcast", p.sent)
	}
}

func TestMonitorSamplesOnlyWhileVisible(t *testing.T) {
	_, p, tt := fixture(t)
	tt.SetSize(1280, 1100) // room for the process drawer
	session(t, p, tt, "one", "one", remoteHost("one"))
	has(t, tt, "状态监控", "正在读取主机状态…")
	if !p.watching["one"] || p.detailed["one"] {
		t.Fatal("the left column samples lightly", p.watching, p.detailed)
	}
	now := time.Now()
	light := monitorSnapshot(now, 0)
	light.Detail, light.Processes, light.Network = false, nil, nil
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: light}})
	tt.Frame()
	has(t, tt, "CPU", "内存", "磁盘", "20%", "62%", "74%", "↑39K ↓117K")
	// The column keeps to the bars and the network: the rest is the 状态监控 tab's.
	for _, gone := range []string{"交换", "0.42 0.38 0.35", "59.0G / 80.0G", "Ubuntu 24.04 LTS · 4 核 · 运行 12 天", "进程管理器", "网络管理器"} {
		if tt.HasText(gone) {
			t.Fatalf("the left column still shows %q", gone)
		}
	}
	if tt.HasText("缓存数据") {
		t.Fatal("a fresh sample is not cached data")
	}
	// 进程管理器 (the palette's) opens the host's process tab, which waits for a full sample instead of showing none.
	palette(tt, "进程管理器")
	if !p.detailed["one"] {
		t.Fatal("process tab without the full probe")
	}
	has(t, tt, "进程 · one", "正在读取主机状态…")
	if tt.HasText("0 / 0 个进程") {
		t.Fatal("a light sample showed as no processes")
	}
	for i := range 3 {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(now.Add(time.Duration(i+1)*2*time.Second), i)}})
	}
	tt.Frame()
	has(t, tt, "nginx: worker process", "3 / 3 个进程")
	// A light sample after a full one keeps the last full tables.
	light.At = now.Add(10 * time.Second)
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: light}})
	tt.Frame()
	has(t, tt, "nginx: worker process", "3 / 3 个进程")
	click(t, tt, "搜索进程")
	tt.Type("postgres")
	has(t, tt, "1 / 3 个进程")
	dblclick(t, tt, "postgres: checkpointer")
	has(t, tt, "进程 2201", "启动时间", "已运行 2 小时 1 分钟", "610 MB（3.8%）", "2190 · Ss")
	click(t, tt, "复制命令行")
	has(t, tt, "已复制命令行")
	click(t, tt, "关闭详情")
	if tt.HasText("进程 2201") {
		t.Fatal("drawer stayed open")
	}
	tt.RightClick("postgres: checkpointer")
	tt.ChooseMenuItem("详细信息")
	has(t, tt, "进程 2201")
	// The network manager is a tab of its own; both keep the full probe until they close.
	palette(tt, "网络管理器")
	has(t, tt, "网络 · one", "tcp 监听", "812 nginx")
	if tt.HasText("0 unknown") || tt.HasText("需 root 权限") {
		t.Fatal("every connection has its process here")
	}
	// A connection of another user's process: the server does not say which, so neither does the table.
	hidden := monitorSnapshot(now.Add(12*time.Second), 3)
	hidden.Network = append(hidden.Network, monitor.Network{Protocol: "tcp", State: "LISTEN", LocalIP: "0.0.0.0", LocalPort: 22, Listener: true})
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: hidden}})
	tt.Frame()
	has(t, tt, "—", "3 / 3 条 · 「—」表示其他用户的进程，查看需要 root 权限")
	if tt.HasText("0 unknown") {
		t.Fatal("a process the server hid shows as pid 0")
	}
	// A listener's peer is any address, as ss writes it, not ":0".
	has(t, tt, "0.0.0.0:443", "*")
	if tt.HasText(":0") {
		t.Fatal("a listener's peer shows as :0")
	}
	// A connection's process opens in the process manager, detailed.
	tt.RightClick("812 nginx")
	tt.ChooseMenuItem("在进程管理器中查看")
	has(t, tt, "进程 812")
	click(t, tt, "关闭详情")
	click(t, tt, "网络 · one")
	tt.Key(appMod(), ui.KeyW) // closes the tool tab shown, not the host's session
	if tt.HasText("网络 · one") || !tt.HasText("进程 · one") || !p.detailed["one"] || len(p.closed) != 0 {
		t.Fatal("the process tab still needs the full probe", p.detailed, p.closed)
	}
	click(t, tt, "关闭标签页 进程 · one")
	if p.detailed["one"] || !p.watching["one"] {
		t.Fatal("closing the tabs stops the full probe, not the left column", p.watching, p.detailed)
	}
	session(t, p, tt, "two", "two", remoteHost("two"))
	if p.watching["one"] || !p.watching["two"] || p.detailed["two"] {
		t.Fatal("watch did not follow the active tab", p.watching, p.detailed)
	}
	tt.Key(appMod(), ui.KeyB)
	click(t, tt, "SFTP")
	if p.watching["two"] {
		t.Fatal("still sampling with nothing showing it")
	}
}

// A host's data outlives its tab and its sampling: switching back shows it at once, labeled, until a fresh sample.
func TestMonitorKeepsCachedDataPerHost(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	old := monitorSnapshot(time.Now().Add(-time.Minute), 0)
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: old}})
	tt.Frame()
	has(t, tt, "缓存数据", "↑39K ↓117K")
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(time.Now(), 1)}})
	tt.Frame()
	if tt.HasText("缓存数据") {
		t.Fatal("a fresh sample is live")
	}
	session(t, p, tt, "two", "two", remoteHost("two"))
	if tt.HasText("↑42K ↓126K") {
		t.Fatal("another host showed this host's data")
	}
	tt.Key(ui.Cmd, ui.Key1)
	has(t, tt, "↑42K ↓126K") // back on the first host: its last sample, at once
}

// A disconnect is said once in the left column, by the session card: the monitor below it keeps its last
// figures without a line of its own, and says it only when it has nothing to show.
func TestMonitorDoesNotRepeatTheDisconnect(t *testing.T) {
	_, p, tt := fixture(t)
	s := session(t, p, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(time.Now(), 0)}})
	tt.Frame()
	s.Terminal.Close()
	<-s.Terminal.Done()
	tt.Frame()
	has(t, tt, "已断开 · 按回车重新连接", "↑39K ↓117K")
	if exactText(tt, "连接已断开") {
		t.Fatal("the monitor repeats the card")
	}
	empty := session(t, p, tt, "two", "two", remoteHost("two"))
	empty.Terminal.Close()
	<-empty.Terminal.Done()
	tt.Frame()
	if !exactText(tt, "连接已断开") {
		t.Fatal("an empty monitor does not say why", tt.Texts())
	}
}

// A server the probe cannot read (not Linux, a router) fails every sample. That is said in place, not toasted every
// 2 s; after three failures in a row the server is left alone, with a way to turn its monitoring off.
func TestMonitorUnreadableServerStopsSamplingAndCanBeTurnedOff(t *testing.T) {
	_, p, tt := fixture(t)
	host := saveHost(t, p, model.Connection{Name: "router", Host: "router.example", User: "admin"})
	p.events = append(p.events, appui.Event{Message: "saved"}) // a reload, as after any save
	session(t, p, tt, "one", "one", host)
	fail := func(err error, n int) {
		for range n {
			p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Err: err}})
		}
		tt.Frame()
	}
	unsupported := fmt.Errorf("%w: Process exited with status 44", monitor.ErrUnsupported)
	fail(unsupported, 2)
	if !p.watching["one"] || !tt.HasText("正在读取主机状态…") || tt.HasText("无法获取主机状态，仅支持 Linux") {
		t.Fatal("two failures already gave up", p.watching, tt.Texts())
	}
	fail(unsupported, 1)
	has(t, tt, "无法获取主机状态，仅支持 Linux", "关闭状态监控", "重试")
	if p.watching["one"] || tt.HasText("正在读取主机状态…") || tt.HasText("Process exited") {
		t.Fatal("still sampling, or showed the raw error", p.watching, tt.Texts())
	}
	// The 系统信息 tab says the same.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	has(t, tt, "无法获取主机状态，仅支持 Linux")
	// 重试 samples again, and gives up again after three more.
	click(t, tt, "重试")
	tt.Frame()
	if !p.watching["one"] || tt.HasText("关闭状态监控") {
		t.Fatal("retry did not resume", p.watching, tt.Texts())
	}
	fail(errors.New("context deadline exceeded"), 3)
	has(t, tt, "无法获取主机状态，连接超时或无响应")
	// 关闭监控 is saved with the host, and the panel says it is off.
	click(t, tt, "关闭状态监控")
	tt.Frame()
	has(t, tt, "状态监控已关闭")
	if snap, _ := p.Snapshot(); len(snap.Connections) != 1 || snap.Connections[0].Monitor {
		t.Fatal("the switch was not saved", snap.Connections)
	}
	if p.watching["one"] {
		t.Fatal("sampling a host whose monitoring went off")
	}
}

// A good sample ends the count; so does a reconnect, which is a new session.
func TestMonitorFailureCountResets(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	err := errors.New("timeout")
	send := func(session string, e error, n int) {
		for i := range n {
			r := &appui.MonitorResult{Session: session, Err: e}
			if e == nil {
				r.Snapshot = monitorSnapshot(time.Now().Add(time.Duration(i)*time.Second), 0)
			}
			p.events = append(p.events, appui.Event{Monitor: r})
		}
		tt.Frame()
	}
	send("one", err, 2)
	send("one", nil, 1)
	send("one", err, 2)
	if !p.watching["one"] || tt.HasText("关闭状态监控") {
		t.Fatal("failures that were not in a row stopped it")
	}
	send("one", err, 1)
	has(t, tt, "关闭状态监控")
	// The same host, a new session: sampled again, from a clean count.
	session(t, p, tt, "two", "two", remoteHost("one"))
	if !p.watching["two"] || tt.HasText("关闭状态监控") {
		t.Fatal("a reconnected host stayed given up on", p.watching, tt.Texts())
	}
}

// The process and network tabs share the host's samples: they stop with it, and say why.
func TestMonitorToolTabsShowTheFailure(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(time.Now(), 0)}})
	tt.Frame()
	palette(tt, "进程管理器")
	if !p.detailed["one"] {
		t.Fatal("no full probe for the process tab")
	}
	for range 3 {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Err: monitor.ErrUnsupported}})
	}
	tt.Frame()
	tt.Frame()
	has(t, tt, "进程 · one", "无法获取主机状态，仅支持 Linux")
	if p.detailed["one"] || p.watching["one"] || tt.HasText("个进程") {
		t.Fatal("the tab kept sampling or showed old rows", p.detailed, p.watching)
	}
}

func TestMonitorOffStopsSampling(t *testing.T) {
	_, p, tt := fixture(t)
	off := remoteHost("off")
	off.Monitor = false
	session(t, p, tt, "off", "off", off)
	has(t, tt, "状态监控已关闭")
	if p.watching["off"] {
		t.Fatal("sampled a host whose monitoring is off")
	}
	// The saved record decides, so turning it off in the manager takes effect on a tab already open.
	on := saveHost(t, p, model.Connection{Name: "saved", Host: "saved.example", User: "u"})
	session(t, p, tt, "saved", "saved", on)
	if !p.watching["saved"] {
		t.Fatal("a new host is not sampled")
	}
	on.Monitor = false
	if e := p.SaveConnection(on, nil); e != nil {
		t.Fatal(e)
	}
	p.events = append(p.events, appui.Event{Message: "saved"}) // a reload
	tt.Frame()
	tt.Frame()
	if p.watching["saved"] {
		t.Fatal("still sampling after the switch went off")
	}
}

// The left column's network row is every interface at once, in short units, over the graph; a reading opens
// the 状态监控 tab, which has the rest.
func TestMonitorSidebarShowsTheNetworkAndOpensTheTab(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(appMod(), ui.KeyJ) // the workbench folded, so the click is what opens it
	for i := range 4 {
		snap := monitorSnapshot(time.Now().Add(time.Duration(i-4)*time.Second), i)
		snap.Interfaces = map[string]monitor.InterfaceRate{"eth0": {RXPerSecond: 2048, TXPerSecond: 1024, HasDelta: true}, "wg0": {RXPerSecond: 512, TXPerSecond: 256, HasDelta: true}}
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap, Latency: 18 * time.Millisecond}})
		tt.Frame()
		if i == 0 {
			has(t, tt, "正在采集…") // one sample draws no graph yet
		}
	}
	// The graph names its scale, above the recent peak of all interfaces.
	has(t, tt, "↑48K ↓144K", "18 ms", "400.0K/s")
	if tt.HasText("网卡") || tt.HasText("正在采集…") {
		t.Fatal("an interface choice in the column, or the graph still says it is collecting")
	}
	if tt.HasText("最近 4 次采样") {
		t.Fatal("the 状态监控 tab shows before it is asked for")
	}
	click(t, tt, "网络，查看状态监控")
	has(t, tt, "最近 4 次采样") // the 状态监控 tab's history
	tt.Key(appMod(), ui.KeyJ)
	click(t, tt, "内存，查看状态监控")
	has(t, tt, "最近 4 次采样")
}

// A disk other than / shows in the column only once it fills: at 80%, by its mount.
func TestMonitorSidebarShowsAFullDisk(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	snap := monitorSnapshot(time.Now(), 0)
	snap.Disks = append(snap.Disks, monitor.Disk{Device: "/dev/sdb1", Mount: "/data", TotalKB: 100 << 20, UsedKB: 60 << 20, UsedPercent: 60})
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
	tt.Frame()
	if tt.HasText("磁盘 /data") || !exactText(tt, "磁盘") {
		t.Fatal("a calm /data in the column, or no root disk", tt.Texts())
	}
	snap = monitorSnapshot(time.Now().Add(time.Second), 1)
	snap.Disks = append(snap.Disks, monitor.Disk{Device: "/dev/sdb1", Mount: "/data", TotalKB: 100 << 20, UsedKB: 93 << 20, UsedPercent: 93})
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
	tt.Frame()
	has(t, tt, "磁盘", "磁盘 /data", "93%")
}

func TestConnectingTabAppearsOnFirstConnect(t *testing.T) {
	p := newPlatform(t)
	host := saveHost(t, p, model.Connection{Name: "first", Host: "first.example", User: "u"})
	a, tt := start(p)
	click(t, tt, "快速连接")
	tt.Type("first")
	tt.Key(0, ui.KeyEnter)
	has(t, tt, "连接中", "正在连接 first…")
	session(t, p, tt, "one", "first", host)
	if tt.HasText("正在连接 first…") || len(a.Tabs) != 1 {
		t.Fatal("the connecting tab stayed after the session arrived")
	}
}

func TestConnectingTabCancels(t *testing.T) {
	p := newPlatform(t)
	host := saveHost(t, p, model.Connection{Name: "first", Host: "first.example", User: "u"})
	a, tt := start(p)
	connect := func() {
		click(t, tt, "快速连接")
		tt.Type("first")
		tt.Key(0, ui.KeyEnter)
		has(t, tt, "正在连接 first…")
	}
	connect()
	click(t, tt, "取消连接 first") // the tab's close button
	connect()
	tt.Key(0, ui.KeyEscape)
	connect()
	tt.Key(appMod(), ui.KeyW)
	if tt.HasText("正在连接 first…") || len(p.cancelled) != 3 || p.cancelled[2] != host.ID {
		t.Fatal("cancel", p.cancelled, tt.Texts())
	}
	// Closing a tab that is reconnecting stops the reconnect too.
	s := session(t, p, tt, "one", "first", host)
	s.Terminal.Close()
	<-s.Terminal.Done()
	tt.Frame()
	click(t, tt, "重新连接")
	tt.Key(appMod(), ui.KeyW)
	if len(a.Tabs) != 0 || len(p.cancelled) != 4 {
		t.Fatal("reconnect not cancelled", p.cancelled)
	}
}

func TestSendCommandDialogAndHistory(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(appMod(), ui.KeyK)
	tt.Type("发送命令")
	tt.Key(0, ui.KeyEnter)
	tt.Type("echo hi")
	tt.Key(0, ui.KeyEnter)
	snap, _ := p.Snapshot()
	if len(p.sent) != 1 || p.sent[0] != "echo hi" || len(snap.History) != 1 {
		t.Fatal("send", p.sent, snap.History)
	}
	tt.Key(appMod(), ui.KeyK)
	tt.Type("发送命令")
	tt.Key(0, ui.KeyEnter)
	click(t, tt, "echo hi")
	click(t, tt, "发送到全部会话…")
	click(t, tt, "发送到 1 个会话")
	if len(p.sent) != 2 {
		t.Fatal("broadcast", p.sent)
	}
}

func TestFilesDirectoryTreeFollowsAndLists(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(appMod(), ui.KeyJ) // the workbench was hidden: show it, on SFTP
	tt.Key(appMod(), ui.KeyJ)
	listing(p, tt, "one", "/var/log", sftpfs.Entry{Name: "nginx", Path: "/var/log/nginx", Directory: true}, sftpfs.Entry{Name: "syslog", Path: "/var/log/syslog"})
	tt.Frame()
	has(t, tt, "目录 /", "目录 /var", "目录 /var/log", "目录 /var/log/nginx")
	// The open folders above list their subfolders for the tree alone.
	if !slices.Contains(p.listed, "one:/") || !slices.Contains(p.listed, "one:/var") {
		t.Fatal("tree did not list the folders above", p.listed)
	}
	listing(p, tt, "one", "/var", sftpfs.Entry{Name: "lib", Path: "/var/lib", Directory: true}, sftpfs.Entry{Name: "log", Path: "/var/log", Directory: true}, sftpfs.Entry{Name: "x", Path: "/var/x"})
	has(t, tt, "目录 /var/lib", "syslog", "2 项") // the list still shows /var/log
	click(t, tt, "目录 /var/lib")
	if p.listed[len(p.listed)-1] != "one:/var/lib" {
		t.Fatal("tree click", p.listed)
	}
	click(t, tt, "隐藏目录树")
	if tt.HasText("目录 /var/lib") || p.UIState("sftp-tree") != "true" {
		t.Fatal("tree not hidden", p.UIState("sftp-tree"))
	}
	click(t, tt, "显示目录树")
	has(t, tt, "目录 /var/lib")
}

func TestFilesSortFoldersFirstNaturallyAndByHeader(t *testing.T) {
	_, p, tt := fixture(t)
	tt.SetSize(1280, 1400) // every row in view
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/d",
		sftpfs.Entry{Name: "file10", Path: "/d/file10", Size: 1},
		sftpfs.Entry{Name: "zeta", Path: "/d/zeta", Directory: true},
		sftpfs.Entry{Name: "File2", Path: "/d/File2", Size: 9},
		sftpfs.Entry{Name: "alpha", Path: "/d/alpha", Directory: true})
	order := func() string {
		var out []string
		for _, n := range []string{"alpha", "zeta", "File2", "file10"} {
			label := "选择 " + n
			if n == "alpha" || n == "zeta" {
				label = "打开 " + n // the list's row, not the tree's
			}
			r, ok := tt.Find(label)
			if !ok {
				t.Fatal("missing", n)
			}
			out = append(out, fmt.Sprintf("%s@%04.0f", n, r.Y))
		}
		sort.Slice(out, func(i, j int) bool { return out[i][strings.Index(out[i], "@"):] < out[j][strings.Index(out[j], "@"):] })
		for i := range out {
			out[i] = out[i][:strings.Index(out[i], "@")]
		}
		return strings.Join(out, " ")
	}
	if got := order(); got != "alpha zeta File2 file10" {
		t.Fatal("default order", got)
	}
	click(t, tt, "大小")
	tt.Advance(time.Second) // not a double click
	click(t, tt, "大小")      // descending
	if got := order(); got != "zeta alpha File2 file10" {
		t.Fatal("size descending", got)
	}
}

func TestSnippetGroupRenameAndDeleteWithCount(t *testing.T) {
	p := newPlatform(t)
	p.SaveCommand(model.Command{ID: p.NewID(), Name: "a", Group: "运维", Text: "uptime"})
	p.SaveCommand(model.Command{ID: p.NewID(), Name: "b", Group: "运维", Text: "df -h"})
	p.SaveCommand(model.Command{ID: p.NewID(), Name: "c", Group: "其他", Text: "id"})
	_, tt := start(p)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	tt.RightClick("分组 运维")
	if e := tt.ChooseMenuItem("重命名分组"); e != nil {
		t.Fatal(e)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("部署")
	tt.Key(0, ui.KeyEnter)
	snap, _ := p.Snapshot()
	for _, v := range snap.Commands {
		if (v.Group == "部署") != (v.Name != "c") {
			t.Fatal("rename", v)
		}
	}
	tt.RightClick("分组 部署")
	tt.ChooseMenuItem("删除分组…")
	has(t, tt, "分组里的 2 个片段会一起删除，无法恢复。")
	click(t, tt, "删除 2 个片段")
	snap, _ = p.Snapshot()
	if len(snap.Commands) != 1 || snap.Commands[0].Name != "c" {
		t.Fatal("delete group", snap.Commands)
	}
}

func TestRemoteEditorWindowGuardsCloseAndHidesWhenEmpty(t *testing.T) {
	a, p, tt := fixture(t)
	shown, hidden := 0, 0
	a.ShowEditor = func(appui.Window) { shown++ }
	a.HideEditor = func(appui.Window) { hidden++ }
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	session(t, p, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "a=1\n"}}})
	tt.Frame()
	if shown != 0 || !tt.HasText("重新载入") {
		t.Fatal("the editor opens as a tab of the main window", shown)
	}
	click(t, tt, "在新窗口打开")
	if shown != 1 || tt.HasText("重新载入") || tt.HasText("关闭标签页 a.conf") {
		t.Fatal("pop out", shown)
	}
	ed.Frame()
	has(t, ed, "/etc/a.conf", "保存", "重新载入")
	ed.Type("x")
	ed.Frame()
	if a.EditorMayClose(appui.EditorWindow) {
		t.Fatal("closed with unsaved changes")
	}
	ed.Frame()
	has(t, ed, "/etc/a.conf\n修改尚未保存，是否保存更改？")
	click(t, ed, "取消")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("cancel dropped the document")
	}
	a.EditorMayClose(appui.EditorWindow)
	ed.Frame()
	click(t, ed, "全部不保存")
	ed.Frame()
	if a.DirtyDocumentCount() != 0 || hidden != 1 {
		t.Fatal("discard all", a.DirtyDocumentCount(), hidden)
	}
	// The palette offers the editor only while documents are open.
	tt.Key(appMod(), ui.KeyK)
	tt.Type("远程编辑器")
	has(t, tt, "没有结果")
}

// A toast shows in the window whose action raised it: editor actions in the editor
// window (even when their result arrives through the main window's events),
// settings actions in the settings window, everything else in the main window.
func TestToastsShowInTheWindowOfTheirAction(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t), keys: []model.HostKey{{Address: "db.example:22", Fingerprint: "SHA256:abc"}}}
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	a.ShowEditor, a.HideEditor = func(appui.Window) {}, func(appui.Window) {}
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	st := ui.NewTester(a.SettingsView, 880, 1800)
	session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "a=1\n"}}})
	tt.Frame()
	click(t, tt, "在新窗口打开")
	ed.Frame()
	// where says which windows show text. The editor window builds first, as a focused
	// one does, and again after the main window polled the events (the app wakes it).
	where := func(text string) (inMain, inEditor, inSettings bool) {
		ed.Frame()
		st.Frame()
		tt.Frame()
		ed.Frame()
		st.Frame()
		return tt.HasText(text), ed.HasText(text), st.HasText(text)
	}
	expect := func(what, text string, main, editor, settings bool) {
		t.Helper()
		if m, e, s := where(text); m != main || e != editor || s != settings {
			t.Fatalf("%s: shown in main=%v editor=%v settings=%v, want %v %v %v", what, m, e, s, main, editor, settings)
		}
	}

	// The editor's save arrives as an event the main window polls.
	click(t, ed, "保存")
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "a=1\n"}, Saved: true}, Message: "已保存远程文件", ForEditor: true})
	expect("save result", "已保存远程文件", false, true, false)
	// Everything else, whichever window builds first.
	p.events = append(p.events, appui.Event{Message: "外部编辑器已关闭"})
	expect("other event", "外部编辑器已关闭", true, false, false)
	// A toast raised while the editor window builds.
	quoted := p.Preferences()
	quoted.EditorArgs = `--wait "x`
	if e := p.SavePreferences(quoted); e != nil {
		t.Fatal(e)
	}
	a.Prefs = quoted
	click(t, ed, "用外部编辑器打开")
	expect("editor action", "外部编辑器参数引号未闭合", false, true, false)
	ed.Advance(7 * time.Second) // the toast times out
	// An error's details open in the window that showed the error.
	p.events = append(p.events, appui.Event{Message: "dial tcp: connection refused", ForEditor: true})
	expect("editor error", "连接被拒绝：目标端口未开启 SSH 服务", false, true, false)
	click(t, ed, "详情")
	expect("details of an editor error", "dial tcp: connection refused", false, true, false)
	click(t, ed, "关闭")
	// A toast raised while the settings window builds.
	click(t, st, "终端")
	click(t, st, "移除 db.example:22")
	click(t, st, "移除")
	expect("settings action", "已移除 db.example:22 的主机密钥", false, false, true)
	// A reload that fails belongs to the editor too.
	p.events = append(p.events, appui.Event{Message: "reload went wrong", ForEditor: true})
	expect("reload failure", "reload went wrong", false, true, false)
	// With the editor window gone its late results fall back to the main window.
	if !a.EditorMayClose(appui.EditorWindow) {
		t.Fatal("clean editor refused to close")
	}
	p.events = append(p.events, appui.Event{Message: "迟到的结果", ForEditor: true})
	expect("late editor result", "迟到的结果", true, false, false)
}

func TestEditorReloadAsksThePlatformToReload(t *testing.T) {
	a, p, tt := fixture(t)
	a.ShowEditor = func(appui.Window) {}
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	session(t, p, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "a=1\n"}}})
	tt.Frame()
	click(t, tt, "在新窗口打开")
	ed.Frame()
	click(t, ed, "重新载入")
	click(t, ed, "丢弃并重新载入")
	if len(p.reloaded) != 1 || p.reloaded[0] != "/etc/a.conf" || len(p.opened) != 0 {
		t.Fatal("reload", p.reloaded, p.opened)
	}
}

func TestToolTabsGoWithTheirHost(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(time.Now(), 0)}})
	tt.Frame()
	palette(tt, "进程管理器")
	has(t, tt, "进程 · one")
	click(t, tt, "关闭标签页 one")
	click(t, tt, "断开并关闭")
	if tt.HasText("进程 · one") || p.detailed["one"] {
		t.Fatal("the process tab outlived its host", p.detailed)
	}
}

// An upload into the folder shown, or a save of a file in it, lists the folder again once it has ended.
func TestFilesListRefreshesAfterAnUploadOrASave(t *testing.T) {
	a, p, tt := fixture(t)
	a.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{"/tmp/new.txt"}) }
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/dest", sftpfs.Entry{Name: "old.log", Path: "/dest/old.log"})
	click(t, tt, "更多操作")
	click(t, tt, "上传文件…")
	if last := p.queued[len(p.queued)-1]; last.Kind != "upload" || last.Remote != "/dest/new.txt" {
		t.Fatal("upload", p.queued)
	}
	lists := len(p.listed)
	p.jobs = []transfer.Job{{ID: "job", State: "running"}}
	tt.Frame()
	if len(p.listed) != lists {
		t.Fatal("listed again while the upload runs", p.listed)
	}
	p.jobs[0].State = "done"
	tt.Frame()
	if len(p.listed) != lists+1 || p.listed[lists] != "one:/dest" {
		t.Fatal("not listed again after the upload", p.listed)
	}
	tt.Frame()
	if len(p.listed) != lists+1 {
		t.Fatal("listed again for the same upload", p.listed)
	}

	// Saving a file of the folder shown in the editor.
	doc := remoteedit.Document{Path: "/dest/old.log", Text: "a", Hash: "h1"}
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: doc}})
	tt.Frame()
	lists = len(p.listed)
	doc.Text, doc.Hash = "ab", "h2"
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: doc, Saved: true}})
	tt.Frame()
	if len(p.listed) != lists+1 || p.listed[lists] != "one:/dest" {
		t.Fatal("not listed again after the save", p.listed)
	}
	// A file elsewhere does not.
	other := remoteedit.Document{Path: "/etc/x.conf", Text: "x", Hash: "h3"}
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: other}})
	tt.Frame()
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: other, Saved: true}})
	tt.Frame()
	if len(p.listed) != lists+1 {
		t.Fatal("listed for a file of another folder", p.listed)
	}
}
