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
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/storage"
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
	has(t, tt, "监控", "正在读取主机状态…")
	if !p.watching["one"] || p.detailed["one"] {
		t.Fatal("the left column samples lightly", p.watching, p.detailed)
	}
	now := time.Now()
	light := monitorSnapshot(now, 0)
	light.Detail, light.Processes, light.Network = false, nil, nil
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: light}})
	tt.Frame()
	has(t, tt, "CPU", "内存", "磁盘", "20%", "62%", "74%", "↑39K ↓117K")
	// The column keeps to the bars and the network: the rest is the 监控 tab's.
	for _, gone := range []string{"0.42 0.38 0.35", "59.0G / 80.0G", "Ubuntu 24.04 LTS · 4 核 · 运行 12 天", "进程管理器", "网络管理器"} {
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
	// The 监控 tab says the same.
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

// Hosts imported with their monitoring off are turned on from where that is said: once for the host, not per tab.
func TestMonitorTurnsOnForTheHost(t *testing.T) {
	_, p, tt := fixture(t)
	host := model.Connection{ID: "h1", Name: "web", Host: "web.example", User: "u"} // Monitor off
	saveHost(t, p, host)
	p.events = append(p.events, appui.Event{Message: "saved"}) // a reload
	host = savedHost(t, p, "h1")
	session(t, p, tt, "one", "one", host)
	session(t, p, tt, "two", "two", host)
	has(t, tt, "状态监控已关闭")
	if tt.HasText("可在主机设置中开启") || p.watching["two"] {
		t.Fatal("the old hint, or sampled while off", tt.Texts())
	}
	click(t, tt, "开启状态监控") // the left column's: the workbench shows SFTP
	tt.Frame()
	has(t, tt, "已开启此主机的状态监控")
	if !savedHost(t, p, "h1").Monitor || !p.watching["two"] || tt.HasText("状态监控已关闭") {
		t.Fatal("not saved, or not sampled", p.watching, tt.Texts())
	}
	click(t, tt, "one")
	tt.Frame()
	if !p.watching["one"] || tt.HasText("状态监控已关闭") {
		t.Fatal("the host's other tab stayed off", p.watching, tt.Texts())
	}
	session(t, p, tt, "three", "three", savedHost(t, p, "h1"))
	if !p.watching["three"] || tt.HasText("状态监控已关闭") {
		t.Fatal("a later session is off", p.watching, tt.Texts())
	}
}

// A session without a record turns on for itself, and does not claim more. The 监控 tab and the process
// tab have the button too.
func TestMonitorTurnsOnForAnUnsavedSession(t *testing.T) {
	for _, where := range []string{"监控", "进程管理器"} {
		_, p, tt := fixture(t)
		off := remoteHost("off")
		off.Monitor = false
		session(t, p, tt, "off", "off", off)
		palette(tt, where)
		clickLast(t, tt, "开启状态监控")
		tt.Frame()
		has(t, tt, "已开启状态监控，仅本次会话有效")
		if !p.watching["off"] || tt.HasText("状态监控已关闭") || tt.HasText("已开启此主机的状态监控") {
			t.Fatal(where, p.watching, tt.Texts())
		}
		if snap, _ := p.Snapshot(); len(snap.Connections) != 0 {
			t.Fatal(where, "saved a host nobody saved", snap.Connections)
		}
	}
}

// saveFails refuses every save of a host.
type saveFails struct{ *fakePlatform }

func (saveFails) SaveConnection(model.Connection, *string) error { return errors.New("disk full") }

func TestMonitorStaysOffWhenTheSaveFails(t *testing.T) {
	p := newPlatform(t)
	host := saveHost(t, p, model.Connection{ID: "h1", Name: "web", Host: "web.example", User: "u"})
	tt := ui.NewTester(appui.New(saveFails{p}).View, 1280, 800)
	s := session(t, p, tt, "one", "one", host)
	click(t, tt, "开启状态监控")
	tt.Frame()
	has(t, tt, "状态监控已关闭", "开启状态监控", "详情") // the error's toast
	if s.Connection.Monitor || p.watching["one"] || tt.HasText("已开启此主机的状态监控") {
		t.Fatal("claims to be on", p.watching, tt.Texts())
	}
}

// The switch of a host in a read-only space cannot be saved: no button that only fails.
func TestMonitorOffInAReadOnlySpaceHasNoButton(t *testing.T) {
	a, p, tt := fixture(t)
	host := model.Connection{Meta: model.Meta{Scope: "ops"}, ID: "h1", Name: "web", Host: "web.example", User: "u"}
	session(t, p, tt, "one", "one", host)
	a.Data.Connections = []model.Connection{host}
	a.Data.Spaces = []storage.SyncSpace{{ID: "ops", Name: "运维"}}
	tt.Frame()
	has(t, tt, "状态监控已关闭", "只有空间管理员可以开启")
	if tt.HasText("开启状态监控") {
		t.Fatal("offers what the space refuses", tt.Texts())
	}
}

func savedHost(t *testing.T, p *fakePlatform, id string) model.Connection {
	t.Helper()
	snap, e := p.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	for _, cc := range snap.Connections {
		if cc.ID == id {
			return cc
		}
	}
	t.Fatal("no host", id)
	return model.Connection{}
}

// The left column's network row is every interface at first, in short units, over the graph; a reading opens
// the 监控 tab, which has the rest.
func TestMonitorSidebarShowsTheNetworkAndOpensTheTab(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(appMod(), ui.KeyJ) // the workbench folded, so the click is what opens it
	for i := range 4 {
		snap := monitorSnapshot(time.Now().Add(time.Duration(i-4)*time.Second), i)
		snap.Interfaces = map[string]monitor.InterfaceRate{"eth0": {RXPerSecond: 2048, TXPerSecond: 1024, HasDelta: true}, "wg0": {RXPerSecond: 512, TXPerSecond: 256, HasDelta: true}}
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap, Latency: 18 * time.Millisecond}})
		tt.Frame()
	}
	has(t, tt, "↑48K ↓144K", "18 ms")
	if info, _ := tt.Access("网络，选择网卡"); !strings.Contains(info.Description, "峰值 191K/s") { // both ways together
		t.Fatalf("network tooltip %q", info.Description)
	}
	if tt.HasText("网络连接") {
		t.Fatal("the 状态监控 tab shows before it is asked for")
	}
	click(t, tt, "内存，查看监控")
	has(t, tt, "网络连接") // the 监控 tab's
}

// monitorTab opens the 监控 tab at 1280x800 with the left column folded, so what is found is the tab's, on
// samples that edit changes.
func monitorTab(t *testing.T, edit func(*monitor.Snapshot)) *ui.Tester {
	t.Helper()
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	tt.Key(appMod(), ui.KeyB)
	for i := range 4 {
		snap := monitorSnapshot(time.Now().Add(time.Duration(i-4)*2*time.Second), i)
		if edit != nil {
			edit(&snap)
		}
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
	}
	tt.Frame()
	tt.Frame() // laid out at the size the first one found
	return tt
}

func inWindow(t *testing.T, tt *ui.Tester, names ...string) {
	t.Helper()
	for _, name := range names {
		if r, ok := tt.Find(name); !ok || r.H <= 0 || r.Y < 0 || r.Y+r.H > 800 || r.X+r.W > 1280 {
			t.Errorf("%s at %+v (%v), not inside the window", name, r, ok)
		}
	}
}

// All four sections show without scrolling, each named once, their charts level.
func TestMonitorTabFitsAndNamesOnce(t *testing.T) {
	tt := monitorTab(t, nil)
	inWindow(t, tt, "CPU", "内存", "网络", "磁盘", "CPU 曲线", "内存曲线", "网络曲线", "/", "Swap", "进程", "网络连接")
	has(t, tt, "29%", "50%", "10%", "↓ 144K/s", "↑ 48K/s", "74%", "负载 0.42 0.38 0.35")
	for _, name := range []string{"CPU", "内存", "网络", "磁盘", "Swap"} {
		n := 0
		for _, s := range tt.Texts() {
			if s == name {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s is named %d times in %q", name, n, tt.Texts())
		}
	}
	if tt.HasText("次采样") || tt.HasText("· %") {
		t.Error("the old titles", tt.Texts())
	}
	cpu, _ := tt.Find("CPU 曲线")
	for _, other := range []string{"内存曲线", "网络曲线"} {
		if r, _ := tt.Find(other); r.Y != cpu.Y || r.H != cpu.H {
			t.Errorf("%s at %+v, CPU's at %+v", other, r, cpu)
		}
	}
}

func TestMonitorTabWithoutSwapHasNoSwapLine(t *testing.T) {
	if tt := monitorTab(t, func(s *monitor.Snapshot) { s.SwapTotal, s.SwapFree = 0, 0 }); tt.HasText("Swap") {
		t.Fatal(tt.Texts())
	}
}

// Many mounts scroll in their own column: the charts stay where they are.
func TestMonitorTabKeepsTheChartsBesideManyMounts(t *testing.T) {
	few := monitorTab(t, nil)
	many := monitorTab(t, func(s *monitor.Snapshot) {
		for i := range 29 {
			s.Disks = append(s.Disks, monitor.Disk{Device: fmt.Sprint("/dev/vd", i), Mount: fmt.Sprintf("/mnt/%02d", i), TotalKB: 100 << 20, UsedKB: 10 << 20, UsedPercent: 10})
		}
	})
	inWindow(t, many, "CPU 曲线", "内存曲线", "网络曲线", "Swap", "/")
	a, _ := few.Find("CPU 曲线")
	if b, _ := many.Find("CPU 曲线"); a != b {
		t.Fatalf("30 mounts moved the chart from %+v to %+v", a, b)
	}
}

// However many disks there are and whatever the panel's width, the section keeps its height and scrolls: the
// charts keep theirs.
func TestMonitorTabLimitsTheDisks(t *testing.T) {
	for _, width := range []int{1280, 980, 600, 420} {
		var section, plot ui.Rect
		for _, n := range []int{6, 40, 500} {
			for _, long := range []bool{false, true} {
				tt := monitorTab(t, func(s *monitor.Snapshot) { s.Disks = disks(n-1, long) })
				tt.SetSize(width, 800)
				tt.Frame()
				if width < 720 { // two rows of sections, or four: the disks are the last
					tt.Scroll(60, 700, 0, 1e6)
				}
				tt.Frame()
				list, ok := tt.Find("磁盘列表")
				chart, _ := tt.Find("CPU 曲线")
				if !ok || list.H < 72 || section != (ui.Rect{}) && (list != section || chart != plot) {
					t.Errorf("%d wide, %d disks: the list at %+v, was %+v; the chart at %+v, was %+v", width, n, list, section, chart, plot)
				}
				section, plot = list, chart
				if !exactText(tt, "磁盘") || !exactText(tt, fmt.Sprint(n)) {
					t.Errorf("%d wide, %d disks: no count", width, n)
				}
				if drawn := drawnDisks(tt); drawn > 12 {
					t.Errorf("%d wide, %d disks: %d drawn", width, n, drawn)
				}
			}
		}
	}
}

// The tab's figures are the left column's preference; both forms fit the narrowest of four columns.
func TestMonitorTabFigureTogglesUsage(t *testing.T) {
	tt := monitorTab(t, func(s *monitor.Snapshot) { s.MemoryTotal, s.MemoryAvailable = 126<<30, 25<<30 })
	click(t, tt, "Swap，显示用量")
	tt.SetSize(900, 800)
	tt.Frame()
	tt.Frame()
	has(t, tt, "101.0G / 126.0G", "205.0M / 2.0G", "59.0G / 80.0G")
	name, _ := tt.Find("内存")
	figure, _ := tt.Find("101.0G / 126.0G")
	plot, _ := tt.Find("内存曲线")
	if figure.X < name.X+name.W || figure.X+figure.W > plot.X+plot.W+.5 {
		t.Error("the figure at", figure, "between the name at", name, "and the chart's end at", plot)
	}
	click(t, tt, "/，显示百分比")
	tt.Frame()
	has(t, tt, "74%", "10%")
}

func TestMonitorTabInterfaceChoice(t *testing.T) {
	tt := monitorTab(t, nil)
	click(t, tt, "网卡")
	click(t, tt, "docker0")
	tt.Frame()
	has(t, tt, "↓ 1.5K/s", "↑ 800B/s")
	if tt.HasText("↓ 144K/s") {
		t.Fatal("still every interface", tt.Texts())
	}
}

// A long interface name is cut at the narrowest section, before the rate.
func TestMonitorTabLongInterfaceLeavesTheRate(t *testing.T) {
	tt := monitorTab(t, func(s *monitor.Snapshot) {
		s.Interfaces["veth0123456789a"] = monitor.InterfaceRate{RXPerSecond: 214 * 1024, TXPerSecond: 800, HasDelta: true}
	})
	click(t, tt, "网卡")
	click(t, tt, "veth0123456789a")
	tt.SetSize(820, 800)
	tt.Frame()
	tt.Frame()
	choice, _ := tt.Find("网卡")
	rate, ok := tt.Find("↓ 214K/s")
	if !ok || choice.X+choice.W > rate.X {
		t.Fatal("the choice at", choice, "over the rate at", rate)
	}
}

func TestMonitorTabOpensTheTools(t *testing.T) {
	for button, want := range map[string]string{"进程": "nginx: worker process", "网络连接": "tcp 已建立"} {
		tt := monitorTab(t, nil)
		click(t, tt, button)
		tt.Frame()
		has(t, tt, want)
	}
}

// Every row of the left column keeps its content while the pointer is over it: the hover tint once covered the
// readings. The accessibility tree cannot tell, so this counts the row's painted pixels.
func TestSidebarRowsKeepTheirContentWhenHovered(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	for i := range 6 {
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: monitorSnapshot(time.Now().Add(time.Duration(i-6)*2*time.Second), i), Latency: time.Duration(18+i) * time.Millisecond}})
	}
	tt.Frame()
	ink := func(r ui.Rect) (n int, ground ui.Color) {
		img := tt.Image()                                       // rendered anew on each call
		ground = opaque(img.RGBAAt(int(r.X+2), int(r.Y+r.H/2))) // inside the row's own padding
		for y := r.Y; y < r.Y+r.H; y++ {
			for x := r.X + 4; x < r.X+r.W-4; x++ {
				if kit.Contrast(opaque(img.RGBAAt(int(x), int(y))), ground) > 1.5 {
					n++
				}
			}
		}
		return n, ground
	}
	var tint ui.Color
	for _, row := range []string{"CPU，查看监控", "内存，查看监控", "Swap，查看监控", "磁盘，查看监控", "网络，选择网卡", "延迟 23 ms，点击路由追踪"} {
		r, ok := tt.Find(row)
		if !ok {
			t.Fatal("no row", row, tt.Texts())
		}
		tt.Move(640, 300)
		tt.Frame()
		rest, ground := ink(r)
		tt.Move(r.X+r.W/2, r.Y+r.H/2)
		tt.Frame()
		hovered, over := ink(r)
		if rest < 100 || hovered < rest*8/10 {
			t.Errorf("%s: %d pixels of content at rest, %d hovered", row, rest, hovered)
		}
		if over == ground || tint != (ui.Color{}) && over != tint {
			t.Errorf("%s: hovered on %v, at rest on %v, the rows above on %v", row, over, ground, tint)
		}
		tint = over
	}
}

// disks are n mounts beside the root: on short paths, or on ones of 80 characters that differ at their ends.
func disks(n int, long bool) []monitor.Disk {
	out := monitorSnapshot(time.Now(), 0).Disks
	for i := range n {
		out = append(out, monitor.Disk{Device: fmt.Sprint("/dev/vd", i), Mount: mount(i, long), TotalKB: 500 << 20, UsedKB: 50 << 20, AvailableKB: 450 << 20, UsedPercent: 10})
	}
	return out
}

func mount(i int, long bool) string {
	if long {
		return "/srv/" + strings.Repeat("storage-", 9) + fmt.Sprintf("%03d", i)
	}
	return fmt.Sprintf("/srv/%03d", i)
}

// drawnDisks is how many of disks have a figure to click.
func drawnDisks(tt *ui.Tester) (n int) {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "/srv/") && strings.HasSuffix(s, "，显示用量") {
			n++
		}
	}
	return n
}

// sidebar is a connected host's left column with the workbench folded, on a sample that edit changes.
func sidebar(t *testing.T, edit func(*monitor.Snapshot)) (*appui.App, *fakePlatform, *ui.Tester) {
	t.Helper()
	a, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(appMod(), ui.KeyJ)
	snap := monitorSnapshot(time.Now(), 0)
	if edit != nil {
		edit(&snap)
	}
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
	tt.Frame()
	tt.Frame()
	return a, p, tt
}

func TestSidebarSwapRow(t *testing.T) {
	_, _, tt := sidebar(t, nil)
	mem, _ := tt.Find("内存，查看监控")
	swap, ok := tt.Find("Swap，查看监控")
	if !ok || swap.Y <= mem.Y || swap.Y > mem.Y+mem.H+4 || swap.H != mem.H {
		t.Fatal("no Swap row right after 内存", mem, swap, tt.Texts())
	}
	if _, _, tt = sidebar(t, func(s *monitor.Snapshot) { s.SwapTotal, s.SwapFree = 0, 0 }); tt.HasText("Swap") {
		t.Fatal("a Swap row without swap", tt.Texts())
	}
}

// Every disk is at the column's bottom edge; a long mount leaves its figure whole.
func TestSidebarListsTheDisksAtTheBottom(t *testing.T) {
	_, _, tt := sidebar(t, func(s *monitor.Snapshot) { s.Disks = disks(1, true) })
	ping, _ := tt.Find("延迟 —，点击路由追踪")
	for _, name := range []string{"/", mount(0, true)} {
		r, ok := tt.Find(name + "，查看监控")
		if !ok || r.Y < ping.Y+ping.H || r.X+r.W > 240 {
			t.Error(name, r, ok)
		}
	}
	figure, _ := tt.Find("10%")
	root, _ := tt.Find("74%")
	if figure.X+figure.W != root.X+root.W || figure.W != root.W {
		t.Error("the figures do not line up", figure, root)
	}
}

// However many disks there are, the group is about five rows high, draws what it shows and says how many.
func TestSidebarLimitsTheDisks(t *testing.T) {
	var first ui.Rect
	for _, long := range []bool{false, true} {
		for _, n := range []int{6, 40, 500} {
			_, _, tt := sidebar(t, func(s *monitor.Snapshot) { s.Disks = disks(n-1, long) })
			list, ok := tt.Find("磁盘列表")
			if first == (ui.Rect{}) {
				first = list
			}
			if !ok || list != first || list.H > 220 || list.Y+list.H > 800 {
				t.Errorf("%d disks: the list at %+v, first at %+v", n, list, first)
			}
			if drawn := drawnDisks(tt); drawn > 12 {
				t.Errorf("%d disks: %d drawn", n, drawn)
			}
			has(t, tt, fmt.Sprintf("磁盘  %d", n), "延迟")
			tt.Scroll(list.X+50, list.Y+50, 0, 1e6)
			tt.Frame()
			has(t, tt, mount(n-2, long))
		}
	}
}

func TestSidebarHidesTheDisksWithTheReadings(t *testing.T) {
	a, _, tt := sidebar(t, nil)
	has(t, tt, "磁盘")
	a.Tabs[0].Connection.Monitor = false
	for i := range a.Data.Connections {
		a.Data.Connections[i].Monitor = false
	}
	tt.Frame()
	has(t, tt, "状态监控已关闭")
	if exactText(tt, "磁盘") {
		t.Fatal("disks without readings", tt.Texts())
	}
}

// A click on a figure switches every reading's form and is saved; beside it, the row opens the 监控 tab.
func TestSidebarFigureTogglesUsage(t *testing.T) {
	a, p, tt := sidebar(t, func(s *monitor.Snapshot) { s.Disks = disks(1, false) })
	use := []string{"5.0G / 8.0G", "205.0M / 2.0G", "59.0G / 80.0G", "50.0G / 500.0G"}
	click(t, tt, "Swap，显示用量")
	tt.Frame()
	has(t, tt, append(use, "20%")...) // the CPU has no other form
	if exactText(tt, "62%") || !a.Prefs.MonitorUsage || !p.Preferences().MonitorUsage || tt.HasText("网络连接") {
		t.Fatal("not switched, not saved, or the tab opened", tt.Texts())
	}
	click(t, tt, "/，显示百分比")
	tt.Frame()
	has(t, tt, "62%", "10%", "74%")
	if exactText(tt, use[0]) || p.Preferences().MonitorUsage {
		t.Fatal("not switched back", tt.Texts())
	}
	b, _ := tt.Find("内存，显示用量")
	tt.ClickAt(b.X-6, b.Y+b.H/2)
	tt.Frame()
	has(t, tt, "网络连接")
	if a.Prefs.MonitorUsage {
		t.Fatal("a click beside the figure switched it")
	}
}

// The figure's hover tint does not cover it: hovered, it is as much ink as at rest.
func TestFiguresStayPaintedWhenHovered(t *testing.T) {
	_, _, column := sidebar(t, nil)
	for _, tt := range []*ui.Tester{column, monitorTab(t, nil)} {
		for _, name := range []string{"内存，显示用量", "Swap，显示用量"} {
			r, ok := tt.Find(name)
			if !ok {
				t.Fatal("no", name, tt.Texts())
			}
			ink := func() (n int, ground ui.Color) {
				img := tt.Image()
				ground = opaque(img.RGBAAt(int(r.X+3), int(r.Y+r.H/2)))
				for y := r.Y + 1; y < r.Y+r.H-1; y++ {
					for x := r.X + 3; x < r.X+r.W-3; x++ {
						if kit.Contrast(opaque(img.RGBAAt(int(x), int(y))), ground) > 1.5 {
							n++
						}
					}
				}
				return n, ground
			}
			tt.Move(640, 300)
			rest, ground := ink()
			tt.Move(r.X+r.W/2, r.Y+r.H/2)
			tt.Frame()
			hovered, over := ink()
			if rest < 20 || hovered < rest*8/10 || over == ground {
				t.Errorf("%s: %d pixels at rest on %v, %d hovered on %v", name, rest, ground, hovered, over)
			}
		}
	}
}

// The row's menu and the 监控 tab's select are one choice, kept per host.
func TestSidebarNetworkChoosesTheInterface(t *testing.T) {
	a, p, tt := sidebar(t, nil)
	session(t, p, tt, "two", "two", remoteHost("two"))
	p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "two", Snapshot: monitorSnapshot(time.Now(), 0)}})
	a.Active = 0
	tt.Frame()
	has(t, tt, "↑39K ↓117K")
	click(t, tt, "网络，选择网卡")
	if got := tt.Menu(); !slices.Equal(got, []string{"全部网卡", "docker0", "eth0"}) {
		t.Fatal(got)
	}
	if e := tt.ChooseMenuItem("docker0"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	has(t, tt, "网络 docker0", "↑800B ↓1.5K")
	if tt.HasText("网络连接") {
		t.Fatal("the menu opened the tab")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyM)
	tt.Frame()
	has(t, tt, "↓ 1.5K/s")
	click(t, tt, "网卡")
	click(t, tt, "eth0")
	tt.Frame()
	has(t, tt, "网络 eth0", "↑39K ↓117K")
	a.Active = 1
	tt.Frame()
	tt.Frame()
	if tt.HasText("网络 eth0") {
		t.Fatal("the other host took the choice", tt.Texts())
	}
}

func TestSidebarNetworkWithOneInterfaceOpensTheTab(t *testing.T) {
	_, _, tt := sidebar(t, func(s *monitor.Snapshot) { delete(s.Interfaces, "docker0") })
	click(t, tt, "网络，查看监控")
	tt.Frame()
	has(t, tt, "网络连接")
}

// Dozens of interfaces are a menu that stays in the window and scrolls to the last.
func TestSidebarNetworkMenuFitsTheWindow(t *testing.T) {
	_, _, tt := sidebar(t, func(s *monitor.Snapshot) {
		for i := range 60 {
			s.Interfaces[fmt.Sprintf("veth%02d", i)] = monitor.InterfaceRate{RXPerSecond: 2048, TXPerSecond: 1024, HasDelta: true}
		}
	})
	click(t, tt, "网络，选择网卡")
	tt.Frame()
	first, _ := tt.Find("docker0")
	if first.Y < 0 {
		t.Fatal("the menu starts above the window", first)
	}
	tt.Scroll(first.X+5, first.Y+5, 0, 1e6)
	tt.Frame()
	last, ok := tt.Find("veth59")
	if !ok || last.Y+last.H > 800 {
		t.Fatal("the last one is out of reach", last, ok)
	}
	tt.ClickAt(last.X+5, last.Y+last.H/2)
	tt.Frame()
	has(t, tt, "网络 veth59", "↑1.0K ↓2.0K")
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
	p := newPlatform(t)
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	a.ShowEditor, a.HideEditor = func(appui.Window) {}, func(appui.Window) {}
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	st := ui.NewTester(a.SettingsView, 880, 1800)
	session(t, p, tt, "one", "one", remoteHost("one"))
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
	quoted.EditorCommand, quoted.EditorArgs = "/opt/ed/bin/ed", `--wait "x`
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
	click(t, st, "Agent")
	click(t, st, "应用黑名单")
	expect("settings action", "已应用黑名单", false, false, true)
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
