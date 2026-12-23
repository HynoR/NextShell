package main

import (
	"flag"
	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans" // MyGo's own texts (menus of the terminal and of text fields) in Chinese
	"github.com/egoist/mygo/ui"
	"log"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/desktop"
	"nextshell.dev/v2/internal/keychain"
	"nextshell.dev/v2/internal/storage"
	"os"
	"runtime"
	"time"
)

type options struct {
	db         string
	smoke      bool
	agentTest  bool   // only registered in nextshell_devtools builds
	importFile string // likewise: --import with --agent-test

	trustNewHosts bool // likewise: --trust-new-hosts with --agent-test
}

func parseFlags(fs *flag.FlagSet, args []string) (options, error) {
	var o options
	fs.StringVar(&o.db, "db", "", "v2 profile database (never point at a 1.x database)")
	fs.BoolVar(&o.smoke, "smoke", false, "open a local terminal and the settings window, then exit after 4 seconds")
	registerDevFlags(fs, &o)
	if e := fs.Parse(args); e != nil {
		return o, e
	}
	return o, checkDevFlags(o)
}

// appLanguage is the only language NextShell is written in. MyGo shows the user's language among those the
// app declares, else the first: an English system still gets MyGo's texts in Chinese, as the rest of the app.
const appLanguage = "zh-Hans"

// declareLanguages tells MyGo the app's languages, before Run and before anything asks for the locale.
func declareLanguages() { mygo.App.SetLanguages(appLanguage) }

func main() {
	declareLanguages()
	opts, e := parseFlags(flag.CommandLine, os.Args[1:])
	if e != nil {
		log.Fatal(e)
	}
	path := opts.db
	if path == "" {
		path, e = desktop.DefaultPath()
		if e != nil {
			log.Fatal(e)
		}
	}
	p := openProfile(path, deviceKeys(opts), os.Args[1:])
	defer p.Shutdown()
	// With a tray option on the window can hide where no icon shows (a Linux desktop without a tray host):
	// launching the app again on the same profile then brings it back. A --db profile has a lock of its
	// own, so it runs beside the real one but not beside itself. The handler is registered for every run:
	// the lock may be taken later, when a tray option is turned on in settings.
	tr := &tray{create: newTrayIcon, show: func() {}, shared: sharedProfile(opts)}
	second := tr.secondInstance(mygo.RunOnMain)
	var release func()
	tr.lock, release = profileLock(opts, func() { second(nil, "") })
	defer release()
	mygo.App.OnQuit(release)
	if opts.db == "" {
		mygo.App.OnSecondInstance(second)
	}
	if wantsSingleInstance(p.Preferences(), opts) && !tr.takeLock() {
		return // handed over to the running instance, which shows its window
	}
	if e = startDevMode(p, opts, os.Stderr); e != nil {
		log.Fatal(e)
	}
	if !opts.smoke {
		p.RestoreAgentEndpoint() // MCP stays on across restarts once the user turned it on
	}
	a := appui.New(p)
	a.ProfilePath = path
	a.KeyLocation = p.KeyLocation()
	a.BackupDeviceKey = p.BackupDeviceKey
	if p.KeychainAvailable() {
		a.UseKeychain = func(on bool) (string, error) {
			e := p.UseKeychain(on)
			return p.KeyLocation(), e
		}
	}
	if !mygo.IsDev() { // go run, go build and mygo dev builds are 开发版
		a.Version = mygo.App.Version()
	}
	end := &shutdown{cleanup: func() {
		if !opts.smoke {
			a.SaveOpenTabs() // before the store closes
		}
		p.Shutdown()
	}}
	p.SetQuit(func() { mygo.App.Quit() })
	var settings, manager secondary
	a.ShowSettings = func() {
		settings.show(mygo.WindowOptions{Title: "设置", Width: 880, Height: 640, MinWidth: 680, MinHeight: 440, StateKey: "settings"}, a.SettingsView, nil)
	}
	settings.closed = a.SettingsClosed
	p.SetBrowser(mygo.Shell.OpenExternal, func() {
		go mygo.RunOnMain(func() {
			if settings.w != nil { // where the sign-in was started, now showing the account
				a.ShowSettings()
			}
		})
	})
	a.ShowManager = func() {
		manager.show(mygo.WindowOptions{Title: "连接管理器", Width: 1100, Height: 700, MinWidth: appui.ManagerMinWidth, MinHeight: 420, StateKey: "manager"}, a.ManagerView, func() bool {
			return end.Terminating() || a.ManagerMayClose()
		})
	}
	// HideManager runs inside the manager's own frame: close it after that frame.
	a.HideManager = manager.hide
	a.PickFiles = func(o appui.FilePick, done func([]string)) {
		if dir, e := desktop.LocalPath(o.DefaultPath); e == nil {
			o.DefaultPath = dir
		}
		parent := mygo.FocusedWindow()
		go func() {
			var paths []string
			if o.Save {
				if path, e := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: parent, Title: o.Title, DefaultPath: o.DefaultPath, CreateDirectories: true, ShowHiddenFiles: o.Hidden}); e == nil && path != "" {
					paths = []string{path}
				}
			} else {
				var filters []mygo.FileFilter
				if o.Images {
					filters = []mygo.FileFilter{{Name: "图片", Extensions: []string{"png", "jpg", "jpeg", "gif", "webp", "bmp"}}}
				}
				paths, _ = mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: parent, Title: o.Title, DefaultPath: o.DefaultPath, Directory: o.Directory, Multiple: o.Multiple, CreateDirectories: o.Directory, ShowHiddenFiles: o.Hidden, Filters: filters})
			}
			mygo.RunOnMain(func() { done(paths); p.Invalidate() })
		}()
	}
	editors := &editorWindows{title: a.EditorTitle, view: a.EditorView, mayClose: func(id appui.Window) bool {
		if end.Terminating() || a.EditorMayClose(id) {
			return true
		}
		p.Invalidate()
		return false
	}}
	a.ShowEditor = editors.show
	// HideEditor runs inside the editor's own frame: close it after that frame.
	a.HideEditor = editors.hide
	// mygo turns SIGINT/SIGTERM into App.Quit, which asks for confirmation when sessions are open and,
	// answered by nobody, never exits. This process hears the signal too, and its own quit does not ask.
	end.Watch(notify(), func() {
		mygo.RunOnMain(func() {
			a.ExitConfirmed, a.ConfirmExit = true, false
			mygo.App.Quit()
		})
	}, 10*time.Second, os.Exit)
	tr.app, tr.terminating = a, end.Terminating
	a.PreferencesChanged = tr.Sync
	// Every way of quitting closes the windows one by one: until the quit is cancelled, the main window's
	// closing is part of it, and must not hide the window into the tray.
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		tr.quitting.Store(true)
		if e.SessionEnding { // logout, restart, shutdown: cannot be cancelled and cannot wait for a dialog
			end.terminating.Store(true)
		}
	})
	// OnQuit is the last hook the OS session's end leaves time for; Run may never return then.
	mygo.App.OnQuit(end.Finish)
	mygo.App.OnQuitCanceled(func() { tr.quitting.Store(false) })
	mygo.App.WhenReady(func() {
		a.TrayAvailable = true
		tr.Probe(runtime.GOOS)
		mygo.App.SetMenu(appMenu(func() { a.ShowSettings() }))
		w := mygo.NewWindow(mygo.WindowOptions{Title: "NextShell", Width: 1280, Height: 820, MinWidth: 900, MinHeight: 560, TitleBarStyle: mygo.TitleBarHidden, TrafficLightPosition: trafficLights, Page: mygo.PageOptions{DevTools: devToolsMode()}, Content: ui.View(a.View)})
		// An agent never takes the keyboard: the first action shows the window without focus (and bounces
		// the Dock icon); only session_focus, the hand-over, focuses it.
		a.RaiseWindow = func(focus bool) {
			if focus {
				w.Show()
				w.Focus()
				return
			}
			w.ShowInactive()
			if runtime.GOOS == "darwin" {
				go mygo.App.Dock.Bounce(false)
			}
		}
		tr.show = func() { bringForward(w) }
		a.MainFocused = w.IsFocused
		a.SystemNotice = systemNotice(tr.show, p.Invalidate)
		p.SetTerminalNotice(func(session, text string) {
			mygo.RunOnMain(func() { a.TerminalNotice(session, text); p.Invalidate() })
		})
		w.OnClose(func(e *mygo.CloseEvent) {
			if tr.closeHides() {
				e.PreventDefault()
				go mygo.RunOnMain(w.Hide)
				return
			}
			if !end.Terminating() && a.ExitNeedsConfirm() {
				e.PreventDefault()
				a.ConfirmExit = true
				go mygo.RunOnMain(func() { bringForward(w) })
				p.Invalidate()
			}
		})
		w.OnClosed(func() { mygo.App.Quit() })
		w.OnMinimize(func() {
			if tr.Hides(a.Prefs.MinimizeToTray) {
				go mygo.RunOnMain(w.Hide)
			}
		})
		// A system whose panel shows the icon's own menu is told what it lists when the window goes away.
		w.OnHide(tr.Refresh)
		w.OnBlur(tr.Refresh)
		// The Dock icon of a window hidden into the tray brings it back.
		mygo.App.OnActivate(func(visible bool) {
			if !visible && !w.IsVisible() && tr.icon != nil {
				bringForward(w)
			}
		})
		tr.Sync()
		if opts.smoke {
			p.Local()
			a.ShowSettings() // the smoke run also opens a second native window
			time.AfterFunc(4*time.Second, func() { mygo.RunOnMain(func() { a.ExitConfirmed = true; mygo.App.Quit() }) })
		}
	})
	e = mygo.App.Run()
	end.Finish()
	if e != nil {
		log.Fatal(e)
	}
}

func devToolsMode() mygo.DevTools {
	if developmentInspector && os.Getenv("NEXTSHELL_DEVTOOLS") == "1" {
		return mygo.DevToolsEnabled
	}
	return mygo.DevToolsDisabled
}

// deviceKeys is where the profile's device key lives: the system keychain, so a copy of the database
// alone carries no key to its secrets. A smoke run's throwaway profile leaves nothing there.
func deviceKeys(opts options) storage.KeyStore {
	if opts.smoke || !keychain.Available() {
		return nil
	}
	return keychain.Default
}
