package appui

import (
	"maps"
	"time"
)

// noticeEvery is how often one session may notify, as in v1.
const noticeEvery = 5 * time.Second

type noticeWay int

const (
	noticeNone noticeWay = iota
	noticeToast
	noticeSystem
)

// noticeWayFor is how a session's notice reaches the user: not at all while they look at it, in the app
// while they are in it, else by the system. since is the time since the session's last notice.
func noticeWayFor(focused, shows bool, since time.Duration) noticeWay {
	switch {
	case focused && shows, since < noticeEvery:
		return noticeNone
	case focused:
		return noticeToast
	}
	return noticeSystem
}

// TerminalNotice tells that a session rang its bell or asked for a notification. It runs on the main thread,
// outside a frame: a hidden window draws none.
func (a *App) TerminalNotice(session, text string) {
	i := a.tabIndex(session)
	if i < 0 {
		return
	}
	now := a.now()
	maps.DeleteFunc(a.notices, func(_ string, at time.Time) bool { return now.Sub(at) >= noticeEvery })
	since := noticeEvery
	if at, ok := a.notices[session]; ok {
		since = now.Sub(at)
	}
	way := noticeWayFor(a.MainFocused == nil || a.MainFocused(), a.activeTabKey() == session, since)
	if way == noticeNone {
		return
	}
	if a.notices == nil {
		a.notices = map[string]time.Time{}
	}
	a.notices[session] = now
	title := a.tabTitle(a.Tabs[i])
	toast := func() { a.toast(title + " · " + text) }
	if way == noticeToast || a.SystemNotice == nil {
		toast()
		return
	}
	a.SystemNotice(session, title, text, func() { a.selectTabID(session) }, toast)
}
