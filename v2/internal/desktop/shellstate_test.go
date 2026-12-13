package desktop

import (
	"testing"

	"nextshell.dev/v2/internal/sshclient"
)

// What an SSH session's shell marks reaches SessionShell; a session without a stream has none.
func TestSessionShellFollowsTheStream(t *testing.T) {
	p := &Platform{sshSessions: map[string]*sshclient.Session{}, agentIO: agentIO{recorders: map[*sshclient.Session]*recorder{}}}
	s := &sshclient.Session{}
	p.sshSessions["a"] = s
	rec := p.recorded(s)
	if st, ok := p.SessionShell("a"); !ok || st.Integrated {
		t.Fatalf("%+v %v", st, ok)
	}
	rec.record([]byte("\x1b]133;A\x07$ \x1b]133;C;cmdline_url=sleep%205\x07"))
	st, ok := p.SessionShell("a")
	if !ok || !st.Integrated || st.Running == nil || st.Running.Line != "sleep 5" {
		t.Fatalf("%+v %v", st, ok)
	}
	if _, ok := p.SessionShell("local"); ok {
		t.Fatal("a session with no stream has no shell state")
	}
}
