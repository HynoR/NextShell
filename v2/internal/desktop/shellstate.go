package desktop

import "nextshell.dev/v2/internal/oscscan"

// SessionShell returns what the session's output told of its shell: whether it marks its prompts, the
// command running, the last commands and the directory. Only SSH sessions have one (ok false otherwise):
// local shell tabs give no stream to follow.
func (p *Platform) SessionShell(id string) (state oscscan.State, ok bool) {
	p.mu.Lock()
	s := p.sshSessions[id]
	p.mu.Unlock()
	if s == nil {
		return oscscan.State{}, false
	}
	p.agentIO.mu.Lock()
	rec := p.agentIO.recorders[s]
	p.agentIO.mu.Unlock()
	if rec == nil {
		return oscscan.State{}, false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.shell.State(), true
}
