package appui_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
)

const selfSignedFP = "97:4D:A9:41:2F:83:2E:F8:04:E2:B4:4C:EC:E4:1D:EC:7B:5A:0D:32:7C:E6:03:76:82:C5:24:E6:AE:E4:AE:37"

// A certificate read that lands after 使用自签名证书 was turned off must not pin sign-in to a fingerprint
// the user never saw.
func TestLateCertificateReadDoesNotPinAfterToggleOff(t *testing.T) {
	_, p, tt, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "改用密码登录")
	click(t, st, "服务器地址")
	st.Type("https://panel.example:8443")
	clickLast(t, st, "使用自签名证书")
	st.Frame()
	click(t, st, "读取证书指纹")
	clickLast(t, st, "使用自签名证书") // off again before the answer arrives
	st.Frame()
	p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: "https://panel.example:8443", Fingerprint: selfSignedFP}})
	tt.Frame()
	st.Frame()
	for label, text := range map[string]string{"用户名": "admin", "密码": "pw"} {
		click(t, st, label)
		st.Type(text)
	}
	click(t, st, "登录")
	if len(p.pins) != 1 || p.pins[0] != "" {
		t.Fatalf("sign-in pinned a fingerprint the user never saw: %q", p.pins)
	}
}

// Turning 使用自签名证书 off and on again must not claim the empty field is what the server just showed.
func TestToggleOffForgetsWhereThePinCameFrom(t *testing.T) {
	_, p, tt, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "改用密码登录")
	click(t, st, "服务器地址")
	st.Type("https://panel.example:8443")
	clickLast(t, st, "使用自签名证书")
	st.Frame()
	click(t, st, "读取证书指纹")
	p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: "https://panel.example:8443", Fingerprint: selfSignedFP}})
	tt.Frame()
	st.Frame()
	has(t, st, "与同步服务器启动日志里的「证书指纹」逐字核对")
	clickLast(t, st, "使用自签名证书") // off: the pin is cleared
	st.Frame()
	clickLast(t, st, "使用自签名证书") // on again: the field is empty
	st.Frame()
	if st.HasText(selfSignedFP) {
		t.Fatal("pin not cleared")
	}
	if st.HasText("这是服务器刚才出示的指纹：先与面板启动日志里的「证书指纹」逐字核对，一致再登录。不一致说明中间有人冒充服务器") {
		t.Fatal("an empty pin field says it holds what the server just showed")
	}
}

// With MCP off there is nothing to stop or auto-approve: the page offers neither 紧急停止 nor the
// auto-approve choices, nor what a client needs to connect.
func TestAgentPageWithMCPOffOffersNoStopOrAutoApprove(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	click(t, st, "Agent")
	for _, halted := range []bool{false, true} { // halted, with a line of it, as at every start
		p.agent = appui.AgentOverview{Halted: halted, Activity: []agent.Activity{{Tool: "global", State: "halted", At: "09:40:00"}}}
		st.Frame()
		for _, s := range []string{"已紧急停止 · 拒绝所有请求", "恢复 Agent", "立即停止"} {
			if st.HasText(s) {
				t.Fatalf("halted %v: %s shown with MCP off", halted, s)
			}
		}
	}
	has(t, st, "启用 MCP 服务", "执行方式", "命令黑名单")
	for _, s := range []string{"自动批准", "始终", "客户端连接", "历史"} {
		if st.HasText(s) {
			t.Fatalf("%s shown with MCP off", s)
		}
	}
	p.agent.Activity = []agent.Activity{{Tool: "exec", State: "completed", At: "09:40:02"}}
	p.agent.Pending = []agent.Pending{{ID: "r", Client: "claude", Tool: "exec", Summary: "pwd", ExpiresAt: time.Now().Add(time.Minute)}}
	st.Frame()
	has(t, st, "历史", "待批准")

	p.agent = appui.AgentOverview{URL: "http://127.0.0.1:7801/mcp"}
	st.Frame()
	has(t, st, "立即停止", "自动批准", "始终", "客户端连接", "令牌")
}

// 复制接入命令 gives the plugin's two install lines as its README has them, and no token.
func TestAgentPageCopiesThePluginCommands(t *testing.T) {
	_, p, tt, st := settingsFixture(t)
	p.agent = appui.AgentOverview{URL: "http://127.0.0.1:7801/mcp"}
	tt.Frame()
	click(t, st, "Agent")
	click(t, st, "显示") // the token is on the page
	click(t, st, "复制接入命令")
	got := tt.Clipboard()
	if got != "/plugin marketplace add HynoR/NextShell@v2\n/plugin install nextshell" {
		t.Fatalf("%q", got)
	}
	has(t, st, "已复制接入命令")
	readme, e := os.ReadFile("../../../nextshell-plugin/README.md")
	if os.IsNotExist(e) {
		t.Skip("only v2 is here")
	} else if e != nil {
		t.Fatal(e)
	}
	for _, line := range strings.Split(got, "\n") {
		if !strings.Contains(strings.ReplaceAll(string(readme), "\r\n", "\n"), " "+line+"\n") {
			t.Fatalf("the plugin's README has no %q", line)
		}
	}
	// Claude Code looks for the marketplace at the repository's root only.
	if b, e := os.ReadFile("../../../.claude-plugin/marketplace.json"); e != nil || !strings.Contains(string(b), `"source": "./nextshell-plugin"`) {
		t.Fatalf("%v %s", e, b)
	}
}

// 始终 is kept while MCP is off and comes back with it: the page goes on showing it, and ends it.
func TestAgentPageWithMCPOffShowsAKeptAutoApproval(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	p.always = true
	click(t, st, "Agent")
	has(t, st, "自动批准", "始终 · 启用 MCP 服务后自动开启")
	click(t, st, "关闭自动批准")
	if len(p.autoSet) != 1 || p.autoSet[0] != 0 {
		t.Fatal("not turned off", p.autoSet)
	}
	st.Frame()
	if st.HasText("始终 · 启用 MCP 服务后自动开启") {
		t.Fatal("still shown once off")
	}
}

// The heartbeat is one row: its error marks the seconds, and turning it off leaves neither
// the error nor the bad text behind in a field that takes no typing.
func TestKeepaliveRow(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	click(t, st, "终端")
	has(t, st, "SSH 心跳", "主机未单独设置时使用，仅对新会话生效")
	click(t, st, "心跳间隔（秒）")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("2")
	has(t, st, "须为 5–600 的整数")
	if !invalid(t, st, "心跳间隔（秒）") || p.Preferences().KeepaliveSeconds != 15 {
		t.Fatal("bad seconds", p.Preferences().KeepaliveSeconds)
	}
	flip(t, st, "SSH 心跳")
	st.Frame()
	in, _ := st.AccessByRole(ui.RoleTextField, "心跳间隔（秒）")
	if p.Preferences().KeepaliveEnabled || !in.Disabled || st.HasText("须为 5–600 的整数") {
		t.Fatal("off", p.Preferences().KeepaliveEnabled, in)
	}
	flip(t, st, "SSH 心跳")
	st.Frame()
	if in, _ = st.AccessByRole(ui.RoleTextField, "心跳间隔（秒）"); in.Disabled || in.Value != "15" {
		t.Fatal("the saved seconds are not back", in.Value)
	}
	click(t, st, "心跳间隔（秒）")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("30")
	if v := p.Preferences(); !v.KeepaliveEnabled || v.KeepaliveSeconds != 30 {
		t.Fatal("on again", v.KeepaliveEnabled, v.KeepaliveSeconds)
	}
}

// 启动参数 shows with an external editor only. Hidden, a half-typed value is no error anywhere; it is back,
// with its error, once an editor is chosen again.
func TestEditorArgumentsShowWithAnExternalEditor(t *testing.T) {
	a, p, _, st := settingsFixture(t)
	click(t, st, "文件")
	if st.HasText("启动参数") {
		t.Fatal("shown without an editor")
	}
	chooseEditor(t, a, st)
	click(t, st, "启动参数")
	st.Type(`--wait "x`)
	has(t, st, "引号没有闭合")
	click(t, st, "清除外部编辑器")
	st.Frame()
	click(t, st, "通用")
	if st.HasText("引号没有闭合") || p.Preferences().EditorCommand != "" {
		t.Fatal("an error of a hidden row is shown", st.Texts())
	}
	chooseEditor(t, a, st)
	has(t, st, "启动参数", "引号没有闭合")
	if p.Preferences().EditorArgs != "" {
		t.Fatal("saved", p.Preferences().EditorArgs)
	}
}

// 打开设置 for nexttrace, and 查看 of a problem, land where their row can be seen in a small window.
func TestSettingsLinksScrollToTheirRow(t *testing.T) {
	a, _, tt, _ := settingsFixture(t)
	st := ui.NewTester(a.SettingsView, 880, 400)
	st.Frame()
	seen := func(label string) {
		t.Helper()
		st.Frame()
		st.Frame()
		if b, ok := st.Find(label); !ok || b.Y < 0 || b.Y+b.H > 400 {
			t.Fatal(label, "is out of sight", ok, b)
		}
	}
	tt.Key(appMod(), ui.KeyK)
	tt.Type("nexttrace 路径")
	tt.Key(0, ui.KeyEnter)
	seen("nexttrace 程序")
	click(t, st, "心跳间隔（秒）")
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("2")
	click(t, st, "通用")
	click(t, st, "查看 SSH 心跳")
	seen("SSH 心跳")
}

// 历史 is where the calls older than the activity column's ten are looked up: it names the host and what was done.
func TestAgentHistoryNamesTheHostAndTheCommand(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	st.SetSize(880, 2000)
	click(t, st, "Agent")
	p.agent = appui.AgentOverview{URL: "http://127.0.0.1:1/mcp", Activity: []agent.Activity{
		{Tool: "global", State: "resumed", At: "09:39:00"},
		{Tool: "session_read", State: "completed", At: "09:40:00", Target: "web-1", Summary: "session_read web-1"},
		{Tool: "exec", State: "completed", At: "09:41:00", Target: "web-1", Summary: "df -h"},
		{Tool: "session_list", State: "completed", At: "09:42:00"},
	}}
	st.Frame()
	has(t, st, "web-1 · 读取终端", "web-1 · df -h", "列出会话")
}
