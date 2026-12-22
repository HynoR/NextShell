package desktop

import (
	"testing"
	"unicode"

	"nextshell.dev/v2/internal/agent"
)

func alwaysFixture(t *testing.T) *Platform {
	t.Helper()
	p := desktopFixture(t)
	p.agentPort = "0"
	if e := p.agentEndpoint(true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { p.agentEndpoint(false) })
	if e := p.AgentAutoApprove(agent.Always); e != nil {
		t.Fatal(e)
	}
	return p
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// Rotating the token halts the agent like an emergency stop, so it must forget 始终 too: otherwise the UI
// shows auto-approval off after 恢复 Agent while the saved choice brings it back with the service.
func TestRotatingTheTokenForgetsAlwaysAutoApprove(t *testing.T) {
	p := alwaysFixture(t)
	if _, e := p.AgentToken(true); e != nil {
		t.Fatal(e)
	}
	p.AgentHalt(false) // 恢复 Agent
	if p.AgentAutoApproval().On {
		t.Fatal("still on after rotate")
	}
	if p.AgentAutoApproveAlways() {
		t.Error("after rotate+resume the UI shows auto-approval off, but 始终 is still saved")
	}
	p.agentEndpoint(false)
	if e := p.agentEndpoint(true); e != nil {
		t.Fatal(e)
	}
	if p.AgentAutoApproval().On {
		t.Errorf("auto-approval silently came back after an MCP toggle: %+v", p.AgentAutoApproval())
	}
}

// Turning 始终 off when the profile cannot be written must fail, and leave the gateway as it was, so the UI
// keeps showing 始终 instead of 关闭 while the saved choice would turn it back on at the next start.
func TestTurningAlwaysOffReportsAStoreFailure(t *testing.T) {
	p := alwaysFixture(t)
	p.store.Close() // every read and write now fails
	if e := p.AgentAutoApprove(0); e == nil {
		t.Fatal("turning 始终 off reported success without clearing the saved choice")
	}
	if !p.gateway.AutoApproval().UntilExit {
		t.Fatal("the gateway was turned off although the saved choice was not")
	}
	if e := p.keepAutoApprove(false); e == nil {
		t.Fatal("keepAutoApprove(false) ignored the store failure")
	}
}

// With MCP off there is no service to auto-approve for: choosing it, even after 恢复 Agent, is refused in
// Chinese and nothing is saved, so no pill claims auto-approval with no service running.
func TestAutoApproveIsRefusedWhileMCPIsOff(t *testing.T) {
	p := desktopFixture(t)
	p.AgentHalt(false)
	e := p.AgentAutoApprove(agent.Always)
	if e == nil || !hasHan(e.Error()) {
		t.Fatalf("want a Chinese error, got %v", e)
	}
	if p.AgentAutoApproval().On || p.AgentAutoApproveAlways() {
		t.Fatal("auto-approval set with MCP off", p.AgentAutoApproval())
	}
	// While halted with MCP on, the refusal is in Chinese too.
	p.agentPort = "0"
	if e := p.agentEndpoint(true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { p.agentEndpoint(false) })
	p.AgentHalt(true)
	if e := p.AgentAutoApprove(agent.UntilExit); e == nil || !hasHan(e.Error()) {
		t.Fatalf("want a Chinese error while halted, got %v", e)
	}
}

// While MCP is off a kept 始终 is still told, and can be ended: it does not come back with the service.
func TestAlwaysAutoApproveCanBeEndedWhileMCPIsOff(t *testing.T) {
	p := alwaysFixture(t)
	p.agentEndpoint(false)
	if !p.AgentAutoApproveAlways() {
		t.Fatal("a kept 始终 is not told")
	}
	if e := p.AgentAutoApprove(0); e != nil || p.AgentAutoApproveAlways() {
		t.Fatal("not ended", e)
	}
	if e := p.agentEndpoint(true); e != nil || p.AgentAutoApproval().On {
		t.Fatal("came back with the service", e)
	}
}
