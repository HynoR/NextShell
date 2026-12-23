package appui_test

import (
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
)

// typed opens a session as session does, with the server's end of its connection.
func typed(t *testing.T, p *fakePlatform, tt *ui.Tester, id string, c model.Connection) (*appui.Session, net.Conn) {
	t.Helper()
	near, far := net.Pipe()
	term, e := terminal.New(terminal.Options{Conn: near, NoClipboardWrite: true, Padding: kit.TerminalPadding})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { far.Close(); term.Close() })
	s := &appui.Session{ID: id, Title: c.Name, Terminal: term, Connection: c}
	p.events = append(p.events, appui.Event{Session: s})
	tt.Frame()
	return s, far
}

// receives fails unless the next thing the server gets is want.
func receives(t *testing.T, far net.Conn, want string) {
	t.Helper()
	far.SetReadDeadline(time.Now().Add(10 * time.Second)) // reached only when the keys went elsewhere
	got := make([]byte, len(want))
	if n, e := io.ReadFull(far, got); e != nil || string(got) != want {
		t.Fatalf("the server got %q (%v), want %q", got[:n], e, want)
	}
}

// A connection that is ready while the user types in another tab must not take the rest of the line.
func TestReconnectDoesNotTakeTheKeysOfAnotherTab(t *testing.T) {
	a, p, tt := fixture(t)
	one, _ := typed(t, p, tt, "one", remoteHost("one"))
	_, two := typed(t, p, tt, "two", remoteHost("two"))
	tt.RightClick("one")
	tt.ChooseMenuItem("重新连接")
	click(t, tt, "断开并重新连接")
	click(t, tt, "Terminal")
	tt.Type("rm ")
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "one2", Replaces: "one", Title: "one", Terminal: newTerminal(t, "$ "), Connection: one.Connection}})
	tt.Frame()
	tt.Type("-rf x")
	receives(t, two, "rm -rf x")
	if a.Tabs[0].ID != "one2" || a.Tabs[a.Active].ID != "two" {
		t.Fatal(ids(a), a.Active)
	}
	// With nothing done since, it comes forward: also the second of two started one after the other.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	session(t, p, tt, "c1", "two", remoteHost("two"))
	if a.Tabs[a.Active].ID != "c1" {
		t.Fatal("the copy stayed behind", a.Active)
	}
	tt.Type("x") // what was started before this stays behind
	session(t, p, tt, "c2", "two", remoteHost("two"))
	if a.Tabs[a.Active].ID != "c1" {
		t.Fatal("the second copy took the window", a.Active)
	}
	// A document or a tool is another place, too.
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	palette(tt, "进程管理器")
	session(t, p, tt, "c3", "two", remoteHost("two"))
	if a.Tabs[a.Active].ID == "c3" {
		t.Fatal("left the process manager")
	}
	// A new local terminal always does, also with the reopening of another one on its way.
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "l1", Title: "l1", Local: true, Terminal: newTerminal(t, "$ ")}})
	tt.Frame()
	palette(tt, "重新连接")
	click(t, tt, "结束并重新打开")
	click(t, tt, "Terminal")
	tt.Type("x")
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "l2", Title: "l2", Local: true, Terminal: newTerminal(t, "$ ")}})
	tt.Frame()
	if a.Tabs[a.Active].ID != "l2" {
		t.Fatal("the new terminal stayed behind", a.Active)
	}
}

// The process manager of one host shows nothing chosen on another, and a signal names the host it goes to.
func TestProcessDetailsStayWithTheirHost(t *testing.T) {
	_, p, tt := fixture(t)
	for _, id := range []string{"one", "two"} {
		session(t, p, tt, id, id, remoteHost(id))
		palette(tt, "进程管理器")
		snap := monitorSnapshot(time.Now(), 0)
		snap.Processes = []monitor.Process{{PID: 812, User: "u", Command: "server-of-" + id}}
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: id, Snapshot: snap}})
		tt.Frame()
	}
	click(t, tt, "进程 · one")
	click(t, tt, "搜索进程")
	tt.Type("server")
	tt.RightClick("server-of-one")
	tt.ChooseMenuItem("详细信息")
	has(t, tt, "进程详情")
	click(t, tt, "进程 · two")
	if tt.HasText("进程详情") {
		t.Fatal("the details of another host's process")
	}
	if v, _ := pmAccess(tt, ui.RoleTextField, "搜索进程"); v.Value != "" {
		t.Fatal("the search of another host", v.Value)
	}
	tt.RightClick("server-of-two")
	if e := tt.ChooseMenuItem("发送信号", "TERM"); e != nil {
		t.Fatal(e)
	}
	has(t, tt, "向 two 的进程 812 发送 TERM？")
	click(t, tt, "取消")
	click(t, tt, "进程 · one")
	click(t, tt, "结束进程…")
	has(t, tt, "向 one 的进程 812 发送 TERM？")
}

// The palette puts what matches best first: Enter on a host's whole name connects to that host, whatever was
// connected to last and however many others have its letters.
func TestPalettePutsTheBestMatchFirst(t *testing.T) {
	p := newPlatform(t)
	want := saveHost(t, p, model.Connection{Name: "web-1", Host: "10.9.0.1", User: "u"})
	var recent []string
	for _, n := range []string{"a-web-backup-1", "web-10", "worker-eu-b-12"} {
		recent = append(recent, saveHost(t, p, model.Connection{Name: n, Host: n + ".example", User: "u"}).ID)
	}
	for i := range 40 { // more than the list holds, all before it by name
		saveHost(t, p, model.Connection{Name: "a-w-e-b---1-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Host: "h", User: "u"})
	}
	p.SaveUIState("recent", strings.Join(recent, "\n"))
	p.SaveCommand(model.Command{Name: "清理", Text: "wipe everything but -- 1", Group: "默认"})
	_, tt := start(p)
	session(t, p, tt, "s", "worker-eu-b-12", remoteHost("worker-eu-b-12")) // found by its letters alone
	tt.Key(appMod(), ui.KeyK)
	tt.Type("web-1")
	if tt.HasText("清理") {
		t.Fatal("letters scattered in a snippet's text")
	}
	tt.Key(0, ui.KeyEnter)
	if len(p.connects) != 1 || p.connects[0].ID != want.ID {
		t.Fatal("connected to", p.connects)
	}
	// Its open session goes before it.
	session(t, p, tt, "w", "web-1", want)
	palette(tt, "web-1")
	if len(p.connects) != 1 {
		t.Fatal("connected again")
	}
}

// Renaming a tab gives the keyboard back to the terminal, whether it is kept or cancelled.
func TestRenameGivesTheKeyboardBack(t *testing.T) {
	_, p, tt := fixture(t)
	s, far := typed(t, p, tt, "one", remoteHost("one"))
	for _, end := range []ui.Key{ui.KeyEnter, ui.KeyEscape} {
		if e := tt.RightClick(s.Title); e != nil {
			t.Fatal(e)
		}
		tt.ChooseMenuItem("重命名")
		tt.Type("new")
		tt.Key(0, end)
		tt.Type("ls")
		receives(t, far, "ls")
	}
}

// The keys that go from tab to tab reach every tab of the strip.
func TestTabKeysReachToolsAndDocuments(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	session(t, p.fakePlatform, tt, "two", "two", remoteHost("two"))
	palette(tt, "进程管理器")
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	shown := func() string {
		tt.Frame()
		for _, v := range tt.AccessAll() {
			if v.Role == ui.RoleTab && v.Selected {
				return v.Name
			}
		}
		return ""
	}
	all := []string{"one", "two", "进程 · two", "app.conf"}
	for i, k := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4} {
		if tt.Key(ui.Cmd, k); shown() != all[i] {
			t.Fatal("⌘", i+1, shown())
		}
	}
	tt.Key(ui.Cmd, ui.Key1)
	if tt.Key(ui.Cmd, ui.Key9); shown() != "app.conf" {
		t.Fatal("⌘9 is the last", shown())
	}
	var next, back []string
	for range all {
		tt.Key(ui.Ctrl, ui.KeyPageDown)
		next = append(next, shown())
	}
	for range all {
		tt.Key(ui.Ctrl, ui.KeyPageUp)
		back = append(back, shown())
	}
	if !slices.Equal(next, all) || !slices.Equal(back, []string{"进程 · two", "two", "one", "app.conf"}) {
		t.Fatal(next, back)
	}
	// Ctrl+Tab goes back and forth between a terminal and the file, which takes the keyboard.
	tt.Key(ui.Cmd, ui.Key1)
	swap := func() string {
		tt.Key(ui.Ctrl, ui.KeyTab)
		has(t, tt, "最近使用 · 松开 Ctrl 切换 · Esc 取消")
		tt.CodeUp(0, ui.CodeControlLeft)
		return shown()
	}
	if got := swap(); got != "app.conf" {
		t.Fatal(got)
	}
	tt.Type("x")
	if a.DirtyDocumentCount() != 1 {
		t.Fatal("the file did not take the keyboard")
	}
	if got := swap(); got != "one" {
		t.Fatal(got)
	}
}

// Closing the find bar ends the search in every tab it went to; its key goes back to the field first.
func TestFindBarKeyAndClose(t *testing.T) {
	a, p, tt := fixture(t)
	for _, id := range []string{"one", "two"} {
		session(t, p, tt, id, id, remoteHost(id)).Terminal.Feed([]byte("error\r\n"))
	}
	key := func() { tt.Key(ui.Cmd|ui.Shift, ui.KeyF) }
	key()
	tt.Type("err")
	click(t, tt, "one") // the terminal has the keyboard, and is searched too
	key()
	tt.Type("or")
	if v, _ := pmAccess(tt, ui.RoleTextField, "查找终端内容"); !strings.Contains(v.Value, "or") || len(v.Value) != 5 {
		t.Fatalf("the field reads %q", v.Value)
	}
	key()
	for _, s := range a.Tabs {
		if got := s.Terminal.SearchStatus().Text; got != "" {
			t.Fatal(s.ID, "is still searched for", got)
		}
	}
}

// 复制会话 shows the 连接中 tab a connection has, with its cancel.
func TestCloneSessionShowsConnecting(t *testing.T) {
	p := newPlatform(t)
	host := saveHost(t, p, model.Connection{Name: "web", Host: "web.example", User: "u"})
	_, tt := start(p)
	session(t, p, tt, "one", "web", host)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyD)
	has(t, tt, "连接中 web")
	click(t, tt, "取消连接 web")
	if tt.HasText("连接中 web") || !slices.Equal(p.cancelled, []string{host.ID}) {
		t.Fatal("cancel", p.cancelled)
	}
	palette(tt, "复制会话")
	has(t, tt, "连接中 web")
	session(t, p, tt, "two", "web", host)
	if tt.HasText("连接中 web") || p.cloned != 2 {
		t.Fatal("the tab came", p.cloned)
	}
}

// The last run's tabs come back in their order, whichever host answers first, several of one host included.
func TestRestoredTabsKeepTheirOrder(t *testing.T) {
	p := newPlatform(t)
	host := map[string]model.Connection{}
	for _, n := range []string{"one", "two", "bad"} {
		host[n] = saveHost(t, p, model.Connection{Name: n, Host: n, User: "u"})
	}
	prefs := p.Preferences()
	prefs.RestoreTabs = true
	p.SavePreferences(prefs)
	p.SaveUIState("tabs", strings.Join([]string{host["one"].ID, "local", host["bad"].ID, host["two"].ID, host["one"].ID}, "\n"))
	p.SaveUIState("recent", host["two"].ID)
	a, tt := start(p)
	tt.Frame()
	session(t, p, tt, "T", "two", host["two"])
	session(t, p, tt, "L", "local", model.Connection{})
	session(t, p, tt, "O", "one", host["one"])
	fails(t, p, tt, "bad", "connection refused", false)
	session(t, p, tt, "P", "one", host["one"])
	if ids(a) != "OLTP" || a.Active != 0 || len(p.connects) != 4 {
		t.Fatal(ids(a), a.Active, len(p.connects))
	}
	if got := p.UIState("recent"); got != host["two"].ID {
		t.Fatal("最近连接 changed", got)
	}
	session(t, p, tt, "B", "bad", host["bad"]) // connected to later: a tab like any other
	if ids(a) != "OLTPB" || a.Active != 4 {
		t.Fatal(ids(a), a.Active)
	}
}

// The menu of the tab that shows names its keys; they would act on another tab than a menu elsewhere is of.
func TestTabMenuNamesTheKeysOfTheShownTab(t *testing.T) {
	_, p, _ := fixture(t)
	a := appui.New(p)
	tt := ui.NewTester(func(c *ui.Context) { c.SetMenuPresentation(ui.PopoverMenus); a.View(c) }, 1280, 800)
	session(t, p, tt, "one", "one", remoteHost("one"))
	session(t, p, tt, "two", "two", remoteHost("two"))
	keys := func(tab string) int {
		tt.RightClick(tab)
		tt.Frame()
		n := 0
		for _, s := range tt.Texts() { // as the menu writes them: ⇧⌘D, ⌘W
			if (strings.HasPrefix(s, "Ctrl+") || strings.ContainsRune(s, '⌘')) && (strings.HasSuffix(s, "D") || strings.HasSuffix(s, "W")) {
				n++
			}
		}
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
		return n
	}
	if on, off := keys("two"), keys("one"); on != 2 || off != 0 {
		t.Fatal(on, off, tt.Texts())
	}
	for title, key := range map[string]string{"复制会话": findKey("D"), "关闭标签页": paletteKey("W"), "命令库": findKey("S"), "状态监控": findKey("M")} {
		tt.Key(appMod(), ui.KeyK)
		tt.Type(title)
		has(t, tt, title, key)
		tt.Key(0, ui.KeyEscape)
	}
}

// The address's tooltip has all of it, which the column cuts.
func TestAddressTooltipHasTheWholeAddress(t *testing.T) {
	_, p, tt := fixture(t)
	host := remoteHost("one")
	host.Host = "ec2-54-210-14-17.compute-1.amazonaws.com"
	session(t, p, tt, "one", "one", host)
	if info, _ := tt.Access("复制地址 u@" + host.Host); !strings.HasPrefix(info.Description, "u@"+host.Host+"\n点击复制") {
		t.Fatalf("%q", info.Description)
	}
}

// findKey is a ⌘⇧ (Ctrl+Shift) shortcut as this system writes it.
func findKey(letter string) string {
	if runtime.GOOS == "darwin" {
		return "⌘⇧" + letter
	}
	return "Ctrl+Shift+" + letter
}

// The question a menu's reconnect asks gives the keyboard back to the terminal.
func TestReconnectGivesTheTerminalTheKeyboard(t *testing.T) {
	_, p, tt := fixture(t)
	one, old := typed(t, p, tt, "one", remoteHost("one"))
	tt.RightClick("one")
	tt.ChooseMenuItem("重新连接")
	click(t, tt, "取消")
	tt.Type("ab")
	receives(t, old, "ab")
	tt.RightClick("one")
	tt.ChooseMenuItem("重新连接")
	click(t, tt, "断开并重新连接")
	near, far := net.Pipe()
	term, e := terminal.New(terminal.Options{Conn: near, NoClipboardWrite: true, Padding: kit.TerminalPadding})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { far.Close(); term.Close() })
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "one2", Replaces: "one", Title: "one", Terminal: term, Connection: one.Connection}})
	tt.Frame()
	tt.Type("ls")
	receives(t, far, "ls")
}
