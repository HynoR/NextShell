package appui

import (
	"path"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

// Files go to the folder shown when 上传 was clicked, and nowhere while the session's own list is on its way:
// the path at hand is then the last server's. 刷新 stays, as the way out of a list that failed.
func TestUploadGoesToTheFolderClickedIn(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	var chosen func([]string)
	a.PickFiles = func(_ FilePick, done func([]string)) { chosen = done }
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/srv/app"}})
	tt := pnView(a, 1000, 400, func(c *ui.Context) {
		ui.Row(c).Children(func() { a.filesActions(c) })
	})
	tt.Frame()
	if e := tt.Click("上传"); e != nil {
		t.Fatal(e)
	}
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/elsewhere"}}) // it moves while the panel is open
	chosen([]string{"/l/f.txt"})
	if len(p.queued) != 1 || p.queued[0].Remote != "/srv/app/f.txt" {
		t.Fatal(p.queued)
	}
	a.Active = 1
	tt.Frame()
	if at, _ := tt.Access("上传"); !at.Disabled {
		t.Fatal("上传 before the list of the session in front")
	}
	if e := tt.Click("更多操作"); e != nil {
		t.Fatal(e)
	}
	for _, m := range []string{"上传文件…", "新建目录…", "在终端中 cd 到此处"} {
		if e := tt.ChooseMenuItem(m); e == nil {
			t.Fatal("offered before the list:", m)
		}
	}
	if e := tt.ChooseMenuItem("刷新"); e != nil {
		t.Fatal(e)
	}
	if got := p.listed[len(p.listed)-1]; got != "two:." {
		t.Fatal("刷新 asked for", got)
	}
}

// 新建 makes its file where the dialog was opened, whatever tab and folder have come to the front since.
func TestNewFileGoesToTheFolderTheDialogWasOpenedOn(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/srv"}})
	a.openFileDialog("create", sftpfs.Entry{})
	a.Active = 1
	a.files.handle(a, Event{Files: &FileListing{Session: "two", Path: "/tmp"}})
	a.files.dialog.text = "x"
	a.runFileDialog(a.files.dialog.session)
	if a.files.dialog.session != "one" || !slices.Equal(p.actions, [][3]string{{"create", "/srv/x", ""}}) {
		t.Fatal(p.actions)
	}
}

// A refresh that comes late does not take the list back, nor cancel the folder asked for since; a folder long
// in coming shows as on its way.
func TestALateRefreshDoesNotMoveTheList(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one")
	now := time.Now()
	a.Clock = func() time.Time { return now }
	answer := func(dir string, seq int) {
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: dir, Seq: seq, Entries: []sftpfs.Entry{{Name: "f", Path: path.Join(dir, "f")}}}})
	}
	last := func() int { return p.asks[len(p.asks)-1].seq }
	a.listFiles("one", "/srv")
	answer("/srv", last())
	tt := pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) })
	a.listFiles("one", "/srv/new")
	want := last()
	a.refreshList() // an upload into /srv ended meanwhile
	tt.Frame()
	if _, slow := tt.Access("正在读取目录"); slow {
		t.Fatal("on its way at once")
	}
	now = now.Add(time.Second)
	tt.Frame()
	if _, slow := tt.Access("正在读取目录"); !slow {
		t.Fatal("nothing says the folder is on its way")
	}
	answer("/srv/new", want)
	answer("/srv", 0)
	tt.Frame()
	if a.files.path != "/srv/new" || a.files.entries[0].Path != "/srv/new/f" {
		t.Fatal("the list went to", a.files.path, a.files.entries)
	}
	if _, slow := tt.Access("正在读取目录"); slow {
		t.Fatal("still on its way")
	}
}

// A folder that comes while another tab is in front is asked for again on the way back to its tab.
func TestAListMissedInTheBackgroundIsAskedForAgain(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	tt := pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) })
	tt.Frame()
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/", Seq: p.asks[0].seq}})
	a.Active = 1
	tt.Frame()
	ask := p.asks[len(p.asks)-1]
	a.Active = 0
	a.files.handle(a, Event{Files: &FileListing{Session: "two", Path: "/", Seq: ask.seq}})
	n := len(p.asks)
	a.Active = 1
	tt.Frame()
	if len(p.asks) != n+1 || p.asks[n].session != "two" {
		t.Fatal("two shows a spinner for ever", p.asks)
	}
}

// A reconnect keeps SFTP in its folder, with its history, and the transfers' way to their files.
func TestReconnectKeepsTheFolderAndTheTransfers(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one")
	for _, dir := range []string{"/srv", "/srv/app"} {
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: dir}})
	}
	a.queue(TransferRequest{Session: "one", Kind: "upload", Local: "/l/x", Remote: "/srv/app/x"})
	a.files.clipboard = remoteClipboard{Session: "one", Paths: []string{"/srv/f"}}
	a.files.rehome("one", "again")
	a.Tabs[0].ID = "again"
	pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) }).Frame()
	if len(p.asks) == 0 || p.asks[0].session != "again" || p.asks[0].dir != "/srv/app" {
		t.Fatal("asked for", p.asks)
	}
	a.files.handle(a, Event{Files: &FileListing{Session: "again", Path: "/srv/app", Seq: p.asks[0].seq}})
	spot := fileSpot{"again", "/srv/app"}
	if !slices.Equal(a.files.back["again"], []string{"/srv"}) || a.files.ends["job1"].spot != spot || a.files.landing["job1"] != spot || a.files.clipboard.Session != "again" {
		t.Fatal(a.files.back, a.files.ends, a.files.landing, a.files.clipboard)
	}
}

// 不再询问 is about sessions: a transfer under way still asks, on closing its tab and on quitting.
func TestATransferUnderWayAsksBeforeClosing(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two", "three")
	a.Prefs.NoTabConfirm, a.Prefs.NoCloseConfirm = true, true
	p.jobs = []transfer.Job{{ID: "j", State: "running", Session: "one", Target: "two"}}
	tt := pnView(a, 1000, 600, func(c *ui.Context) { a.dialogsView(c) })
	for _, id := range []string{"one", "two"} {
		a.requestClose(id)
		tt.Frame()
		if !tt.HasText("关闭会中断 1 个进行中的传输。") || tt.HasText("不再询问") {
			t.Fatal(tt.Texts())
		}
		a.tabs.ask = nil
	}
	if !a.ExitNeedsConfirm() {
		t.Fatal("quitting did not ask")
	}
	a.ConfirmExit = true
	tt.Frame()
	if !tt.HasText("1 个进行中的传输。退出会断开所有连接") {
		t.Fatal(tt.Texts())
	}
	p.jobs[0].State = "done"
	if a.ExitNeedsConfirm() {
		t.Fatal("asked with nothing under way")
	}
}

// Following a terminal into a folder SFTP cannot open leaves the session's first list, as a toast does.
func TestFollowWaitsForTheFirstList(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one")
	a.files.follow = true
	p.dirs["one"] = "/root"
	tt := pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) })
	tt.Frame()
	if !slices.Equal(p.listed, []string{"one:."}) {
		t.Fatal(p.listed)
	}
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/home/u", Seq: p.asks[0].seq}})
	tt.Frame()
	if p.asks[1].dir != "/root" || p.asks[1].seq == 0 { // the tree's own come after
		t.Fatal("did not follow", p.asks)
	}
	a.files.handle(a, Event{FilesFailed: &FileFailure{Session: "one", Path: "/root", Seq: p.asks[1].seq, Err: "sftp: permission denied"}})
	if a.files.path != "/home/u" || a.files.failed["one"] != "" {
		t.Fatal(a.files.path, a.files.failed)
	}
}

// A folder clicked and unfolded in the tree at once is asked for twice: each failure ends its own request.
func TestAFailedFolderOfTheTreeEndsTheWait(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one")
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/"}})
	a.listFiles("one", "/root")
	tree := a.files.tree("one")
	tree.peeks["/root"] = true
	fail := func(seq int) {
		a.files.handle(a, Event{FilesFailed: &FileFailure{Session: "one", Path: "/root", Seq: seq, Err: "sftp: permission denied"}})
	}
	fail(p.asks[len(p.asks)-1].seq)
	if !a.files.waiting.IsZero() || !tree.peeks["/root"] {
		t.Fatal("the tree took the failure of the click")
	}
	fail(0)
	if tree.failed["/root"] == "" {
		t.Fatal("the tree does not say why")
	}
}

// The first frame of a tab brought back is of its own list, and an answer still on its way for the other
// tab's folder neither moves it nor puts its rows there.
func TestALateAnswerStaysWithItsSession(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	answer := func(session, dir string, seq int, name string) {
		a.files.handle(a, Event{Files: &FileListing{Session: session, Path: dir, Seq: seq, Entries: []sftpfs.Entry{{Name: name, Path: path.Join(dir, name)}}}})
	}
	shows := func(session, dir, name string) {
		t.Helper()
		if s := &a.files; s.session != session || s.path != dir || len(s.entries) != 1 || s.entries[0].Name != name {
			t.Fatal("shows", s.session, s.path, s.entries)
		}
	}
	answer("one", "/srv", 0, "old")
	a.Active = 1
	a.listFiles("two", ".")
	answer("two", "/srv", a.files.asked, "two")
	frames := 0
	tt := pnView(a, 1000, 400, func(c *ui.Context) {
		a.filesActions(c)
		a.filesPanel(c)
		if frames++; a.files.session != a.activeID() {
			t.Error("a frame without the list of the tab in front")
		}
	})
	tt.Frame()
	a.listFiles("two", "/etc")
	late := a.files.asked
	a.Active = 0
	tt.Frame()
	shows("one", "/srv", "old")
	first := a.files.asked
	answer("two", "/etc", late, "late")
	shows("one", "/srv", "old")
	a.listFiles("one", "/opt")
	answer("one", "/srv", first, "new") // its rows are of the folder shown: they are taken
	shows("one", "/srv", "new")
	answer("one", "/opt", a.files.asked, "opt")
	answer("one", "/srv", first, "newer")
	shows("one", "/opt", "opt")
	a.listFiles("one", "/srv") // the late one is what is known last
	shows("one", "/srv", "newer")
	if frames == 0 {
		t.Fatal("nothing was drawn")
	}
}

// Each session follows its own terminal: back on a tab, the list stays in the folder browsed to, unless that
// terminal went elsewhere meanwhile.
func TestFollowingIsPerSession(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	a.files.follow = true
	p.dirs["one"], p.dirs["two"] = "/one", "/two"
	tt := pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) })
	settle := func() { // every folder asked for lands
		for range 4 {
			tt.Frame()
			for _, ask := range p.asks {
				a.files.handle(a, Event{Files: &FileListing{Session: ask.session, Path: ask.dir, Seq: ask.seq}})
			}
			p.asks = nil
		}
	}
	settle()
	a.listFiles("one", "/browsed")
	settle()
	a.Active = 1
	settle()
	if a.files.path != "/two" {
		t.Fatal("two did not follow", a.files.path)
	}
	a.Active = 0
	settle()
	if a.files.path != "/browsed" {
		t.Fatal("the switch moved the list to", a.files.path)
	}
	a.Active = 1
	settle()
	p.dirs["one"] = "/one/new"
	a.Active = 0
	settle()
	if a.files.path != "/one/new" {
		t.Fatal("did not follow the terminal that moved", a.files.path)
	}
}

// 查看 on a transfer of another tab goes to its folder, not to the folder that tab was in, and is a move there.
func TestShowingATransferOfAnotherTabGoesToItsFolder(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/srv"}})
	a.Active = 1
	a.files.handle(a, Event{Files: &FileListing{Session: "two", Path: "/tmp"}})
	a.files.ends["job"] = transferEnd{spot: fileSpot{"one", "/up"}}
	tt := pnView(a, 1000, 400, func(c *ui.Context) {
		a.revealTransfer(c, "job")
		a.filesPanel(c)
	})
	tt.Frame()
	if e := tt.Click("在 SFTP 中显示"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	if a.files.session != "one" || a.files.path != "/srv" {
		t.Fatal("until it comes, shows", a.files.session, a.files.path)
	}
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/up", Seq: a.files.asked}})
	if a.files.path != "/up" || !slices.Equal(a.files.back["one"], []string{"/srv"}) {
		t.Fatal(a.files.path, a.files.back)
	}
}

// A closed tab's listings are freed, and one still on its way is not kept. A reconnect is no close: the list
// shows from the cache under the new ID.
func TestCachedListingsGoWithTheTabAndStayOverAReconnect(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one", "two")
	list := func(session, dir string) {
		a.files.handle(a, Event{Files: &FileListing{Session: session, Path: dir, Entries: []sftpfs.Entry{{Name: "f", Path: path.Join(dir, "f")}}}})
	}
	list("one", "/srv")
	a.files.followed["one"] = "/home"
	a.files.rehome("one", "again")
	a.Tabs[0].ID = "again"
	if a.files.cache["one"] != nil || a.files.followed["again"] != "/home" {
		t.Fatal(a.files.cache, a.files.followed)
	}
	tt := pnView(a, 1000, 400, func(c *ui.Context) { a.filesPanel(c) })
	tt.Frame()
	if a.files.session != "again" || !tt.HasText("f") {
		t.Fatal("not shown from the cache", a.files.session, tt.Texts())
	}
	a.closeTabID("again")
	list("again", "/srv")
	if len(a.files.cache) != 0 || len(a.files.followed) != 0 {
		t.Fatal("kept", a.files.cache, a.files.followed)
	}
}

// Only the folders of 历史目录 are kept.
func TestCachedListingsAreBounded(t *testing.T) {
	p := newPnPlat()
	a := pnApp(p, "one")
	for i := range 2 * recentDepth {
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/d" + string(rune('a'+i))}})
	}
	a.files.asked++ // what comes with 0 is now for the tree
	a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/peeked"}})
	if n := len(a.files.cache["one"]); n != recentDepth || a.files.cached("one", "/peeked") != nil || a.files.cached("one", a.files.path) == nil {
		t.Fatal(n, a.files.recent)
	}
}
