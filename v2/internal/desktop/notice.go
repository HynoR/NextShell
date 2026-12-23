package desktop

import (
	"sync/atomic"

	"github.com/egoist/mygo/plugins/terminal"
)

// SetTerminalNotice sets who hears a session ring its bell or ask for a notification. It is no event: only
// frames drain those, and a hidden window draws none. f runs on a goroutine of its own.
func (p *Platform) SetTerminalNotice(f func(session, text string)) {
	p.mu.Lock()
	p.notice = f
	p.mu.Unlock()
}

// noticeOptions makes the terminal that self will hold tell of its bell and its notifications.
func (p *Platform) noticeOptions(o *terminal.Options, self *atomic.Pointer[terminal.Terminal]) {
	busy := new(atomic.Bool) // a program may ring without end: one at a time, the rest are dropped
	tell := func(text string) {
		if text == "" || !p.Preferences().Notifications {
			return
		}
		session := ""
		p.mu.Lock()
		f, t := p.notice, self.Load()
		for id, s := range p.sessions {
			if s == t {
				session = id
			}
		}
		p.mu.Unlock()
		if f == nil || session == "" || !busy.CompareAndSwap(false, true) {
			return
		}
		go func() { // f waits for the main thread, which may be waiting for this terminal
			defer busy.Store(false)
			f(session, text)
		}()
	}
	o.OnBell = func() { tell("终端响铃") }
	o.OnNotify = func(title, body string) {
		if title != "" && body != "" {
			title += " · "
		}
		tell(cleanTerminalText(title+body, 512))
	}
}
