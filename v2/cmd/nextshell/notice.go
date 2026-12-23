package main

import (
	"runtime"
	"strings"

	"github.com/egoist/mygo"
)

var markup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// noticeBody is the body that shows as text: Linux desktops read markup in it, links included, and a server
// chooses the text. mygo passes it on as it is.
func noticeBody(goos, text string) string {
	if goos == "linux" {
		return markup.Replace(text)
	}
	return text
}

// systemNotice is App.SystemNotice. macOS asks whether to allow notifications at the first one, not before.
func systemNotice(show, redraw func()) func(session, title, body string, clicked, failed func()) {
	return func(session, title, body string, clicked, failed func()) {
		if !mygo.NotificationsSupported() {
			failed()
			return
		}
		n := mygo.NewNotification(mygo.NotificationOptions{ID: "session-" + session, Title: title, Body: noticeBody(runtime.GOOS, body)})
		n.OnClick(func() { show(); clicked(); redraw() })
		go func() { // Show waits for the user's answer
			if n.Show() != nil {
				mygo.RunOnMain(func() { failed(); redraw() })
			}
		}()
	}
}
