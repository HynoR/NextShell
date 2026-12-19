package appui_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

type servicesPlatform struct {
	*fakePlatform
	sync      appui.SyncOverview
	agent     appui.AgentOverview
	signIns   []string
	kept      bool
	signOuts  int
	responses []bool
	connects  int
	diagnosed string
	cancelled bool
	auto      agent.AutoApproval
	autoSet   []time.Duration
	pins      []string
	certReads []string

	browserSignIns  []string // server and pin
	browserCancels  int
	browserReopened int
	tickets         []string
}

func (p *servicesPlatform) SyncBrowserSignIn(server, pin string) {
	p.browserSignIns = append(p.browserSignIns, server+" "+pin)
	p.sync.Browser = appui.BrowserSignIn{Server: server, State: appui.BrowserWaiting}
}
func (p *servicesPlatform) SyncBrowserCancel() bool {
	on := p.sync.Browser.State != ""
	if on {
		p.browserCancels++
	}
	p.sync.Browser = appui.BrowserSignIn{}
	return on
}
func (p *servicesPlatform) SyncBrowserReopen() { p.browserReopened++ }
func (p *servicesPlatform) SyncBrowserTicket(ticket string) error {
	if len(strings.TrimSpace(ticket)) != 43 {
		return errors.New("登录码不完整，请重新复制")
	}
	p.tickets = append(p.tickets, ticket)
	p.sync.Browser.State = appui.BrowserExchanging
	return nil
}

func (p *servicesPlatform) SyncOverview() appui.SyncOverview   { return p.sync }
func (p *servicesPlatform) AgentOverview() appui.AgentOverview { return p.agent }
func (p *servicesPlatform) SyncSignIn(server, pin, user, password, otp string) {
	p.signIns = append(p.signIns, server+" "+user+" "+password)
	p.pins = append(p.pins, pin)
	// As the platform: the way a server takes stays known, the rest of the last browser sign-in goes.
	b := appui.BrowserSignIn{Server: server, Only: p.sync.Browser.Only}
	if b.Only == "" || p.sync.Browser.Server != server {
		b = appui.BrowserSignIn{}
	}
	p.sync.Browser = b
}
func (p *servicesPlatform) SyncReadCertificate(server string) {
	p.certReads = append(p.certReads, server)
}
func (p *servicesPlatform) SyncSignOut(keep bool) { p.signOuts++; p.kept = keep }
func (p *servicesPlatform) SyncNow()              { p.connects++ }
func (p *servicesPlatform) AgentRespond(id string, approve bool) {
	p.responses = append(p.responses, approve)
	p.agent.Pending = nil
}
func (p *servicesPlatform) Diagnose(kind, target string) string {
	p.diagnosed = kind + " " + target
	return "current"
}
func (p *servicesPlatform) CancelDiagnostic() { p.cancelled = true }
func (p *servicesPlatform) AgentAutoApprove(d time.Duration) error {
	p.autoSet = append(p.autoSet, d)
	switch {
	case d == 0:
		p.auto = agent.AutoApproval{}
	case d == agent.UntilExit:
		p.auto = agent.AutoApproval{On: true, UntilExit: true}
	case d == agent.Always:
		p.auto = agent.AutoApproval{On: true, UntilExit: true, Always: true}
	default:
		p.auto = agent.AutoApproval{On: true, Expires: time.Now().Add(d)}
	}
	return nil
}
func (p *servicesPlatform) AgentAutoApproval() agent.AutoApproval { return p.auto }
func (p *servicesPlatform) MCPConfigPath() (string, error)        { return "/cfg/NextShell-v2/mcp.json", nil }

func TestAgentAutoApproveSettingAndStatusIndicator(t *testing.T) {
	a, p, tt, st := settingsFixture(t)
	p.agent.URL = "http://127.0.0.1:7801/mcp" // auto-approval is offered while the service runs
	shown := 0
	a.ShowSettings = func() { shown++ }
	click(t, st, "Agent")
	has(t, st, "/cfg/NextShell-v2/mcp.json", "供 Claude Code 等客户端读取")
	click(t, st, "15 分钟")
	if len(p.autoSet) != 1 || p.autoSet[0] != 15*time.Minute {
		t.Fatal(p.autoSet)
	}
	has(t, st, "自动批准中 · 剩余 15 分钟")
	tt.Frame()
	has(t, tt, "自动批准中 · 剩余 15 分钟")
	click(t, tt, "自动批准中")
	if shown != 1 {
		t.Fatal("indicator did not open the Agent settings")
	}
	click(t, st, "直到退出")
	has(t, st, "自动批准中 · 直到退出")
	// Turning it off elsewhere (emergency stop, MCP off) shows at once.
	p.auto = agent.AutoApproval{}
	tt.Frame()
	st.Frame()
	if tt.HasText("自动批准中") || st.HasText("自动批准中") {
		t.Fatal("indicator outlived auto-approval")
	}
	click(t, st, "1 小时")
	click(t, st, "关闭")
	if p.autoSet[len(p.autoSet)-1] != 0 {
		t.Fatal(p.autoSet)
	}
	// The indicator says where a click goes, and its menu turns it off in place.
	click(t, st, "15 分钟")
	tt.Frame()
	hover(t, tt, "自动批准中")
	has(t, tt, "点击打开 Agent 设置")
	if e := tt.RightClick("自动批准中"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("立即关闭自动批准"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	if p.autoSet[len(p.autoSet)-1] != 0 || tt.HasText("自动批准中") {
		t.Fatal("quick off", p.autoSet)
	}
	has(t, tt, "已关闭自动批准")
}

// 执行方式 sticks: the settings window saves its draft whole, which must not put 前台 back. 始终 warns first.
func TestAgentExecModeSticksAndAlwaysAsksFirst(t *testing.T) {
	a, p, _, st := settingsFixture(t)
	p.agent.URL = "http://127.0.0.1:7801/mcp" // auto-approval is offered while the service runs
	click(t, st, "Agent")
	click(t, st, "后台")
	for range 3 {
		st.Frame()
	}
	if a.Prefs.AgentExec != model.AgentExecBackground {
		t.Fatalf("执行方式 went back to %q", a.Prefs.AgentExec)
	}
	has(t, st, "在单独的通道里静默执行")
	click(t, st, "始终")
	has(t, st, "始终自动批准？")
	if len(p.autoSet) != 0 {
		t.Fatal("始终 turned on before the warning was answered", p.autoSet)
	}
	click(t, st, "取消")
	if len(p.autoSet) != 0 || st.HasText("自动批准中") {
		t.Fatal("取消 turned it on", p.autoSet)
	}
	click(t, st, "始终")
	click(t, st, "始终开启")
	if len(p.autoSet) != 1 || p.autoSet[0] != agent.Always {
		t.Fatal(p.autoSet)
	}
	has(t, st, "自动批准中 · 始终 · 每次启动都会自动开启")
}

// flip clicks the switch named label.
func flip(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleSwitch, label)
	if !ok {
		t.Fatal("no switch", label)
	}
	b := info.Bounds
	tt.ClickAt(b.X+b.W/2, b.Y+b.H/2)
}

func settingsFixture(t *testing.T) (*appui.App, *servicesPlatform, *ui.Tester, *ui.Tester) {
	base := newPlatform(t)
	p := &servicesPlatform{fakePlatform: base}
	a := appui.New(p)
	return a, p, ui.NewTester(a.View, 1280, 800), ui.NewTester(a.SettingsView, 880, 1800)
}

func TestSettingsApplyInstantlyAndPersist(t *testing.T) {
	a, p, tt, st := settingsFixture(t)
	s := session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	_ = s
	click(t, st, "终端")
	click(t, st, "字号")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("18")
	if got := p.Preferences().FontSize; got != 18 {
		t.Fatal("font size not applied", got)
	}
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("99")
	has(t, st, "须为 10–24 的整数")
	if p.Preferences().FontSize != 18 {
		t.Fatal("invalid value saved")
	}
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("16")
	flip(t, st, "光标闪烁")
	click(t, st, "竖线")
	click(t, st, "窗口行为")
	click(t, st, "深色")
	got := p.Preferences()
	if got.FontSize != 16 || got.CursorBlink || got.Cursor != "bar" || got.Appearance != "深色" {
		t.Fatal("not persisted", got)
	}
	click(t, st, "终端")
	click(t, st, "默认间隔（秒）")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("2")
	has(t, st, "须为 5–600 的整数")
	st.Type("0")
	if p.Preferences().KeepaliveSeconds != 20 {
		t.Fatal("keepalive", p.Preferences().KeepaliveSeconds)
	}
	// The palette's appearance toggle and the settings window share one state.
	tt.Key(appMod(), ui.KeyK)
	tt.Type("切换深浅色")
	tt.Key(0, ui.KeyEnter)
	st.Frame()
	if p.Preferences().Appearance != "浅色" || a.Prefs.Appearance != "浅色" {
		t.Fatal("toggle", p.Preferences().Appearance)
	}
	click(t, st, "关于")
	click(t, st, "恢复默认设置…")
	click(t, st, "恢复默认")
	st.Frame()
	if p.Preferences() != model.DefaultPreferences() {
		t.Fatal("reset", p.Preferences())
	}
	// A fresh app reads the saved preferences.
	if appui.New(p).Prefs != p.Preferences() {
		t.Fatal("reload")
	}
}

func TestManagerKeysAndProxies(t *testing.T) {
	p := newPlatform(t)
	a, _ := start(p)
	mt := manager(a)
	click(t, mt, "密钥")
	click(t, mt, "生成密钥…")
	pmClickField(t, mt, "名称")
	mt.Type("ui-key")
	clickLast(t, mt, "生成密钥")
	snap, _ := p.Snapshot()
	if len(snap.Keys) != 1 || snap.Keys[0].Name != "ui-key" || snap.Keys[0].Private != "" {
		t.Fatal(snap.Keys)
	}
	has(t, mt, "ed25519", "被引用（0）", "复制公钥", "替换私钥…")
	dblclick(t, mt, "密钥名称 ui-key")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Type("renamed")
	mt.Key(0, ui.KeyEnter)
	snap, _ = p.Snapshot()
	if snap.Keys[0].Name != "renamed" {
		t.Fatal("rename", snap.Keys[0].Name)
	}
	click(t, mt, "删除")
	click(t, mt, "删除密钥")
	snap, _ = p.Snapshot()
	if len(snap.Keys) != 0 {
		t.Fatal("key not deleted")
	}

	click(t, mt, "代理")
	click(t, mt, "新建代理…")
	pmClickField(t, mt, "名称")
	mt.Type("socks")
	pmClickField(t, mt, "地址")
	mt.Type("127.0.0.1")
	click(t, mt, "密码")
	mt.Type("secret")
	click(t, mt, "保存代理")
	snap, _ = p.Snapshot()
	if len(snap.Proxies) != 1 || snap.Proxies[0].Port != 1080 || snap.Proxies[0].Password != "" {
		t.Fatal(snap.Proxies)
	}
	click(t, mt, "socks")
	click(t, mt, "删除")
	click(t, mt, "删除代理")
	snap, _ = p.Snapshot()
	if len(snap.Proxies) != 0 {
		t.Fatal("proxy not deleted")
	}
	// Settings only point to the manager.
	st := ui.NewTester(a.SettingsView, 880, 1800)
	click(t, st, "终端")
	click(t, st, "管理凭据")
	mt.Frame()
	if p.managerShown == 0 || !mt.HasText("新建凭据…") {
		t.Fatal("settings link")
	}
}

func TestSyncSignInSignOutAndAgentConsent(t *testing.T) {
	a, p, tt, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "改用密码登录")
	for label, text := range map[string]string{"服务器地址": "https://panel.example.com", "用户名": "alice", "密码": "hunter2-secret"} {
		click(t, st, label)
		st.Type(text)
	}
	click(t, st, "登录")
	if len(p.signIns) != 1 || p.signIns[0] != "https://panel.example.com alice hunter2-secret" {
		t.Fatal("sign-in", p.signIns)
	}
	if strings.Contains(strings.Join(st.Texts(), " "), "hunter2-secret") {
		t.Fatal("the password stayed in the form")
	}
	p.sync = appui.SyncOverview{SignedIn: true, Server: "https://panel.example.com", User: "alice", Role: "member", State: "idle", ConflictCopies: 1,
		Spaces: []storage.SyncSpace{{ID: "p", Name: "私人", Personal: true, Writable: true}, {ID: "s", Name: "运维", Writable: false}}}
	p.events = append(p.events, appui.Event{Synced: true})
	tt.Frame()
	has(t, tt, "同步冲突")
	st.Frame()
	has(t, st, "alice @ https://panel.example.com", "同步的主机", "冲突副本")
	if st.HasText("运维") || st.HasText("全选") {
		t.Fatal("the settings still choose what syncs", st.Texts())
	}
	opened := 0
	a.ShowManager = func() { opened++ }
	if click(t, st, "打开主机管理器"); opened != 1 {
		t.Fatal("the manager did not open")
	}
	click(t, st, "立即同步")
	if p.connects != 1 {
		t.Fatal("sync now")
	}
	click(t, st, "退出登录…")
	if p.signOuts != 0 {
		t.Fatal("signed out without confirmation")
	}
	has(t, st, "在本机保留一份个人空间的主机", "共享空间会从这台设备移除")
	click(t, st, "退出登录")
	if p.signOuts != 1 || !p.kept {
		t.Fatal("confirmed sign-out not sent, or without the copy it offers by default", p.signOuts, p.kept)
	}
	click(t, st, "退出登录…")
	click(t, st, "在本机保留一份个人空间的主机")
	has(t, st, "还没同步的修改会丢失")
	click(t, st, "退出登录")
	if p.signOuts != 2 || p.kept {
		t.Fatal("signed out keeping a copy not wanted", p.signOuts, p.kept)
	}
	for _, approve := range []bool{true, false} {
		p.agent = appui.AgentOverview{Pending: []agent.Pending{{ID: "r", Client: "client", Tool: "exec", Target: "s", Summary: "pwd", ExpiresAt: time.Now().Add(time.Minute)}}}
		tt.Frame()
		has(t, tt, "Agent 待批准 1")
		click(t, tt, "Agent 待批准 1") // the folded activity column opens on the request
		label := map[bool]string{true: "批准", false: "拒绝"}[approve]
		click(t, tt, label)
		click(t, tt, "收起活动栏")
		if p.responses[len(p.responses)-1] != approve || len(p.sent) != 0 {
			t.Fatal("consent", p.responses)
		}
	}
}

// Every build offers cloud sync, signed in or not: in the settings, the palette and the manager.
func TestCloudSyncIsAlwaysReachable(t *testing.T) {
	p := &servicesPlatform{fakePlatform: newPlatform(t)}
	a := appui.New(p)
	a.ShowSettings = func() { p.settingsShown++ }
	tt, st, mt := ui.NewTester(a.View, 1280, 800), ui.NewTester(a.SettingsView, 880, 1800), ui.NewTester(a.ManagerView, 1100, 700)
	click(t, st, "云同步")
	has(t, st, "登录同步服务器")
	has(t, mt, "登录以同步…")
	tt.Key(appMod(), ui.KeyK)
	tt.Type("云同步")
	tt.Key(0, ui.KeyEnter)
	if p.settingsShown != 1 {
		t.Fatalf("palette action opened the settings %d times", p.settingsShown)
	}
}

func TestRouteTraceDrawerFromThePingCard(t *testing.T) {
	a, p, tt, st := settingsFixture(t)
	shown := 0
	a.ShowSettings = func() { shown++ }
	click(t, st, "网络工具")
	has(t, st, "nexttrace 程序")
	if st.HasText("Ping") {
		t.Fatal("settings keep only the nexttrace path")
	}
	session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	has(t, tt, "PING 延迟")
	click(t, tt, "PING 延迟 —，点击路由追踪")
	if p.diagnosed != "traceroute one.example" {
		t.Fatal(p.diagnosed)
	}
	has(t, tt, "路由追踪 · one", "正在追踪路由…")
	p.events = append(p.events, appui.Event{Diagnostic: &appui.DiagnosticResult{ID: "stale", Text: "old"}})
	tt.Frame()
	if tt.HasText("old") {
		t.Fatal("stale result shown")
	}
	p.events = append(p.events, appui.Event{Diagnostic: &appui.DiagnosticResult{ID: "current", Kind: "traceroute", Text: "1  10.0.0.1  1.2 ms\n错误：exec: \"nexttrace\": executable file not found in $PATH"}})
	tt.Frame()
	has(t, tt, "未找到 nexttrace", "打开设置")
	click(t, tt, "打开设置")
	if shown != 1 {
		t.Fatal("did not open the settings")
	}
	click(t, tt, "关闭路由追踪")
	if tt.HasText("路由追踪 · one") || !p.cancelled {
		t.Fatal("drawer stayed open, or the trace was not stopped")
	}

	// nexttrace's --raw lines, one per probe, show as one row per hop.
	click(t, tt, "PING 延迟 —，点击路由追踪")
	raw := "NextTrace v1.7.6\n10.0.0.2 -> 10.0.0.1, 30 hops max, 28 byte packets, ICMP mode\n" +
		"1|*||||||\n1|*||||||\n1|*||||||\n" +
		"2|10.1.3.39||0.68||RFC1918|||||0.0000|0.0000\n2|10.1.3.39||1.14||RFC1918|||||0.0000|0.0000\n2|10.1.3.39||1.24||RFC1918|||||0.0000|0.0000\n"
	p.events = append(p.events, appui.Event{Diagnostic: &appui.DiagnosticResult{ID: "current", Kind: "traceroute", Text: raw}})
	tt.Frame()
	has(t, tt, "跳", "延迟（ms）", "* / * / *", "10.1.3.39", "0.68 / 1.14 / 1.24", "RFC1918", "10.0.0.2 -> 10.0.0.1, 30 hops max, 28 byte packets, ICMP mode")
	if tt.HasText("2|10.1.3.39||0.68||RFC1918|||||0.0000|0.0000") {
		t.Fatal("the raw lines are shown")
	}
	click(t, tt, "复制原始输出")
	has(t, tt, "已复制原始输出")
}

func TestImportPreviewOpensManagerAndExportUsesChosenHosts(t *testing.T) {
	p := newPlatform(t)
	saveHost(t, p, model.Connection{ID: "h1", Name: "export-me", Host: "e", User: "u"})
	saveHost(t, p, model.Connection{ID: "h2", Name: "and-me", Host: "f", User: "u"})
	saveHost(t, p, model.Connection{ID: "h3", Name: "not-me", Host: "g", User: "u"})
	a, tt := start(p)
	mt := manager(a)
	p.events = append(p.events, appui.Event{Import: &appui.ImportPreview{Count: 2, Names: []string{"x", "y"}, Token: "tok"}})
	tt.Frame()
	mt.Frame()
	if p.managerShown != 1 {
		t.Fatal("import preview did not open the manager")
	}
	has(t, mt, "将导入 2 个主机", "导入 2 个主机")
	click(t, mt, "取消")
	click(t, mt, "export-me")
	if e := mt.ClickWith(ui.Cmd, "and-me"); e != nil {
		t.Fatal(e)
	}
	click(t, mt, "导出所选…")
	has(t, mt, "导出 2 个主机")
	// Local paths come only from native panels.
	var picked []appui.FilePick
	a.PickFiles = func(o appui.FilePick, done func([]string)) {
		picked = append(picked, o)
		done([]string{"/out/hosts.json"})
	}
	click(t, mt, "选择保存到")
	has(t, mt, "/out/hosts.json")
	if len(picked) != 1 || !picked[0].Save || picked[0].Title != "保存到" {
		t.Fatal(picked)
	}
	click(t, mt, "清除保存到")
	if mt.HasText("/out/hosts.json") {
		t.Fatal("clear")
	}
}

// A connection file dropped on the manager is previewed for import.
func TestDroppedFileIsPreviewed(t *testing.T) {
	p := newPlatform(t)
	a, tt := start(p)
	mt := manager(a)
	file := filepath.Join(t.TempDir(), "hosts.json")
	os.WriteFile(file, []byte(`{"format":"nextshell-connections","version":1,"connections":[{"name":"dropped","host":"d","port":22,"username":"u","authType":"password"}]}`), 0o600)
	if !mt.DropFiles(400, 300, file) {
		t.Fatal("drop not taken")
	}
	mt.Frame()
	has(t, mt, "导入主机")
	for range 200 {
		tt.Frame() // the main window takes the platform's events
		mt.Frame()
		if mt.HasText("将导入 1 个主机") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no preview", mt.Texts())
}

func TestRecycleBinRestoresTheChosenHosts(t *testing.T) {
	p := newPlatform(t)
	for _, n := range []string{"r1", "r2", "r3"} {
		saveHost(t, p, model.Connection{Name: n, Host: n, User: "u", Deleted: true})
	}
	a, _ := start(p)
	st := manager(a)
	click(t, st, "回收站")
	if st.HasText("恢复所选") {
		t.Fatal("恢复所选 shows with nothing chosen")
	}
	click(t, st, "选择 r1")
	click(t, st, "选择 r3")
	click(t, st, "恢复所选 2 个")
	snap, _ := p.Snapshot()
	for _, c := range snap.Connections {
		if c.Deleted != (c.Name == "r2") {
			t.Fatal("restore chosen", c.Name, c.Deleted)
		}
	}
	has(t, st, "已恢复 2 个主机")
	if st.HasText("恢复所选") {
		t.Fatal("恢复所选 still shows after restoring")
	}
	click(t, st, "全选") // chooses what is left
	has(t, st, "恢复所选 1 个")
}

type keysPlatform struct {
	*fakePlatform
	keys []model.HostKey
}

func (p *keysPlatform) HostKeys() ([]model.HostKey, error) { return p.keys, nil }
func (p *keysPlatform) ForgetHostKey(address string) error {
	p.keys = slices.DeleteFunc(p.keys, func(k model.HostKey) bool { return k.Address == address })
	return nil
}

func TestSSHSettingsListAndForgetHostKeysAndWindowPreferences(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t), keys: []model.HostKey{{Address: "db.example:22", Fingerprint: "SHA256:abc"}}}
	a := appui.New(p)
	st := ui.NewTester(a.SettingsView, 880, 1800)
	click(t, st, "终端")
	has(t, st, "已信任的主机密钥", "db.example:22", "SHA256:abc")
	click(t, st, "移除 db.example:22")
	click(t, st, "移除")
	if keys, _ := p.HostKeys(); len(keys) != 0 {
		t.Fatal("not forgotten", keys)
	}
	has(t, st, "首次连接并信任的主机密钥将显示在此处")
	click(t, st, "窗口行为")
	flip(t, st, "关闭窗口时确认")
	flip(t, st, "关闭标签页时确认")
	flip(t, st, "启动时恢复标签页")
	if v := p.Preferences(); !v.NoCloseConfirm || !v.NoTabConfirm || !v.RestoreTabs {
		t.Fatal("window prefs", v.NoCloseConfirm, v.NoTabConfirm, v.RestoreTabs)
	}
	click(t, st, "终端")
	click(t, st, "关闭")
	if v := p.Preferences(); v.ShellIntegration != "off" {
		t.Fatal("shell integration", v.ShellIntegration)
	}
}

func TestAboutShowsVersionProfileAndOpensReleases(t *testing.T) {
	p := newPlatform(t)
	a := appui.New(p)
	st := ui.NewTester(a.SettingsView, 880, 900)
	click(t, st, "关于")
	has(t, st, "版本", "开发版", "打开发布页") // the address is the button's, not printed beside it
	if st.HasText("配置文件") {
		t.Fatal("no profile path to show")
	}
	a.Version, a.ProfilePath = "2.0.0-rc1", "/home/u/.config/NextShell-v2/nextshell.db"
	st.Frame()
	has(t, st, "2.0.0-rc1", "配置文件", a.ProfilePath)
	if st.HasText("开发版") {
		t.Fatal("a release shows its version")
	}
	click(t, st, "打开发布页")
	if !slices.Equal(p.opened, []string{"https://github.com/HynoR/NextShell/releases"}) {
		t.Fatal(p.opened)
	}
}

func TestEmptyWelcomeTellsHowToBringOneDotXHostsOver(t *testing.T) {
	a, p, tt := fixture(t)
	has(t, tt, "还没有主机", "选择 1.x 的导出文件，或 FinalShell 的配置目录")
	click(t, tt, "导入 NextShell 1.x / FinalShell 主机")
	if p.managerShown != 1 {
		t.Fatal("manager not opened")
	}
	mt := manager(a)
	has(t, mt, "导入主机", "来源", "NextShell 1.x")
}

// The main color is saved as it is picked (every window's theme reads it each frame); the fold
// defaults fold the columns at the next start.
func TestAccentAndFoldDefaults(t *testing.T) {
	a, p, _, st := settingsFixture(t)
	click(t, st, "窗口行为")
	click(t, st, "绿")
	if p.Preferences().Accent != "green" || a.Prefs.Accent != "green" {
		t.Fatal("accent not saved", p.Preferences().Accent)
	}
	flip(t, st, "左栏默认折叠")
	flip(t, st, "底部工作区默认折叠")
	b := appui.New(p)
	tt := ui.NewTester(b.View, 1280, 800)
	session(t, p.fakePlatform, tt, "s", "s", remoteHost("s"))
	if !tt.HasText("展开左栏") || !tt.HasText("展开工作区") {
		t.Fatal("fold defaults not applied", tt.Texts())
	}
}

// A platform wake with no event (a sync that changed nothing, the agent's state) still redraws the
// settings window: the sync state, last sync time and agent status show there, and only the main
// window hears the platform.
func TestPlatformWakeRedrawsTheSettingsWindow(t *testing.T) {
	_, p, tt, st := settingsFixture(t)
	click(t, st, "Agent")
	tt.Frame()
	st.Frame()
	if st.FramePending() {
		t.Fatal("the settings window asks for frames by itself")
	}
	p.Invalidate()
	tt.Frame()
	if !st.FramePending() {
		t.Fatal("a platform wake did not reach the settings window")
	}
}

// A self-signed panel's fingerprint is read from the server, not typed: the page fills it in, says to
// check it against the panel's log, and signs in pinned to it. A certificate the system trusts needs none.
func TestSyncReadsTheCertificateFingerprint(t *testing.T) {
	_, p, tt, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "改用密码登录")
	click(t, st, "服务器地址")
	st.Type("https://133.167.103.224:8443")
	clickLast(t, st, "使用自签名证书") // the switch, after its label
	st.Frame()
	click(t, st, "读取证书指纹")
	if len(p.certReads) != 1 || p.certReads[0] != "https://133.167.103.224:8443" {
		t.Fatal("read", p.certReads)
	}
	has(t, st, "读取中…")
	fp := "97:4D:A9:41:2F:83:2E:F8:04:E2:B4:4C:EC:E4:1D:EC:7B:5A:0D:32:7C:E6:03:76:82:C5:24:E6:AE:E4:AE:37"
	p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: "https://133.167.103.224:8443", Fingerprint: fp}})
	tt.Frame()
	st.Frame()
	has(t, st, "与同步服务器启动日志里的「证书指纹」逐字核对", "读取证书指纹")
	for label, text := range map[string]string{"用户名": "admin", "密码": "panel-password"} {
		click(t, st, label)
		st.Type(text)
	}
	click(t, st, "登录")
	if len(p.pins) != 1 || p.pins[0] != fp {
		t.Fatal("signed in without the read pin", p.pins)
	}

	p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: "https://133.167.103.224:8443", Fingerprint: fp, Trusted: true}})
	tt.Frame()
	st.Frame()
	if st.HasText("证书指纹") {
		t.Fatal("a trusted certificate still asks for a pin")
	}
}

// The settings rows left ui.Form, and keep what a Field gave: a click on the label works the control, the
// label names it, and its help or its error describes it, with the error's border.
func TestSettingsRowsKeepFieldBehaviour(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	click(t, st, "终端")
	sw, ok := st.AccessByRole(ui.RoleSwitch, "光标闪烁")
	if !ok {
		t.Fatal("no switch named by its row label", st.Texts())
	}
	label, ok := st.Find("光标闪烁")
	if !ok || label.X+label.W > sw.Bounds.X {
		t.Fatal("the row label is not left of its switch", label, sw.Bounds)
	}
	before := p.Preferences().CursorBlink
	st.ClickAt(label.X+label.W/2, label.Y+label.H/2)
	st.Frame()
	if p.Preferences().CursorBlink == before {
		t.Fatal("a click on the label did not flip its switch")
	}
	if invalid(t, st, "字号") {
		t.Fatal("字号 invalid before anything was typed")
	}
	click(t, st, "字号")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("99")
	st.Frame()
	has(t, st, "须为 10–24 的整数")
	info, ok := st.AccessByRole(ui.RoleTextField, "字号")
	if !ok || !info.Invalid {
		t.Fatal("字号 is not marked invalid", info)
	}
	if !strings.Contains(info.Description, "须为 10–24 的整数") {
		t.Fatal("the error does not describe 字号", info.Description)
	}
	// A help line describes its control too.
	click(t, st, "文件传输")
	up, ok := st.AccessByRole(ui.RoleTextField, "默认上传目录")
	if !ok || !strings.Contains(up.Description, "主机上的路径") || up.Invalid {
		t.Fatal("the help line does not describe its field", up)
	}
}

// 选择… for the external editor offers the editors found, looked for on the click alone; 浏览… and a
// computer with none open the file panel as before.
func TestExternalEditorOffersInstalledEditors(t *testing.T) {
	a, p, _ := fixture(t)
	picks := 0
	a.PickFiles = func(o appui.FilePick, done func([]string)) { picks++; done([]string{"/opt/ed/bin/ed"}) }
	st := ui.NewTester(a.SettingsView, 880, 640)
	click(t, st, "远程编辑")
	click(t, st, "选择外部编辑器")
	if picks != 1 || p.editorLooks != 1 || p.Preferences().EditorCommand != "/opt/ed/bin/ed" {
		t.Fatal("with none found 选择… opens the panel", picks, p.editorLooks, p.Preferences().EditorCommand)
	}

	p.editors = []appui.Editor{{Name: "VS Code", Path: `C:\Code\Code.exe`}, {Name: "Notepad++", Path: `C:\npp\notepad++.exe`}}
	st.Frame()
	st.Frame()
	if p.editorLooks != 1 {
		t.Fatal("looked for editors without a click", p.editorLooks)
	}
	click(t, st, "选择外部编辑器")
	has(t, st, "VS Code", "Notepad++", "浏览…")
	click(t, st, "Notepad++")
	if picks != 1 || p.Preferences().EditorCommand != `C:\npp\notepad++.exe` {
		t.Fatal("chose", picks, p.Preferences().EditorCommand)
	}
	if st.HasText("VS Code") {
		t.Fatal("the menu stayed open")
	}

	click(t, st, "选择外部编辑器")
	click(t, st, "浏览…")
	if picks != 2 || p.editorLooks != 3 || p.Preferences().EditorCommand != "/opt/ed/bin/ed" {
		t.Fatal("浏览…", picks, p.editorLooks, p.Preferences().EditorCommand)
	}
}
