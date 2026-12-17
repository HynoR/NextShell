package main

import (
	"runtime"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var afterFrame = func(f func()) { go mygo.RunOnMain(f) } // a variable so a test can run it inline

// closeOnCmdW wraps the view of a secondary window (settings, editor) so that Cmd+W closes it. The app menu
// has no Close Window item, as a menu key would shadow the main window's Cmd+W, which closes a tab.
// close runs after the frame, as the editor's own HideEditor does.
func closeOnCmdW(view func(*ui.Context), close func()) func(*ui.Context) {
	return func(c *ui.Context) {
		if c.Shortcut(ui.Cmd, ui.KeyW) {
			afterFrame(close)
		}
		view(c)
	}
}

// bringForward makes the app active with w in front, for a quit confirmation that is drawn in w: from the Dock
// or another app the window is behind and unredrawn until activated, so the request would look ignored.
// macOS 14+ refuses an activation the user did not start, so then the Dock icon bounces until clicked.
func bringForward(w *mygo.Window) {
	if w.IsMinimized() {
		w.Restore()
	}
	mygo.App.Focus()
	w.Show()
	w.Focus()
	if runtime.GOOS == "darwin" && !mygo.App.IsActive() {
		go mygo.App.Dock.Bounce(true)
	}
}

// secondary is a window opened on demand (settings, manager, editor) and forgotten once closed.
type secondary struct {
	w      *mygo.Window
	closed func() // when set, runs once the window is gone
}

// show brings the window forward, or opens it with view as its content. mayClose, when set, can refuse a close.
func (s *secondary) show(o mygo.WindowOptions, view func(*ui.Context), mayClose func() bool) {
	if s.w != nil {
		s.w.Show()
		s.w.Focus()
		return
	}
	o.Content = ui.View(closeOnCmdW(view, s.close))
	s.w = mygo.NewWindow(o)
	if mayClose != nil {
		s.w.OnClose(func(e *mygo.CloseEvent) {
			if !mayClose() {
				e.PreventDefault()
			}
		})
	}
	s.w.OnClosed(func() {
		s.w = nil
		if s.closed != nil {
			s.closed()
		}
	})
}

func (s *secondary) close() {
	if s.w != nil {
		s.w.Close()
	}
}

// hide closes the window after the current frame: it is called from inside the window's own frame.
func (s *secondary) hide() { afterFrame(s.close) }
