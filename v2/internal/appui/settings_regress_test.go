package appui_test

import (
	"testing"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

const selfSignedFP = "97:4D:A9:41:2F:83:2E:F8:04:E2:B4:4C:EC:E4:1D:EC:7B:5A:0D:32:7C:E6:03:76:82:C5:24:E6:AE:E4:AE:37"

// A value still being typed (not saved, it does not hold up yet) lives only in the draft: changing
// 执行方式 on the Agent page saves that one choice and must leave the typed text alone.
func TestExecModeChangeKeepsAnInProgressField(t *testing.T) {
	a, _, _, st := settingsFixture(t)
	click(t, st, "远程编辑")
	click(t, st, "外部编辑器参数")
	st.Type(` --title "my file`)
	has(t, st, "引号没有闭合")
	click(t, st, "Agent")
	has(t, st, "引号没有闭合") // the problem banner is shown on every page
	click(t, st, "后台")
	for range 3 {
		st.Frame()
	}
	if a.Prefs.AgentExec != model.AgentExecBackground {
		t.Fatal("exec mode not saved")
	}
	if !st.HasText("引号没有闭合") {
		t.Fatal("the half-typed 外部编辑器参数 was thrown away by an unrelated change on the Agent page")
	}
}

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
// auto-approve choices, and says to turn the service on first.
func TestAgentPageWithMCPOffOffersNoStopOrAutoApprove(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	p.agent = appui.AgentOverview{Halted: true}
	click(t, st, "Agent")
	if st.HasText("已紧急停止 · 拒绝所有请求") || st.HasText("恢复 Agent") {
		t.Fatal("MCP off is shown as an emergency stop")
	}
	has(t, st, "先打开「启用 MCP 服务」再设置自动批准")
	st.Click("始终")
	st.Frame()
	if st.HasText("始终自动批准？") || len(p.autoSet) != 0 {
		t.Fatal("auto-approval offered with MCP off", p.autoSet)
	}
}
