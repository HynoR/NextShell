package appui_test

import (
	"testing"
	"time"

	"nextshell.dev/v2/internal/appui"
)

func TestTerminalNoticeGoesWhereTheUserIs(t *testing.T) {
	a, p, tt := fixture(t)
	session(t, p, tt, "one", "web-1", remoteHost("one"))
	session(t, p, tt, "two", "web-2", remoteHost("two"))
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a.Clock = func() time.Time { return now }
	focused := true
	a.MainFocused = func() bool { return focused }
	var sent []string
	var click, fail func()
	a.SystemNotice = func(session, title, body string, clicked, failed func()) {
		sent = append(sent, session+"|"+title+"|"+body)
		click, fail = clicked, failed
	}
	ring := func(id, text string) { a.TerminalNotice(id, text); tt.Frame() }

	ring("two", "看着的") // the tab in front, in the window in front
	if tt.HasText("web-2 · 看着的") || len(sent) != 0 {
		t.Fatal("told what the user sees", sent)
	}
	ring("one", "后台的")
	has(t, tt, "web-1 · 后台的")
	focused = false
	ring("one", "太快") // one notice per session in 5 seconds
	ring("two", "编译完成")
	if len(sent) != 1 || sent[0] != "two|web-2|编译完成" {
		t.Fatal(sent)
	}
	fail() // not allowed, or none here
	tt.Frame()
	has(t, tt, "web-2 · 编译完成")
	now = now.Add(5 * time.Second)
	ring("one", "备份完成")
	if len(sent) != 2 || a.Tabs[a.Active].ID != "two" {
		t.Fatal(sent, a.Active)
	}
	click()
	if a.Tabs[a.Active].ID != "one" {
		t.Fatal("the click did not show the session")
	}
	p.events = append(p.events, appui.Event{CloseID: "one"})
	tt.Frame()
	click() // its tab is gone
	ring("one", "关了")
	if len(sent) != 2 {
		t.Fatal(sent)
	}
}
