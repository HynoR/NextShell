package appui

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
)

// layoutState is the main window's regions: the left column, the centre column's
// split between the terminal and the bottom workbench, and the activity column.
type layoutState struct {
	leftHidden, rightOpen, benchHidden bool
	split                              float32 // the terminal's share of the centre column, in percent
	bench                              int     // benchFiles, benchSnippets, benchMonitor
	saved                              string  // the layout as last saved
	copied                             time.Time
}

const (
	benchFiles = iota
	benchSnippets
	benchMonitor
)

var benchTabs = []string{"SFTP", "命令库", "监控"}

const (
	leftWidth  = 240
	rightWidth = 300
	stripWidth = 40 // a collapsed side column
)

// load reads the layout UIState("layout") saved; what is missing keeps its default.
func (l *layoutState) load(v string) {
	l.split = 68
	fmt.Sscan(v, &l.leftHidden, &l.rightOpen, &l.benchHidden, &l.split, &l.bench) // an older sixth field (a fold the column no longer has) is left unread
	l.split = min(max(l.split, 20), 90)
	l.bench = min(max(l.bench, 0), len(benchTabs)-1)
	l.saved = l.String()
}
func (l *layoutState) String() string {
	return fmt.Sprintf("%t %t %t %.0f %d", l.leftHidden, l.rightOpen, l.benchHidden, l.split, l.bench)
}

// saveLayout keeps the layout for the next run once it changed. A drag of the
// split saves at each whole percent.
func (a *App) saveLayout() {
	if v := a.layout.String(); v != a.layout.saved {
		a.layout.saved = v
		a.report(a.P.SaveUIState("layout", v), "")
	}
}

// showBench opens the bottom workbench on tab i.
func (a *App) showBench(i int) {
	a.layout.bench = i
	a.layout.benchHidden = false
}

func (a *App) mainWindow(c *ui.Context) {
	t := c.Theme()
	root := ui.Column(c).Fill().Background(t.Background)
	if bmp := a.backdropBitmap(); bmp != nil {
		root.Draw(a.paintBackdrop(t, bmp))
	}
	a.homeKeyboard(c, root)
	root.ObserveInput(a.homeInput)
	root.Children(func() {
		a.titlebar(c)
		ui.Row(c).FillWidth().Grow(1).MinHeight(0).AlignItems(ui.Stretch).Children(func() {
			a.leftColumn(c)
			ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() { a.centreColumn(c) })
			a.activityColumn(c)
		})
	})
}

// centreColumn is the tabs above the terminal and the workbench, or the welcome page.
func (a *App) centreColumn(c *ui.Context) {
	pending := a.pendingTabs()
	if len(a.Tabs) > 0 || len(pending) > 0 || len(a.documentsIn(mainWindow)) > 0 {
		a.tabBar(c)
	}
	if a.gridShown() {
		a.gridView(c)
		return
	}
	if a.tabs.mru.Active() {
		a.mruOverlay(c)
	}
	if a.current() == nil { // no tabs, or only background tabs an agent opened
		if d := a.activeEditor(); d != nil { // an unsaved document whose host has no session left
			ui.Column(c).Grow(1).FillWidth().MinHeight(0).Children(func() { a.editorTab(c, d) })
			return
		}
		if len(a.Tabs) == 0 && len(pending) > 0 {
			a.connectingView(c, pending)
			return
		}
		ui.Column(c).Grow(1).FillWidth().MinHeight(0).Background(a.page(c.Theme())).Children(func() { a.welcomeView(c) })
		return
	}
	if a.layout.benchHidden {
		ui.Column(c).Grow(1).FillWidth().MinHeight(0).Children(func() { a.terminalArea(c) })
		a.benchStrip(c)
		return
	}
	ui.SplitVerticalPercent(c, &a.layout.split, func() { a.terminalArea(c) }, func() { a.workbench(c) }).SplitReset(68).Grow(1).FillWidth().MinHeight(0)
}

func (a *App) terminalArea(c *ui.Context) {
	if d := a.activeEditor(); d != nil {
		a.editorTab(c, d)
		return
	}
	if tool := a.activeTool(); tool != nil {
		a.toolView(c, *tool)
		return
	}
	s := a.current()
	if a.cmdbar.taps.take() {
		a.swapFocus()
	}
	ui.Column(c).Fill().MinWidth(0).MinHeight(0).ObserveInput(func(ev ui.InputEvent) { a.cmdbar.taps.see(ev, time.Now()) }).Children(func() {
		term := terminal.View(c.Key(s.ID+"terminal"), s.Terminal).Grow(1).FillWidth().Background(a.terminalGround(c))
		a.autoFocus(c, term, s.ID, &a.tabs.term)
		term.Bind(&a.tabs.term)
		if a.P.Exited(s.ID) && term.Shortcut(0, ui.KeyEnter) {
			a.reconnect(s)
		}
		if a.tabs.reconnecting[s.ID] && a.P.Exited(s.ID) && term.Shortcut(0, ui.KeyEscape) {
			a.cancelConnect(s.ID)
		}
		a.endedBanner(c, s)
		if a.cmdbar.finding {
			a.findBar(c, s)
		}
		a.commandBar(c, s)
	})
}

// autoFocus gives e, what shows of session id, the keyboard as it appears. A session that reconnected comes alive
// under the user's hands: it takes the keyboard what showed before it (last) had, not that of what lies over the
// window: the palette, a dialog, the route trace. One of 全部重新连接 leaves it to the command bar and a panel too.
func (a *App) autoFocus(c *ui.Context, e ui.Element, id string, last *ui.Handle) {
	still := a.tabs.still == id
	a.tabs.still = ""
	over := a.palette.open || a.dialogs.shown || a.monitor.trace.drawer.FocusWithin(c)
	if !still || last.FocusWithin(c) || !over && !(a.tabs.many && a.welcome.within) {
		e.AutoFocus()
	}
}

// endedBanner is the one line under the terminal that says the session has ended, with the way back.
// The left column's session card says it too, so the banner shows only while that column is folded.
func (a *App) endedBanner(c *ui.Context, s *Session) {
	if !a.layout.leftHidden || !a.P.Exited(s.ID) {
		return
	}
	if label, _ := a.sessionStatus(c, s); label == "连接中" {
		return
	}
	text, action := "已断开", "重新连接"
	if s.Local {
		text, action = "终端已退出", "重新打开"
	}
	// Its own key: as it goes, the row after it must not take its place, and the keyboard its button had.
	kit.EdgeBanner(c.Key("ended"), kit.ToneWarning, text, kit.EdgeAbove, func() {
		kit.Muted(c, "按回车"+action).SingleLine()
		if ui.Button(c, action).Clicked() {
			a.later(func() { a.reconnect(s) })
		}
		a.reconnectAllButton(c, s, false)
	}).Label(text)
}
