package main

import "github.com/egoist/mygo"

// systemNotice is App.SystemNotice. macOS asks whether to allow notifications at the first one, not before.
func systemNotice(show, redraw func()) func(session, title, body string, clicked, failed func()) {
	return func(session, title, body string, clicked, failed func()) {
		if !mygo.NotificationsSupported() {
			failed()
			return
		}
		n := mygo.NewNotification(mygo.NotificationOptions{ID: "session-" + session, Title: title, Body: body})
		n.OnClick(func() { show(); clicked(); redraw() })
		go func() { // Show waits for the user's answer
			if n.Show() != nil {
				mygo.RunOnMain(func() { failed(); redraw() })
			}
		}()
	}
}
