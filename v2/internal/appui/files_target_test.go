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
