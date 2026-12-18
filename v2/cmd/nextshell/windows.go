package main

import (
	"runtime"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
)

var afterFrame = func(f func()) { go mygo.RunOnMain(f) } // a variable so a test can run it inline

// trafficLights is where every window's controls sit (macOS): in the middle of its 44-point title strip.
var trafficLights = &mygo.Point{X: 14, Y: 13}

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
	// No native title bar: the view draws its own strip under the window controls, as the main window does.
	o.TitleBarStyle, o.TrafficLightPosition = mygo.TitleBarHidden, trafficLights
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

// editorWindows are the remote editor's windows.
type editorWindows struct {
	open  []*editorWindow // oldest first
	queue []appui.Window  // to show after the frame
	title func(appui.Window) string
	view  func(appui.Window) func(*ui.Context)
	// mayClose can refuse a close.
	mayClose func(appui.Window) bool
}

type editorWindow struct {
	secondary
	id    appui.Window
	title string
}

// show brings the editor window id forward, or opens it, after the current frame and in the order asked:
// placing a window asks the one before for its bounds, which makes MyGo show that one and draw it.
func (l *editorWindows) show(id appui.Window) {
	l.queue = append(l.queue, id)
	if len(l.queue) > 1 {
		return
	}
	afterFrame(func() {
		ids := l.queue
		l.queue = nil
		for _, id := range ids {
			l.showNow(id)
		}
	})
}

func (l *editorWindows) showNow(id appui.Window) {
	e := l.find(id)
	if e != nil {
		if e.w.IsMinimized() {
			e.w.Restore()
		}
		e.secondary.show(mygo.WindowOptions{}, nil, nil) // open: it only comes forward
		return
	}
	e = &editorWindow{id: id, title: l.title(id)}
	e.closed = func() { l.open = slices.DeleteFunc(l.open, func(v *editorWindow) bool { return v == e }) }
	view := l.view(id)
	e.secondary.show(l.place(mygo.WindowOptions{Title: e.title, Width: 960, Height: 700, MinWidth: 560, MinHeight: 360}), func(c *ui.Context) {
		view(c)
		// The title follows the files: another of the same name opening makes it longer.
		if t := l.title(id); t != "" && t != e.title {
			e.title = t
			afterFrame(func() {
				if e.w != nil {
					e.w.SetTitle(e.title)
				}
			})
		}
	}, func() bool { return l.mayClose(id) })
	l.open = append(l.open, e)
}

func (l *editorWindows) hide(id appui.Window) {
	if e := l.find(id); e != nil {
		e.hide()
	}
}

func (l *editorWindows) find(id appui.Window) *editorWindow {
	for _, e := range l.open {
		if e.id == id {
			return e
		}
	}
	return nil
}

// place says where a new editor window goes. The first one gets the place and size remembered from last
// time. While others are open it takes the size of the newest and steps down and right from it: the
// remembered state is the open window's own, and would put it exactly on top, or maximized over it.
func (l *editorWindows) place(o mygo.WindowOptions) mygo.WindowOptions {
	if len(l.open) == 0 {
		o.StateKey = "editor"
		return o
	}
	last := l.open[len(l.open)-1].w
	b := last.Bounds()
	work := mygo.Screen.DisplayMatching(b).WorkArea
	if last.IsMaximized() || last.IsFullScreen() || last.IsMinimized() { // its bounds are not a window's to copy
		b = mygo.Rectangle{X: work.X, Y: work.Y, Width: o.Width, Height: o.Height}
	}
	var taken []mygo.Rectangle
	for _, e := range l.open {
		taken = append(taken, e.w.Bounds())
	}
	r := cascade(b, work, taken)
	o.X, o.Y, o.Width, o.Height = r.X, r.Y, r.Width, r.Height
	return o
}

const cascadeStep = 32 // about a title bar, so each one stays readable

// cascade is a window of b's size one step down and right of b, inside work. At the right or bottom edge it
// starts over from the left or the top, and it steps right past a corner another window (taken) has.
func cascade(b, work mygo.Rectangle, taken []mygo.Rectangle) mygo.Rectangle {
	b.Width, b.Height = min(b.Width, work.Width-cascadeStep), min(b.Height, work.Height-cascadeStep)
	b.Y = max(b.Y+cascadeStep, work.Y)
	if b.Y+b.Height > work.Y+work.Height {
		b.Y = work.Y
	}
	for range len(taken) + 1 {
		b.X = max(b.X+cascadeStep, work.X)
		if b.X+b.Width > work.X+work.Width {
			b.X = work.X
		}
		if !slices.ContainsFunc(taken, func(t mygo.Rectangle) bool { return t.X == b.X && t.Y == b.Y }) {
			break
		}
	}
	if b.X == 0 && b.Y == 0 {
		b.X = 1 // MyGo centers a window at 0, 0
	}
	return b
}
