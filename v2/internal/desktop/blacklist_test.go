package desktop

import (
	"strings"
	"testing"
)

// The applied blacklist comes back at the next start, MCP on or not; rules the gateway refuses are told and
// change nothing, in force or saved; a preferences save does not touch it.
func TestAgentBlacklistSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	p := fileProfile(t, dir)
	if e := p.AgentBlacklist("rm -rf\nre:^shutdown"); e != nil {
		t.Fatal(e)
	}
	if e := p.AgentBlacklist("re:["); e == nil || !hasHan(e.Error()) {
		t.Fatal("an invalid expression was not told in Chinese", e)
	}
	if e := p.SavePreferences(p.Preferences()); e != nil {
		t.Fatal(e)
	}
	if got := p.AgentOverview().Blacklist; got != "rm -rf\nre:^shutdown" {
		t.Fatalf("in force %q", got)
	}
	p.Shutdown()

	again := fileProfile(t, dir)
	if got := strings.Join(again.gateway.Blacklist(), "|"); got != "rm -rf|re:^shutdown" {
		t.Fatalf("after a restart, with MCP off: %q", got)
	}
	if e := again.AgentBlacklist(""); e != nil {
		t.Fatal(e)
	}
	again.Shutdown()
	if third := fileProfile(t, dir); third.AgentOverview().Blacklist != "" {
		t.Fatal("cleared rules came back", third.AgentOverview().Blacklist)
	}
}

// A blacklist that cannot be read at start is told, not taken for no rules.
func TestAgentBlacklistReadFailureIsTold(t *testing.T) {
	p := desktopFixture(t)
	p.Poll()
	p.store.Close()
	p.restoreAgentBlacklist()
	for _, e := range p.Poll() {
		if strings.HasPrefix(e.Message, "未能读取命令黑名单") {
			return
		}
	}
	t.Fatal("a failed read said nothing")
}
