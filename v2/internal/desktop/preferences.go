package desktop

import (
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
	"runtime"
)

func (p *Platform) Preferences() model.Preferences {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.preferences
}
func terminalFont(v model.Preferences) terminal.Font {
	f := terminal.Font{Family: v.FontFamily, Size: float32(v.FontSize), LineHeight: v.LineHeight}
	if runtime.GOOS == "linux" && f.Family == "" {
		for _, family := range ui.FontFamilies() {
			if family.Name == "Noto Sans Mono CJK SC" {
				f.Family = family.Name
				break
			}
		}
	}
	return f
}
func copyOnSelect(v model.Preferences) terminal.CopyOnSelect {
	if v.CopyOnSelect {
		return terminal.CopyOnSelectClipboard
	}
	return terminal.CopyOnSelectNone
}
func (p *Platform) SavePreferences(v model.Preferences) error {
	p.featureMu.Lock()
	defer p.featureMu.Unlock()
	if err := p.store.SavePreferences(v); err != nil {
		return err
	}
	p.mu.Lock()
	old := p.preferences
	p.preferences = v
	ts := make([]*terminal.Terminal, 0, len(p.sessions))
	for _, t := range p.sessions {
		ts = append(ts, t)
	}
	p.mu.Unlock()
	// SetFont undoes a terminal's own zoom, so only a change of the font calls it.
	if old.FontFamily != v.FontFamily || old.FontSize != v.FontSize || old.LineHeight != v.LineHeight {
		for _, t := range ts {
			t.SetFont(terminalFont(v))
		}
	}
	for _, t := range ts { // the right click has no such setter: new sessions only
		t.SetCopyOnSelect(copyOnSelect(v))
	}
	p.Invalidate()
	return nil
}

// Resolve at dial time only: preserve inheritance in session credentials for reconnect.
func effectiveKeepalive(c model.Connection, p model.Preferences) int {
	if c.KeepaliveEnabled != nil || c.Keepalive != 0 {
		return c.EffectiveKeepalive()
	}
	if !p.KeepaliveEnabled {
		return 0
	}
	if c.KeepaliveIntervalSec != nil {
		return *c.KeepaliveIntervalSec
	}
	return p.KeepaliveSeconds
}
