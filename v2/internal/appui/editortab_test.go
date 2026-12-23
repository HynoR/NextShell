package appui_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
)

// The remote saves of these tests are the test's own business: the real platform would try an SSH session.
func (p *keysPlatform) SaveRemote(session string, doc remoteedit.Document, text string) {}

type savedDoc struct {
	session string
	doc     remoteedit.Document
	text    string
}

// editPlatform records what the editor saves and opens outside.
type editPlatform struct {
	*fakePlatform
	saved    []savedDoc
	external [][]string
}

func (p *editPlatform) SaveRemote(session string, doc remoteedit.Document, text string) {
	p.saved = append(p.saved, savedDoc{session, doc, text})
}
func (p *editPlatform) ExternalEdit(session, path, executable string, args []string) {
	p.external = append(p.external, args)
}

// editorFixture is the app with one connected host, "one", and an editor window that records its shows and hides.
func editorFixture(t *testing.T) (a *appui.App, p *editPlatform, tt *ui.Tester, shown, hidden *int) {
	t.Helper()
	p = &editPlatform{fakePlatform: newPlatform(t)}
	a = appui.New(p)
	shown, hidden = new(int), new(int)
	a.ShowEditor, a.HideEditor = func(appui.Window) { *shown++ }, func(appui.Window) { *hidden++ }
	tt = ui.NewTester(a.View, 1280, 800)
	session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	return
}

// open delivers the file as the platform would, on session id.
func open(p *editPlatform, tt *ui.Tester, id, path, text string) {
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: id, Document: remoteedit.Document{Path: path, Text: text, Hash: "h"}}})
	tt.Frame()
}

// An editor is a tab: the file's name, its host's colour, the unsaved dot (which the × replaces under the pointer).
func TestEditorTabShowsNameAndUnsavedDot(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/nginx/nginx.conf", "worker_processes 1;\n")
	has(t, tt, "nginx.conf", "关闭标签页 nginx.conf", "保存")
	if tt.HasText("未保存") || a.DirtyDocumentCount() != 0 {
		t.Fatal("clean file marked unsaved")
	}
	tt.Type("# ")
	tt.Frame()
	has(t, tt, "未保存")
	// Under the pointer the dot gives way to the ×.
	tab, _ := tt.Find("nginx.conf")
	tt.Move(tab.X+tab.W/2, tab.Y+tab.H/2)
	tt.Frame()
	if tt.HasText("未保存") {
		t.Fatal("the dot stayed under the pointer")
	}
	// The terminal comes back with its own tab.
	click(t, tt, "one")
	if tt.HasText("保存") && tt.HasText("远程文本") {
		t.Fatal("the editor stayed over the terminal")
	}
}

// Same names read apart by their folder.
func TestEditorTabsOfOneNameShowTheirFolder(t *testing.T) {
	_, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/nginx/app.conf", "a\n")
	open(p, tt, "one", "/etc/apache/app.conf", "b\n")
	has(t, tt, "nginx/app.conf", "apache/app.conf")
}

// ⌘S saves through the host's session; a dirty tab's close asks 保存 / 不保存 / 取消.
func TestEditorSaveShortcutAndDirtyClose(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	tt.Key(ui.Cmd, ui.KeyS)
	if len(p.saved) != 1 || p.saved[0].session != "one" || p.saved[0].doc.Path != "/etc/app.conf" || p.saved[0].text != "xa=1\n" {
		t.Fatal("⌘S", p.saved)
	}
	// 取消 keeps it, 保存 saves and closes once the save is acknowledged.
	click(t, tt, "关闭标签页 app.conf")
	has(t, tt, "关闭未保存的文件", "取消", "不保存", "保存")
	click(t, tt, "取消")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("cancel")
	}
	click(t, tt, "关闭标签页 app.conf")
	click(t, tt, "保存")
	if len(p.saved) != 1 || !tt.HasText("关闭标签页 app.conf") {
		t.Fatal("the save on its way is enough, and the file stays open until it is acknowledged", len(p.saved))
	}
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Saved: true, Session: "one", Document: remoteedit.Document{Path: "/etc/app.conf", Text: "xa=1\n", Hash: "h2"}}, Message: "已保存远程文件", ForEditor: true})
	tt.Frame()
	if tt.HasText("关闭标签页 app.conf") || a.DirtyDocumentCount() != 0 {
		t.Fatal("not closed after the save")
	}
}

// Closing the editor window with unsaved files can save them all: each closes as its save is acknowledged,
// the clean ones at once, and the window hides when none is left.
func TestEditorWindowCloseCanSaveAll(t *testing.T) {
	a, p, tt, _, hidden := editorFixture(t)
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	open(p, tt, "one", "/etc/a.conf", "a=1\n")
	click(t, tt, "在新窗口打开")
	open(p, tt, "one", "/etc/b.conf", "b=1\n")
	click(t, tt, "在新窗口打开")
	ed.Frame()
	click(t, ed, "文档 one /etc/a.conf")
	ed.Type("x")
	ed.Frame()
	if a.EditorMayClose(appui.EditorWindow) {
		t.Fatal("closed with unsaved changes")
	}
	ed.Frame()
	has(t, ed, "/etc/a.conf\n修改尚未保存，是否保存更改？")
	click(t, ed, "全部保存")
	ed.Frame()
	if len(p.saved) != 1 || p.saved[0].text != "xa=1\n" || ed.HasText("文档 one /etc/b.conf") {
		t.Fatal("save all", p.saved, ed.Texts())
	}
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Saved: true, Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "xa=1\n", Hash: "h2"}}, Message: "已保存远程文件", ForEditor: true})
	tt.Frame()
	ed.Frame()
	if a.DirtyDocumentCount() != 0 || *hidden != 1 {
		t.Fatal("the window should hide once everything is saved", a.DirtyDocumentCount(), *hidden)
	}
}

// Saving several files at once, a refusal cannot say which file it is about: the toast tells of it,
// and no banner opens on a file that may have saved fine.
func TestEditorWindowSaveAllConflictOpensNoBannerByGuess(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	open(p, tt, "one", "/etc/a.conf", "a=1\n")
	click(t, tt, "在新窗口打开")
	open(p, tt, "one", "/etc/b.conf", "b=1\n")
	click(t, tt, "在新窗口打开")
	ed.Frame()
	click(t, ed, "文档 one /etc/a.conf")
	ed.Type("x")
	ed.Frame()
	click(t, ed, "文档 one /etc/b.conf")
	ed.Type("y")
	ed.Frame()
	if a.EditorMayClose(appui.EditorWindow) {
		t.Fatal("closed with unsaved changes")
	}
	ed.Frame()
	has(t, ed, "2 个文件的修改尚未保存，是否保存更改？\n· a.conf\n· b.conf") // the one-file question, over their names
	click(t, ed, "全部保存")
	ed.Frame()
	if len(p.saved) != 2 {
		t.Fatal("save all", p.saved)
	}
	p.events = append(p.events, appui.Event{Message: "remote file changed since open; reload before saving", ForEditor: true})
	tt.Frame()
	ed.Frame()
	has(t, ed, "远程文件已变更，请重新载入后再保存")
	if ed.HasText("远程文件已在别处修改") || a.DirtyDocumentCount() != 2 {
		t.Fatal("a banner guessed the file of the conflict", ed.Texts(), a.DirtyDocumentCount())
	}
}

// A conflict (the remote file changed) refuses the save: the tab stays open and unsaved, and says why.
func TestEditorSaveConflictKeepsTheTabOpen(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	click(t, tt, "关闭标签页 app.conf")
	click(t, tt, "保存") // asks to save, then close
	// Any other failure is no conflict: reloading would not help.
	p.events = append(p.events, appui.Event{Message: "open sftp: permission denied", ForEditor: true})
	tt.Frame()
	if tt.HasText("丢弃并重新载入") {
		t.Fatal("a refused permission opened the conflict banner")
	}
	click(t, tt, "关闭标签页 app.conf")
	click(t, tt, "保存")
	p.events = append(p.events, appui.Event{Message: "remote file changed since open; reload before saving", ForEditor: true})
	tt.Frame()
	has(t, tt, "远程文件已变更，请重新载入后再保存", "关闭标签页 app.conf")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("the unsaved file was dropped")
	}
	// The banner opens by itself, saying why, with the ways out.
	has(t, tt, "远程文件已在别处修改，当前修改无法直接保存，重新载入会丢弃未保存的修改", "另存本地副本…", "丢弃并重新载入")
	// A later save that works does not close the tab: nobody asked for that any more. The conflict is over.
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Saved: true, Session: "one", Document: remoteedit.Document{Path: "/etc/app.conf", Text: "xa=1\n", Hash: "h2"}}})
	tt.Frame()
	has(t, tt, "关闭标签页 app.conf")
	if tt.HasText("丢弃并重新载入") || tt.HasText("远程文件已在别处修改") {
		t.Fatal("the conflict banner outlived the conflict")
	}
	// 重新载入 asked by hand says only what it costs.
	tt.Type("y")
	click(t, tt, "重新载入")
	has(t, tt, "重新载入会丢弃未保存的修改", "丢弃并重新载入")
	if tt.HasText("远程文件已在别处修改") {
		t.Fatal("a reload asked by hand talks of a conflict")
	}
}

// 在新窗口打开 moves the document, with its edits and undo history, into the editor window; 回到主窗口 moves it back.
func TestEditorPopOutKeepsStateAndPopBack(t *testing.T) {
	a, p, tt, shown, hidden := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	ed := ui.NewTester(a.EditorView(appui.EditorWindow), 900, 640)
	click(t, tt, "在新窗口打开")
	if *shown != 1 || tt.HasText("关闭标签页 app.conf") || tt.HasText("远程文本") {
		t.Fatal("pop out", *shown)
	}
	ed.Frame()
	has(t, ed, "未保存", "/etc/app.conf", "回到主窗口")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("the edit was lost in the move")
	}
	// ⌘Z in the window undoes the typing: the history came along.
	ed.Key(ui.Cmd, ui.KeyZ)
	ed.Frame()
	if a.DirtyDocumentCount() != 0 {
		t.Fatal("undo history lost", ed.Texts())
	}
	ed.Key(ui.Cmd|ui.Shift, ui.KeyZ)
	click(t, ed, "回到主窗口")
	ed.Frame()
	tt.Frame()
	if *hidden != 1 || !tt.HasText("关闭标签页 app.conf") || !tt.HasText("远程文本") {
		t.Fatal("pop back", *hidden)
	}
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("the edit was lost coming back")
	}
}

// The editor tab follows its host as a tool tab does: closing the host's last session asks about the
// unsaved files first; with another session of the host left, nothing is asked.
func TestEditorTabFollowsItsHost(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	open(p, tt, "one", "/etc/hosts", "127.0.0.1 localhost\n")
	tt.Type("x") // /etc/hosts is the one shown
	// A second session to the host: closing one asks only because it is connected.
	session(t, p.fakePlatform, tt, "two", "one", remoteHost("one"))
	click(t, tt, "关闭标签页 one")
	has(t, tt, "关闭 one？")
	if tt.HasText("以下文件有未保存的修改") {
		t.Fatal("asked about files with a session left")
	}
	click(t, tt, "断开并关闭")
	if len(a.Tabs) != 1 || !tt.HasText("关闭标签页 app.conf") {
		t.Fatal("the editor tabs went with one of two sessions", len(a.Tabs))
	}
	// The last session: the unsaved file is named, 取消 keeps everything.
	click(t, tt, "关闭标签页 one")
	has(t, tt, "以下文件有未保存的修改，关闭会丢失这些修改：", "/etc/hosts", "关闭还会断开连接")
	if tt.HasText("不再询问") {
		t.Fatal("unsaved files are asked about whatever 不再询问 says")
	}
	click(t, tt, "取消")
	if len(a.Tabs) != 1 || a.DirtyDocumentCount() != 1 {
		t.Fatal("cancel")
	}
	click(t, tt, "关闭标签页 one")
	click(t, tt, "不保存并关闭")
	if len(a.Tabs) != 0 || a.DirtyDocumentCount() != 0 || tt.HasText("关闭标签页 app.conf") || tt.HasText("关闭标签页 hosts") {
		t.Fatal("the editor tabs outlived their host", len(a.Tabs), a.DirtyDocumentCount())
	}
}

// With only clean files the host closes as it did, and the clean tabs go with it.
func TestCleanEditorTabsCloseWithTheirHost(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	click(t, tt, "关闭标签页 one")
	has(t, tt, "关闭 one？")
	click(t, tt, "断开并关闭")
	if len(a.Tabs) != 0 || tt.HasText("关闭标签页 app.conf") {
		t.Fatal("clean editor tab stayed")
	}
}

// A reconnect replaces the session: the document saves through the new one.
func TestEditorSavesThroughTheReconnectedSession(t *testing.T) {
	_, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	next := &appui.Session{ID: "two", Replaces: "one", Title: "one", Terminal: newTerminal(t, "$ "), Connection: remoteHost("one")}
	p.events = append(p.events, appui.Event{Session: next})
	tt.Frame()
	click(t, tt, "app.conf")
	tt.Key(ui.Cmd, ui.KeyS)
	if len(p.saved) != 1 || p.saved[0].session != "two" {
		t.Fatal("saved through a closed session", p.saved)
	}
}

// An agent closing the last session never costs the user an edit: the unsaved file stays, in its tab.
func TestAgentClosingAHostKeepsUnsavedEditorTabs(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	open(p, tt, "one", "/etc/clean.conf", "b\n")
	click(t, tt, "app.conf")
	tt.Type("y")
	p.events = append(p.events, appui.Event{CloseID: "one"})
	tt.Frame()
	if len(a.Tabs) != 0 || a.DirtyDocumentCount() != 1 {
		t.Fatal("agent close", len(a.Tabs), a.DirtyDocumentCount())
	}
	has(t, tt, "关闭标签页 app.conf")
	if tt.HasText("关闭标签页 clean.conf") {
		t.Fatal("the clean file stayed")
	}
	click(t, tt, "app.conf")
	has(t, tt, "远程文本") // still editable, and the tab strip shows without any session
	tt.Key(ui.Cmd, ui.KeyS)
	has(t, tt, "连接已断开，请重新连接后再保存")
	if len(p.saved) != 0 {
		t.Fatal("saved without a session")
	}
}

// Quitting with unsaved files asks, whether or not sessions are open.
func TestQuitAsksAboutUnsavedEditorTabs(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	prefs := p.Preferences()
	prefs.NoCloseConfirm = true // the sessions alone would not ask
	if e := p.SavePreferences(prefs); e != nil {
		t.Fatal(e)
	}
	a.Prefs = prefs
	if a.ExitNeedsConfirm() {
		t.Fatal("asked with nothing unsaved")
	}
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	if !a.ExitNeedsConfirm() {
		t.Fatal("an unsaved file did not ask")
	}
	a.ConfirmExit = true
	tt.Frame()
	has(t, tt, "退出 NextShell？", "仍有 1 个会话、1 个未保存的文件")
}

// The palette's 远程编辑器 brings the document forward from another tab.
func TestPaletteShowsTheEditor(t *testing.T) {
	_, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	click(t, tt, "one") // back to the terminal
	if tt.HasText("远程文本") {
		t.Fatal("the editor is still in front")
	}
	tt.Key(appMod(), ui.KeyK)
	tt.Type("远程编辑器")
	tt.Key(0, ui.KeyEnter)
	has(t, tt, "远程文本")
}

// The editor says which host the file is on, and its status bar where the caret is (in characters) and
// what the file is written in, not a fixed note.
func TestEditorShowsItsHostAndCaret(t *testing.T) {
	_, p, tt, _, _ := editorFixture(t)
	session(t, p.fakePlatform, tt, "two", "second", model.Connection{ID: "id-db", Name: "db-b", Host: "10.0.0.2", User: "u", Port: 22})
	open(p, tt, "two", "/etc/nginx/nginx.conf", "worker_processes 1;\r\n")
	has(t, tt, "db-b", "/etc/nginx/nginx.conf", "行 1，列 1", "CRLF · UTF-8")
	if tt.HasText("最大 8 MiB") {
		t.Fatal("the fixed note is still there")
	}
	tt.Type("中文")
	tt.Frame()
	has(t, tt, "行 1，列 3")
}

// ownWindows is editorFixture with 每个文件单独开窗口 on. shown and hidden list the windows asked for, in order.
func ownWindows(t *testing.T) (a *appui.App, p *editPlatform, tt *ui.Tester, shown, hidden *[]appui.Window) {
	t.Helper()
	a, p, tt, _, _ = editorFixture(t)
	a.Prefs.EditorWindows = true
	shown, hidden = new([]appui.Window), new([]appui.Window)
	a.ShowEditor = func(w appui.Window) { *shown = append(*shown, w) }
	a.HideEditor = func(w appui.Window) { *hidden = append(*hidden, w) }
	return
}

// openOwn opens the file and returns its new window's id and view.
func openOwn(t *testing.T, a *appui.App, p *editPlatform, tt *ui.Tester, shown *[]appui.Window, path string) (appui.Window, *ui.Tester) {
	t.Helper()
	n := len(*shown)
	open(p, tt, "one", path, "a=1\n")
	if len(*shown) != n+1 {
		t.Fatal("no window opened for", path, *shown)
	}
	w := (*shown)[n]
	ed := ui.NewTester(a.EditorView(w), 900, 640)
	ed.Frame()
	return w, ed
}

// With the switch on each file opens in a window of its own, never as a tab; opening it again raises that window.
func TestEachFileOpensInItsOwnWindow(t *testing.T) {
	a, p, tt, shown, hidden := ownWindows(t)
	wa, ea := openOwn(t, a, p, tt, shown, "/etc/nginx/app.conf")
	if got := a.EditorTitle(wa); got != "app.conf — one" {
		t.Fatal("title", got)
	}
	wb, eb := openOwn(t, a, p, tt, shown, "/srv/nginx/app.conf")
	if wa == wb || tt.HasText("远程文本") || tt.HasText("关闭标签页 nginx/app.conf") {
		t.Fatal("two windows and no tab", wa, wb)
	}
	ea.Frame()
	has(t, ea, "/etc/nginx/app.conf", "回到主窗口")
	has(t, eb, "/srv/nginx/app.conf")
	if ea.HasText("/srv/nginx/app.conf") || eb.HasText("/etc/nginx/app.conf") || ea.HasText("文档 one /etc/nginx/app.conf") {
		t.Fatal("a window shows another's file, or a strip")
	}
	if x, y := a.EditorTitle(wa), a.EditorTitle(wb); x != "/etc/nginx/app.conf — one" || y != "/srv/nginx/app.conf — one" {
		t.Fatal("the titles read the same", x, y)
	}
	open(p, tt, "one", "/etc/nginx/app.conf", "a=1\n")
	if len(*shown) != 3 || (*shown)[2] != wa {
		t.Fatal("opening it again should raise its window", *shown)
	}
	// Back to a tab: only its own window goes. Popped out again, it gets a new one.
	click(t, ea, "回到主窗口")
	ea.Frame()
	eb.Frame()
	tt.Frame()
	has(t, tt, "关闭标签页 nginx/app.conf", "远程文本")
	if len(*hidden) != 1 || (*hidden)[0] != wa {
		t.Fatal("pop back", *hidden)
	}
	click(t, tt, "在新窗口打开")
	if len(*shown) != 4 || (*shown)[3] == wa || (*shown)[3] == wb {
		t.Fatal("pop out", *shown)
	}
	// Turned off, the open windows stay and the next file is a tab.
	a.Prefs.EditorWindows = false
	open(p, tt, "one", "/etc/hosts", "x\n")
	has(t, tt, "关闭标签页 hosts")
	eb.Frame()
	has(t, eb, "/srv/nginx/app.conf")
	if len(*shown) != 4 {
		t.Fatal("a window opened with the switch off", *shown)
	}
}

// Closing a window with unsaved edits asks in it alone; what it decides does not touch the other.
func TestOwnEditorWindowAsksAloneBeforeClosing(t *testing.T) {
	a, p, tt, shown, hidden := ownWindows(t)
	wa, ea := openOwn(t, a, p, tt, shown, "/etc/a.conf")
	wb, eb := openOwn(t, a, p, tt, shown, "/etc/b.conf")
	ea.Type("x")
	eb.Type("y")
	frames := func() {
		for _, v := range []*ui.Tester{tt, ea, eb} {
			v.Frame()
		}
	}
	frames()
	if a.EditorMayClose(wa) {
		t.Fatal("closed with unsaved changes")
	}
	frames()
	has(t, ea, "关闭未保存的文件", "不保存", "/etc/a.conf\n修改尚未保存，是否保存更改？")
	if eb.HasText("关闭未保存的文件") || tt.HasText("关闭未保存的文件") {
		t.Fatal("another window asks")
	}
	click(t, ea, "不保存")
	frames()
	if a.DirtyDocumentCount() != 1 || len(*hidden) != 1 || (*hidden)[0] != wa || !eb.HasText("未保存") {
		t.Fatal("the other window's edits", a.DirtyDocumentCount(), *hidden)
	}
	// The host's last session goes: the unsaved file stays in its window, a clean one closes.
	_, ec := openOwn(t, a, p, tt, shown, "/etc/c.conf")
	p.events = append(p.events, appui.Event{CloseID: "one"})
	frames()
	ec.Frame()
	if len(*hidden) != 2 || (*hidden)[1] != (*shown)[2] || a.DirtyDocumentCount() != 1 {
		t.Fatal("the host closed", *hidden, a.DirtyDocumentCount())
	}
	// Quitting without saving was confirmed once: the window does not ask again and hold the quit up.
	a.ExitConfirmed = true
	if !a.EditorMayClose(wb) {
		t.Fatal("the confirmed quit is refused")
	}
}

// What a save came to shows in the window of its file, though the other window saved later; after that
// window closed it shows in the main one.
func TestOwnEditorWindowsShowTheirOwnResults(t *testing.T) {
	a, p, tt, shown, _ := ownWindows(t)
	_, ea := openOwn(t, a, p, tt, shown, "/etc/a.conf")
	wb, eb := openOwn(t, a, p, tt, shown, "/etc/b.conf")
	result := func(e appui.Event) {
		e.ForEditor = true
		p.events = append(p.events, e)
		tt.Frame()
		ea.Frame()
		eb.Frame()
	}
	ea.Type("x")
	ea.Key(ui.Cmd, ui.KeyS)
	eb.Type("y")
	eb.Key(ui.Cmd, ui.KeyS)
	result(appui.Event{Editor: &appui.EditorResult{Saved: true, Session: "one", Document: remoteedit.Document{Path: "/etc/b.conf", Text: "ya=1\n"}}, Message: "已保存远程文件"})
	if !eb.HasText("已保存远程文件") || ea.HasText("已保存远程文件") || tt.HasText("已保存远程文件") {
		t.Fatal("the save's toast is in the wrong window")
	}
	result(appui.Event{Message: "remote file changed since open; reload before saving", EditorSession: "one", EditorPath: "/etc/a.conf"})
	const conflict, refused = "远程文件已在别处修改，当前修改无法直接保存，重新载入会丢弃未保存的修改", "远程文件已变更，请重新载入后再保存"
	has(t, ea, conflict, refused)
	if eb.HasText(conflict) || eb.HasText(refused) || tt.HasText(refused) {
		t.Fatal("the conflict shows in another window")
	}
	// Asking to reload in the other window leaves this one's banner alone.
	click(t, eb, "重新载入")
	ea.Frame()
	has(t, ea, conflict)
	// The error's details too.
	ea.Advance(7 * time.Second) // the toast before times out
	result(appui.Event{Message: "dial tcp: connection refused", EditorSession: "one", EditorPath: "/etc/a.conf"})
	click(t, ea, "详情")
	eb.Frame()
	tt.Frame()
	has(t, ea, "dial tcp: connection refused")
	if eb.HasText("dial tcp: connection refused") || tt.HasText("dial tcp: connection refused") {
		t.Fatal("the details show in another window")
	}
	if !a.EditorMayClose(wb) {
		t.Fatal("a clean window refused to close")
	}
	p.events = append(p.events, appui.Event{Message: "迟到的结果", ForEditor: true})
	tt.Frame()
	has(t, tt, "迟到的结果")
}

// A reconnect of a host that is not saved gives its files a new key: they keep their window.
func TestOwnEditorWindowSurvivesAReconnect(t *testing.T) {
	a, p, tt, shown, hidden := ownWindows(t)
	host := remoteHost("two")
	host.ID = ""
	session(t, p.fakePlatform, tt, "two", "two", host)
	open(p, tt, "two", "/etc/a.conf", "a=1\n")
	ed := ui.NewTester(a.EditorView((*shown)[0]), 900, 640)
	ed.Type("x")
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "three", Replaces: "two", Title: "two", Terminal: newTerminal(t, "$ "), Connection: host}})
	tt.Frame()
	ed.Frame()
	ed.Key(ui.Cmd, ui.KeyS)
	has(t, ed, "/etc/a.conf")
	if len(*hidden) != 0 || len(p.saved) != 1 || p.saved[0].session != "three" {
		t.Fatal("reconnect", *hidden, p.saved)
	}
}

// 设置 → 文件 has the switch, off at first.
func TestEditorWindowsSwitchIsSaved(t *testing.T) {
	a, p, _, _, _ := editorFixture(t)
	st := ui.NewTester(a.SettingsView, 880, 640)
	click(t, st, "文件")
	has(t, st, "编辑器", "内置编辑器单独开窗口")
	if a.Prefs.EditorWindows {
		t.Fatal("on by default")
	}
	click(t, st, "内置编辑器单独开窗口")
	st.Frame()
	if !a.Prefs.EditorWindows || !p.Preferences().EditorWindows {
		t.Fatal("not saved")
	}
}

// saved is the platform's answer to a save, refused its failure.
func saved(p *editPlatform, tt *ui.Tester, path, text, hash string) {
	p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Saved: true, Session: "one", Document: remoteedit.Document{Path: path, Text: text, Hash: hash}}, ForEditor: true})
	tt.Frame()
}
func refused(p *editPlatform, tt *ui.Tester, path string) {
	p.events = append(p.events, appui.Event{Message: "dial tcp: connection refused", ForEditor: true, EditorSession: "one", EditorPath: path})
	tt.Frame()
}

// Two saves with the same hash would make the second a conflict: it waits, and goes with the first one's.
func TestEditorSavesAFileOneAtATime(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/b.conf", "b\n")
	tt.Type("y")
	tt.Key(ui.Cmd, ui.KeyS) // stays on its way throughout
	open(p, tt, "one", "/etc/a.conf", "a\n")
	tt.Type("1")
	tt.Key(ui.Cmd, ui.KeyS)
	tt.Type("2")
	tt.Key(ui.Cmd, ui.KeyS)
	tt.Key(ui.Cmd, ui.KeyS)
	if len(p.saved) != 2 {
		t.Fatal("sent with a save in flight", p.saved)
	}
	saved(p, tt, "/etc/a.conf", "1a\n", "h2")
	if len(p.saved) != 3 || p.saved[2].doc.Hash != "h2" || p.saved[2].text != "12a\n" {
		t.Fatal("the save that waited", p.saved)
	}
	saved(p, tt, "/etc/a.conf", "12a\n", "h3")
	if len(p.saved) != 3 || a.DirtyDocumentCount() != 1 {
		t.Fatal("saved again for nothing", p.saved)
	}
	// A failed save takes the one that waited with it, and the next goes out at once.
	tt.Type("3")
	tt.Key(ui.Cmd, ui.KeyS)
	tt.Key(ui.Cmd, ui.KeyS)
	refused(p, tt, "/etc/a.conf")
	if len(p.saved) != 4 {
		t.Fatal("retried by itself", p.saved)
	}
	tt.Key(ui.Cmd, ui.KeyS)
	if len(p.saved) != 5 || p.saved[4].doc.Hash != "h3" {
		t.Fatal("the save after a failure", p.saved)
	}
}

// The edits go when the server's text is there, not when it is asked for.
func TestEditorReloadKeepsTheEditsUntilTheTextArrives(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/a.conf", "a\n")
	reload := func() { click(t, tt, "重新载入"); click(t, tt, "丢弃并重新载入") }
	tt.Type("x")
	reload()
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("dropped before the answer")
	}
	refused(p, tt, "/etc/a.conf")
	tt.Key(ui.Cmd, ui.KeyS)
	if len(p.saved) != 1 || p.saved[0].text != "xa\n" {
		t.Fatal("the edits after a failed reload", p.saved)
	}
	refused(p, tt, "/etc/a.conf")
	reload()
	open(p, tt, "one", "/etc/a.conf", "new\n")
	if a.DirtyDocumentCount() != 0 {
		t.Fatal("not reloaded")
	}
	// What is typed while it is on its way was not meant to go.
	click(t, tt, "远程文本")
	tt.Type("y")
	reload()
	click(t, tt, "远程文本")
	tt.Type("z")
	open(p, tt, "one", "/etc/a.conf", "newer\n")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("typed text lost")
	}
}
