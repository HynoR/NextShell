package appui_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

func TestFirstListingFailureShowsReasonAndRetries(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	if tt.HasText("无法读取目录") {
		t.Fatal("an error before any failure")
	}
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: ".", Err: `sftp: "permission denied" (SSH_FX_PERMISSION_DENIED)`}})
	tt.Frame()
	has(t, tt, "无法读取目录 ~", "权限不足", "重试", "前往根目录 /", "输入路径…")
	if tt.HasText("回到主目录") {
		t.Fatal("the home directory itself failed: there is nowhere else to go back to")
	}
	// The address bar names the folder asked for, not a crumb of another list; there is no folder above.
	if _, ok := tt.Find("远程目录 ~"); !ok {
		t.Fatal("the address bar does not say ~", tt.Texts())
	}
	if info, _ := tt.Access("上级目录"); !info.Disabled {
		t.Fatal("上级目录 is offered before any list", info)
	}
	click(t, tt, "前往根目录 /")
	if p.listed[len(p.listed)-1] != "one:/" {
		t.Fatal("the root was not asked for", p.listed)
	}
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: ".", Err: `sftp: "permission denied" (SSH_FX_PERMISSION_DENIED)`}})
	tt.Frame()
	click(t, tt, "输入路径…")
	tt.Type("/srv")
	tt.Key(0, ui.KeyEnter)
	if p.listed[len(p.listed)-1] != "one:/srv" {
		t.Fatal("a typed path from the error page", p.listed)
	}
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: ".", Err: `sftp: "permission denied" (SSH_FX_PERMISSION_DENIED)`}})
	tt.Frame()
	n := len(p.listed)
	click(t, tt, "重试")
	if len(p.listed) != n+1 || p.listed[n] != "one:." {
		t.Fatal("retry did not list again", p.listed)
	}
	if tt.HasText("无法读取目录") {
		t.Fatal("the error stays while the retry is on its way")
	}
	// The remembered folder is gone: the home directory is one click away.
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: ".", Err: "ssh: subsystem request failed"}})
	tt.Frame()
	has(t, tt, "服务器未启用 SFTP 服务")
	listing(p, tt, "one", "/home/u", sftpfs.Entry{Name: "a.txt", Path: "/home/u/a.txt"})
	has(t, tt, "a.txt")
	if tt.HasText("无法读取目录") {
		t.Fatal("a listing that arrives clears the error")
	}
	// A folder opened from a list that shows is a toast; the list stays.
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: "/root", Err: "permission denied"}})
	tt.Frame()
	has(t, tt, "a.txt", "权限不足")
	if tt.HasText("无法读取目录") {
		t.Fatal("a failed folder replaced a list that works")
	}
}

func TestTreeFolderThatFailsOffersRetryInPlace(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/var/log", sftpfs.Entry{Name: "nginx", Path: "/var/log/nginx", Directory: true})
	// The folders above /var/log were asked for the tree alone; /var is refused.
	if !slices.Contains(p.listed, "one:/var") {
		t.Fatal("the tree did not ask for /var", p.listed)
	}
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: "/var", Err: `sftp: "permission denied"`}})
	tt.Frame()
	has(t, tt, "无法读取，点击重试", "/var/log") // the list is untouched
	if tt.HasText("无法读取目录") {
		t.Fatal("a tree folder took the pane")
	}
	n := len(p.listed)
	click(t, tt, "重试读取 /var")
	tt.Frame()
	if p.listed[len(p.listed)-1] != "one:/var" || len(p.listed) != n+1 {
		t.Fatal("retry", p.listed)
	}
	if tt.HasText("无法读取，点击重试") {
		t.Fatal("the failure stays while the retry is on its way")
	}
}

// removalPlatform counts and cancels without a server.
type removalPlatform struct {
	*fakePlatform
	counts    [][]string
	gaveUp    int
	cancelled []string
}

func (p *removalPlatform) CountRemoval(session string, paths []string) func() {
	p.counts = append(p.counts, paths)
	return func() { p.gaveUp++ }
}
func (p *removalPlatform) CancelTransfer(id string) { p.cancelled = append(p.cancelled, id) }

func removalFixture(t *testing.T) (*removalPlatform, *ui.Tester) {
	t.Helper()
	p := &removalPlatform{fakePlatform: newPlatform(t)}
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p.fakePlatform, tt, "one", "/d", sftpfs.Entry{Name: "src", Path: "/d/src", Directory: true}, sftpfs.Entry{Name: "a.txt", Path: "/d/a.txt"})
	return p, tt
}
func deleteRow(t *testing.T, tt *ui.Tester, row string) {
	t.Helper()
	if e := tt.RightClick(row); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("删除…"); e != nil {
		t.Fatal(e)
	}
}

func TestDeletingAFolderCountsFirstThenRemovesWithProgress(t *testing.T) {
	p, tt := removalFixture(t)
	deleteRow(t, tt, "打开 src")
	has(t, tt, "正在统计待删除项…")
	if len(p.counts) != 1 || !slices.Equal(p.counts[0], []string{"/d/src"}) || len(p.actions) != 0 {
		t.Fatal("the folder is counted before anything is deleted", p.counts, p.actions)
	}
	if tt.HasText("删除后无法恢复") {
		t.Fatal("the confirm came before the count")
	}
	p.events = append(p.events, appui.Event{Removal: &appui.RemovalCount{Session: "one", Targets: []appui.RemovalTally{{Path: "/d/src", Files: 12, Dirs: 3}}}})
	tt.Frame()
	has(t, tt, "删除 one 上的文件", "将删除「src」，共 12 个文件、3 个目录。\n删除后无法恢复。")
	if tt.HasText("只能删除") {
		t.Fatal("the old limit is still in the copy")
	}
	click(t, tt, "删除 1 项")
	want := appui.TransferRequest{Session: "one", Kind: "remove", Remote: "/d/src", Items: 15}
	if len(p.queued) != 1 || p.queued[0] != want || len(p.actions) != 0 {
		t.Fatal("the folder is deleted by a job that knows what to expect", p.queued, p.actions)
	}
	// Progress in the footer, and a way to stop it.
	p.jobs = []transfer.Job{{ID: "job", State: "running", Items: true, Bytes: 5, Total: 15, Attempt: 1}}
	tt.Frame()
	has(t, tt, "正在删除 5 / 15 项")
	click(t, tt, "取消删除")
	if !slices.Equal(p.cancelled, []string{"job"}) {
		t.Fatal("cancel", p.cancelled)
	}
	// However it ends, the folder is listed again.
	n := len(p.listed)
	p.jobs[0].State = "cancelled"
	tt.Frame()
	if len(p.listed) != n+1 || p.listed[n] != "one:/d" || tt.HasText("正在删除") {
		t.Fatal("not refreshed when the delete ended", p.listed[n:])
	}
}

func TestDeleteCountCanBeGivenUpAndFailuresShow(t *testing.T) {
	p, tt := removalFixture(t)
	deleteRow(t, tt, "打开 src")
	click(t, tt, "取消统计")
	if p.gaveUp != 1 || tt.HasText("正在统计") {
		t.Fatal("not given up", p.gaveUp)
	}
	p.events = append(p.events, appui.Event{Removal: &appui.RemovalCount{Session: "one", Targets: []appui.RemovalTally{{Path: "/d/src", Files: 1, Dirs: 1}}}})
	tt.Frame()
	if tt.HasText("删除后无法恢复") {
		t.Fatal("a count nobody waits for opened a confirm")
	}
	deleteRow(t, tt, "打开 src")
	p.events = append(p.events, appui.Event{Removal: &appui.RemovalCount{Session: "one", Err: `sftp: "permission denied" (SSH_FX_PERMISSION_DENIED)`}})
	tt.Frame()
	has(t, tt, "权限不足")
	if tt.HasText("正在统计") || tt.HasText("删除后无法恢复") {
		t.Fatal("a failed count leaves the footer or a confirm", tt.Texts())
	}
	// A selection of plain files needs no count.
	deleteRow(t, tt, "选择 a.txt")
	has(t, tt, "将删除「a.txt」。\n删除后无法恢复。")
	if len(p.counts) != 2 {
		t.Fatal("files were counted", p.counts)
	}
}

func TestFileKeysDeleteRenameAndParent(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv/app", sftpfs.Entry{Name: "a.txt", Path: "/srv/app/a.txt"}, sftpfs.Entry{Name: "b.txt", Path: "/srv/app/b.txt"})
	click(t, tt, "选择 a.txt")
	tt.Key(0, ui.KeyDelete)
	has(t, tt, "删除 one 上的文件", "将删除「a.txt」。\n删除后无法恢复。")
	click(t, tt, "删除 1 项")
	if len(p.actions) != 1 || p.actions[0] != [3]string{"remove", "/srv/app/a.txt", ""} {
		t.Fatal("delete key", p.actions)
	}
	// Two rows chosen: both are asked about.
	click(t, tt, "选择 a.txt")
	if e := tt.ClickWith(ui.Cmd, "选择 b.txt"); e != nil {
		t.Fatal(e)
	}
	tt.Key(ui.Cmd, ui.KeyBackspace) // the Mac's delete key
	has(t, tt, "将删除「a.txt」、「b.txt」。\n删除后无法恢复。")
	click(t, tt, "取消")
	// F2 renames the row in place; the name has the keys while it is typed.
	click(t, tt, "选择 b.txt")
	tt.Key(0, ui.KeyF2)
	has(t, tt, "重命名 b.txt")
	n := len(p.listed)
	tt.Key(0, ui.KeyBackspace)
	tt.Key(0, ui.KeyDelete)
	if len(p.listed) != n || tt.HasText("删除 one 上的文件") {
		t.Fatal("Backspace and Delete in the name acted on the list", p.listed[n:])
	}
	tt.Key(0, ui.KeyEscape)
	if tt.HasText("重命名 b.txt") {
		t.Fatal("Escape keeps the name open")
	}
	// Backspace goes up, and stops at the root.
	click(t, tt, "选择 b.txt")
	tt.Key(0, ui.KeyBackspace)
	if p.listed[len(p.listed)-1] != "one:/srv" {
		t.Fatal("backspace", p.listed)
	}
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "app", Path: "/srv/app", Directory: true}, sftpfs.Entry{Name: "c.txt", Path: "/srv/c.txt"})
	click(t, tt, "选择 c.txt")
	tt.Key(0, ui.KeyBackspace)
	if p.listed[len(p.listed)-1] != "one:/" {
		t.Fatal("backspace again", p.listed)
	}
	listing(p, tt, "one", "/", sftpfs.Entry{Name: "srv", Path: "/srv", Directory: true}, sftpfs.Entry{Name: "d.txt", Path: "/d.txt"})
	n = len(p.listed)
	click(t, tt, "选择 d.txt")
	tt.Key(0, ui.KeyBackspace)
	if len(p.listed) != n {
		t.Fatal("there is nothing above the root", p.listed[n:])
	}
}

// ⌘F in the list searches the folder shown by name; what does not show is not selected, so no key, button or
// range takes it.
func TestFindInFolder(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	entry := func(name string) sftpfs.Entry { return sftpfs.Entry{Name: name, Path: "/srv/" + name} }
	files := []sftpfs.Entry{entry("app.log"), entry("b.txt"), entry("Error.LOG"), entry("m.txt"), entry("web.log"), entry(".env")}
	listing(p, tt, "one", "/srv", files...)
	find := func(what string) {
		t.Helper()
		click(t, tt, "选择 "+what)
		tt.Key(ui.Cmd, ui.KeyF)
		if !tt.Focused("搜索文件") {
			t.Fatal("⌘F did not open the search")
		}
	}
	if _, ok := tt.Find("搜索文件"); ok {
		t.Fatal("the search shows before it is asked for")
	}
	click(t, tt, "选择 app.log")
	if e := tt.ClickWith(ui.Cmd, "选择 b.txt"); e != nil {
		t.Fatal(e)
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Type("LOG")
	has(t, tt, "app.log", "Error.LOG", "web.log", "3 / 6 项")
	if tt.HasText("b.txt") || tt.HasText("m.txt") {
		t.Fatal("names that do not match show", tt.Texts())
	}

	// What the search hides is no longer selected, whatever shows it again.
	tt.Key(0, ui.KeyEscape)
	has(t, tt, "b.txt", "已选 1 / 6 项")
	find("app.log")
	tt.Type("log")

	// Delete, and a range over the rows between which some are hidden.
	click(t, tt, "删除选中项")
	has(t, tt, "将删除「app.log」。")
	click(t, tt, "取消")
	click(t, tt, "选择 app.log")
	if e := tt.ClickWith(ui.Shift, "选择 web.log"); e != nil {
		t.Fatal(e)
	}
	tt.Key(0, ui.KeyDelete)
	has(t, tt, "将删除「app.log」、「Error.LOG」、「web.log」。")
	click(t, tt, "取消")

	// Escape in a name being typed gives up the name, not the search.
	click(t, tt, "选择 web.log")
	tt.Key(0, ui.KeyF2)
	has(t, tt, "重命名 web.log")
	tt.Key(0, ui.KeyEscape)
	if has(t, tt, "3 / 6 项"); tt.HasText("重命名 web.log") {
		t.Fatal("Escape did not end the rename")
	}

	// A refresh of the folder keeps the search.
	listing(p, tt, "one", "/srv", append(files, entry("new.log"), entry("new.txt"))...)
	has(t, tt, "new.log", "4 / 8 项")
	if tt.HasText("new.txt") {
		t.Fatal("the refresh dropped the search")
	}

	// Escape in the field clears and closes at once, and the list has the keyboard: F2 renames its row.
	find("Error.LOG")
	tt.Key(0, ui.KeyEscape)
	if _, ok := tt.Find("搜索文件"); ok {
		t.Fatal("Escape left the search open")
	}
	has(t, tt, "b.txt", "m.txt", "已选 1 / 8 项")
	tt.Key(0, ui.KeyF2)
	has(t, tt, "重命名 Error.LOG")
	tt.Key(0, ui.KeyEscape)

	// Escape in the list ends the search as well.
	find("app.log")
	tt.Type("log")
	click(t, tt, "选择 web.log")
	tt.Key(0, ui.KeyEscape)
	if _, ok := tt.Find("搜索文件"); ok || !tt.HasText("b.txt") {
		t.Fatal("Escape in the list left the search open")
	}

	// With no match there is no list; Escape brings it back, with nothing hidden still selected or renamed.
	find("m.txt")
	tt.Type("zzz")
	has(t, tt, "没有匹配的文件", "0 / 8 项")
	tt.Key(0, ui.KeyEscape)
	has(t, tt, "m.txt", "8 项")
	tt.Key(0, ui.KeyF2)
	tt.Key(0, ui.KeyDelete)
	if tt.HasText("重命名 ") || tt.HasText("删除后无法恢复") {
		t.Fatal("a row the search had hidden was acted on", tt.Texts())
	}

	// Another folder ends the search, and so does another session.
	find("b.txt")
	tt.Type("b")
	listing(p, tt, "one", "/srv/app", entry("x.txt"))
	if _, ok := tt.Find("搜索文件"); ok || !tt.HasText("x.txt") {
		t.Fatal("the search went along to another folder")
	}
	find("x.txt")
	session(t, p, tt, "two", "two", remoteHost("two"))
	click(t, tt, "one")
	if _, ok := tt.Find("搜索文件"); ok {
		t.Fatal("the search was kept over another session")
	}
}

// ⌘F outside the list is not the list's.
func TestFindInFolderLeavesOtherKeysAlone(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"})
	click(t, tt, "命令输入")
	tt.Key(ui.Cmd, ui.KeyF)
	if _, ok := tt.Find("搜索文件"); ok {
		t.Fatal("⌘F in the command bar opened the file search")
	}
}

// dirPlatform is a shell that tells its folder.
type dirPlatform struct {
	*fakePlatform
	dir string
}

func (p *dirPlatform) SessionDir(string) string { return p.dir }

func TestFollowToggleIsInTheToolbarAndItsTooltipSaysWhatToDo(t *testing.T) {
	const plain, bad = "跟随终端目录", "跟随终端目录（未能配置）"
	p := &dirPlatform{fakePlatform: newPlatform(t)}
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	session(t, p.fakePlatform, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p.fakePlatform, tt, "one", "/srv/app", sftpfs.Entry{Name: "a.txt", Path: "/srv/app/a.txt"})
	click(t, tt, "更多操作")
	if slices.Contains(tt.Menu(), plain) {
		t.Fatal("the toggle is still in the menu", tt.Menu())
	}
	tt.CloseMenu()
	list, _ := tt.Find("选择 a.txt")
	// says checks the button's name and tooltip, that its icon is in the warning color exactly when the set-up
	// failed, and that nothing is said over the list, which stays where it was.
	says := func(name, tip string) {
		t.Helper()
		tt.Move(1, 1)
		tt.Frame()
		info, ok := tt.Access(name)
		if !ok || info.Description != tip && !(tip == name && info.Description == "") {
			t.Fatalf("button %q says %q, want %q", name, info.Description, tip)
		}
		if at, ok := tt.Find("选择 a.txt"); !ok || at != list || tt.HasText("目录跟踪") || tt.HasText("当前目录。") {
			t.Fatal("a banner over the list", at, list, tt.Texts())
		}
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			tt.Frame()
			at, _ := tt.Find(name)
			if got := warm(tt, at); got != (name == bad) {
				t.Fatalf("%q, dark %v: warning color %v", name, dark, got)
			}
		}
		tt.SetDark(false)
		tt.Frame()
	}
	hook := func(e error) {
		p.events = append(p.events, appui.Event{ShellHook: &appui.ShellHookResult{Session: "one", Err: e}})
		tt.Frame()
	}
	how := "按 " + paletteKey("K") + " 搜索「跟随终端目录」"
	// Following is on by default, and tracking sets itself up.
	says(plain, "正在配置目录跟踪…")
	hook(nil)
	says(plain, plain)
	// It could not be: why, in words; a bash login shell never reads "needs bash".
	hook(errors.New(`login shell "fish" is not bash or zsh`))
	says(bad, "目录跟踪只支持 bash 和 zsh")
	hook(errors.New("open sftp: permission denied"))
	says(bad, "未能跟随目录，权限不足\n"+how)
	hook(errors.New("write hook: weird"))
	says(bad, "未能跟随目录，write hook: weird\n"+how)
	hook(errors.New("open sftp: permission denied"))
	// Off, there is nothing to warn of; on again, there is.
	click(t, tt, bad)
	says(plain, plain)
	click(t, tt, plain)
	says(bad, "未能跟随目录，权限不足\n"+how)
	// Manual, and tracking off in the settings: the normal look, and the way to set it up.
	a.Prefs.ShellIntegration = "manual"
	says(plain, how)
	a.Prefs.ShellIntegration = "off"
	says(plain, "目录跟踪已关闭，可在终端设置中开启")
	// The user ran the hook by hand and the shell reports its folder: the list goes there, the button is itself again.
	a.Prefs.ShellIntegration = ""
	says(bad, "未能跟随目录，权限不足\n"+how)
	p.dir = "/var/www"
	tt.Frame()
	if p.listed[len(p.listed)-1] != "one:/var/www" {
		t.Fatal("follow", p.listed)
	}
	says(plain, plain)
}

// warm is whether r holds ink of a warning's hue: red over green over blue, well apart. The accent is blue.
func warm(tt *ui.Tester, r ui.Rect) bool {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			if p := img.RGBAAt(x, y); int(p.R) > int(p.G)+30 && int(p.G) > int(p.B)+30 {
				return true
			}
		}
	}
	return false
}

func TestDeleteConfirmNamesTheServerEvenAfterATabSwitch(t *testing.T) {
	p, tt := removalFixture(t)
	deleteRow(t, tt, "打开 src")
	has(t, tt, "正在统计待删除项…")
	// The count takes a while; meanwhile another server's tab comes to the front.
	session(t, p.fakePlatform, tt, "two", "db-master", remoteHost("two"))
	p.events = append(p.events, appui.Event{Removal: &appui.RemovalCount{Session: "one", Targets: []appui.RemovalTally{{Path: "/d/src", Files: 4, Dirs: 1}}}})
	tt.Frame()
	has(t, tt, "删除 one 上的文件", "将删除「src」，共 4 个文件、1 个目录。\n删除后无法恢复。")
	if tt.HasText("删除 db-master 上的文件") {
		t.Fatal("the confirm names the tab in front, not the server the files are on")
	}
	click(t, tt, "删除 1 项")
	if len(p.queued) != 1 || p.queued[0].Session != "one" {
		t.Fatal("deleted on", p.queued)
	}
}

// linkFixture lists a folder with a link to a folder, a link to a file, a link to nothing and a plain folder.
func linkFixture(t *testing.T) (*fakePlatform, *ui.Tester) {
	t.Helper()
	_, p, tt := fixture(t)
	tt.SetSize(1280, 1100) // every row in view
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/etc/nginx",
		sftpfs.Entry{Name: "conf.d", Path: "/etc/nginx/conf.d", Directory: true},
		sftpfs.Entry{Name: "logs", Path: "/etc/nginx/logs", Directory: true, Symlink: true, Target: "/var/log/nginx"},
		sftpfs.Entry{Name: "default.conf", Path: "/etc/nginx/default.conf", Symlink: true, Target: "sites-available/default", Size: 1536},
		sftpfs.Entry{Name: "stale", Path: "/etc/nginx/stale", Symlink: true, Broken: true, Target: "/srv/gone"})
	return p, tt
}

func TestLinksShowWhereTheyLeadAndOpenAsWhatTheyPointTo(t *testing.T) {
	p, tt := linkFixture(t)
	has(t, tt, "→ /var/log/nginx", "→ sites-available/default", "→ /srv/gone（失效）", "1.5K")
	if tt.HasText("目录 /etc/nginx/logs") {
		t.Fatal("the tree shows real folders only, not links to folders")
	}
	// A link to a folder opens as one, in the list.
	click(t, tt, "打开 logs")
	tt.Key(0, ui.KeyEnter)
	if p.listed[len(p.listed)-1] != "one:/etc/nginx/logs" {
		t.Fatal("link to a folder did not open", p.listed)
	}
	// A link to a file opens in the editor, at the link's own path.
	click(t, tt, "选择 default.conf")
	tt.Key(0, ui.KeyEnter)
	if !slices.Contains(p.opened, "/etc/nginx/default.conf") {
		t.Fatal("link to a file did not open", p.opened)
	}
	// A broken one says so, and opens nothing.
	n := len(p.opened) + len(p.listed)
	click(t, tt, "选择 stale")
	tt.Key(0, ui.KeyEnter)
	has(t, tt, "链接「stale」已失效")
	if len(p.opened)+len(p.listed) != n {
		t.Fatal("a broken link opened something", p.opened, p.listed)
	}
}

func TestLinkMenusOfferWhatTheTargetAllows(t *testing.T) {
	p, tt := linkFixture(t)
	menu := func(row string) []string {
		t.Helper()
		if e := tt.RightClick(row); e != nil {
			t.Fatal(e)
		}
		items := slices.Clone(tt.Menu())
		tt.CloseMenu()
		return items
	}
	for _, v := range []struct {
		row  string
		want []string
		not  []string
	}{
		{"选择 default.conf", []string{"编辑", "远程编辑", "下载到默认目录", "下载到…", "修改权限…", "删除…"}, []string{"发送到其他主机…"}},
		{"打开 logs", []string{"打开", "下载到默认目录", "修改权限…", "删除…"}, []string{"编辑", "发送到其他主机…"}},
		{"选择 stale", []string{"重命名", "删除…"}, []string{"编辑", "打开", "下载到默认目录", "下载到…", "修改权限…"}},
	} {
		got := menu(v.row)
		for _, w := range v.want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: no %q in %q", v.row, w, got)
			}
		}
		for _, w := range v.not {
			if slices.Contains(got, w) {
				t.Errorf("%s: %q should not be offered: %q", v.row, w, got)
			}
		}
	}
	// Downloading a link asks for what it points to, by the link's path.
	if e := tt.RightClick("选择 default.conf"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("下载到默认目录"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	if len(p.queued) != 1 || p.queued[0].Kind != "download" || p.queued[0].Remote != "/etc/nginx/default.conf" {
		t.Fatal("download", p.queued)
	}
	// Deleting a link says it is the link that goes, and is a plain delete: no count of what is behind it.
	deleteRow(t, tt, "打开 logs")
	has(t, tt, "删除 one 上的文件", "将删除「logs」。\n删除后无法恢复。\n符号链接仅删除链接本身，不影响目标文件。")
	click(t, tt, "删除 1 项")
	if len(p.actions) != 1 || p.actions[0] != [3]string{"remove", "/etc/nginx/logs", ""} {
		t.Fatal("delete", p.actions)
	}
}

func TestTreeScrollsTheFolderShownIntoView(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv/app/releases")
	// A long folder list above it: the folder shown is far below the top of the tree.
	var roots []sftpfs.Entry
	for i := range 60 {
		name := fmt.Sprintf("a%02d", i)
		roots = append(roots, sftpfs.Entry{Name: name, Path: "/" + name, Directory: true})
	}
	roots = append(roots, sftpfs.Entry{Name: "srv", Path: "/srv", Directory: true})
	listing(p, tt, "one", "/", roots...)
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "app", Path: "/srv/app", Directory: true})
	listing(p, tt, "one", "/srv/app", sftpfs.Entry{Name: "releases", Path: "/srv/app/releases", Directory: true})
	// Going to another folder shows the list of it; the tree follows to where it is.
	listing(p, tt, "one", "/srv/app/releases", sftpfs.Entry{Name: "v1", Path: "/srv/app/releases/v1", Directory: true})
	tt.Frame()
	if r, ok := tt.Find("目录 /srv/app/releases"); !ok || r.W == 0 || r.H == 0 { // a row scrolled out of the pane has no area
		t.Fatal("the selected folder of the tree is out of sight", r)
	}
}

func TestQueuingManyFilesIsOneToast(t *testing.T) {
	a, p, tt := fixture(t)
	a.PickFiles = func(o appui.FilePick, done func([]string)) {
		done([]string{"/tmp/a.txt", "/tmp/b.txt", "/tmp/c.txt", "/tmp/d.txt", "/tmp/e.txt"})
	}
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "x", Path: "/srv/x"})
	click(t, tt, "上传")
	tt.Frame()
	if len(p.queued) != 5 {
		t.Fatal("queued", p.queued)
	}
	toasts := 0
	for _, s := range tt.Texts() {
		if strings.Contains(s, "已加入") {
			toasts++
			if s != "已加入 5 个传输" {
				t.Fatal(s)
			}
		}
	}
	if toasts != 1 {
		t.Fatal("one toast for five files, got", toasts, tt.Texts())
	}
	// The same goes for several downloads and a paste.
	p.queued = nil
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "x", Path: "/srv/x"}, sftpfs.Entry{Name: "y", Path: "/srv/y"})
	click(t, tt, "选择 x")
	if e := tt.ClickWith(ui.Cmd, "选择 y"); e != nil {
		t.Fatal(e)
	}
	if e := tt.RightClick("选择 y"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("下载到默认目录（2 项）"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	if len(p.queued) != 2 || !tt.HasText("已加入 2 个传输") {
		t.Fatal("two downloads", p.queued, tt.Texts())
	}
}

func TestPermissionsHaveTheirOwnColumn(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "bin", Path: "/srv/bin", Directory: true, Mode: "drwxr-xr-x"}, sftpfs.Entry{Name: "x", Path: "/srv/x", Mode: "-rw-r--r--"}, sftpfs.Entry{Name: "y", Path: "/srv/y"})
	has(t, tt, "权限", "drwxr-xr-x", "-rw-r--r--", "—")
	if info, _ := tt.Access("选择 x"); info.Description != "" { // the mode is in its column, not a tooltip
		t.Fatal("a plain file's row has a tooltip", info)
	}
}

func TestModifiedTimesKeepOneWidthDownTheColumn(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	now := time.Now()
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "x", Path: "/srv/x", Modified: now}, sftpfs.Entry{Name: "y", Path: "/srv/y", Modified: time.Date(2001, 2, 3, 4, 5, 6, 0, time.Local)})
	has(t, tt, now.Format("01-02 15:04"), "2001-02-03") // today has its date too, as the rows above it do
	if slices.Contains(tt.Texts(), now.Format("15:04")) {
		t.Fatal("today's time alone", tt.Texts())
	}
}

func TestChmodFromTheMenuWithBoxesOrOctal(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "run.sh", Path: "/srv/run.sh", Mode: "-rw-r--r--"}, sftpfs.Entry{Name: "y", Path: "/srv/y", Mode: "-rw-------"})
	if e := tt.RightClick("选择 run.sh"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("修改权限…"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	has(t, tt, "修改权限", "/srv/run.sh", "所有者", "用户组", "其他")
	if info, _ := tt.AccessByRole(ui.RoleTextField, "八进制"); info.Value != "644" {
		t.Fatal("the octal field does not start from the file's mode", info)
	}
	click(t, tt, "所有者 执行")
	if info, _ := tt.AccessByRole(ui.RoleTextField, "八进制"); info.Value != "744" {
		t.Fatal("a box did not change the octal field", info)
	}
	click(t, tt, "应用")
	if len(p.actions) != 1 || p.actions[0] != [3]string{"chmod", "/srv/run.sh", "744"} {
		t.Fatal("chmod", p.actions)
	}
	// Several selected: one mode for them all, typed; a mode that is not octal cannot be applied.
	click(t, tt, "选择 run.sh")
	if e := tt.ClickWith(ui.Cmd, "选择 y"); e != nil {
		t.Fatal(e)
	}
	if e := tt.RightClick("选择 y"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("修改权限…（2 项）"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	has(t, tt, "修改 2 项的权限")
	if info, _ := tt.AccessByRole(ui.RoleTextField, "八进制"); info.Value != "" {
		t.Fatal("two modes, yet the field says one", info)
	}
	tt.Type("68") // the octal field has the keyboard
	tt.Frame()
	if info, _ := tt.Access("应用"); !info.Disabled || !tt.HasText("请输入 3 到 4 位八进制数") {
		t.Fatal("68 can be applied", info)
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Type("00")
	tt.Key(0, ui.KeyEnter)
	if len(p.actions) != 3 || p.actions[1] != [3]string{"chmod", "/srv/run.sh", "600"} || p.actions[2] != [3]string{"chmod", "/srv/y", "600"} {
		t.Fatal("chmod of two", p.actions)
	}
}

func TestBackForwardAndRecentFolders(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	usable := func(name string) bool {
		t.Helper()
		info, ok := tt.Access(name)
		return ok && !info.Disabled
	}
	listing(p, tt, "one", "/srv")
	if usable("后退") || usable("前进") || usable("历史目录") {
		t.Fatal("history before any move")
	}
	listing(p, tt, "one", "/srv/a")
	listing(p, tt, "one", "/var")
	click(t, tt, "后退")
	if p.listed[len(p.listed)-1] != "one:/srv/a" {
		t.Fatal("back", p.listed)
	}
	listing(p, tt, "one", "/srv/a")
	click(t, tt, "后退")
	listing(p, tt, "one", "/srv")
	if usable("后退") || !usable("前进") {
		t.Fatal("at the first folder, only 前进 goes anywhere")
	}
	click(t, tt, "前进")
	if p.listed[len(p.listed)-1] != "one:/srv/a" {
		t.Fatal("forward", p.listed)
	}
	listing(p, tt, "one", "/srv/a")
	// A refresh is no move; a new move drops what 前进 had.
	click(t, tt, "刷新")
	listing(p, tt, "one", "/srv/a")
	click(t, tt, "后退")
	if p.listed[len(p.listed)-1] != "one:/srv" {
		t.Fatal("a refresh went into the history", p.listed)
	}
	listing(p, tt, "one", "/srv")
	listing(p, tt, "one", "/opt")
	if usable("前进") {
		t.Fatal("前进 outlived a new move")
	}
	// 历史目录 lists the folders gone to, the latest first, and goes to one.
	click(t, tt, "历史目录")
	if got := tt.Menu(); !slices.Equal(got, []string{"/srv", "/srv/a", "/var"}) {
		t.Fatal("history menu", got)
	}
	if e := tt.ChooseMenuItem("/var"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	if p.listed[len(p.listed)-1] != "one:/var" {
		t.Fatal("history pick", p.listed)
	}
	// A 后退 to a folder seen shows it at once, and the answer that follows leaves the step whole.
	listing(p, tt, "one", "/var")
	listing(p, tt, "one", "/srv/a")
	click(t, tt, "后退")
	if p.listed[len(p.listed)-1] != "one:/var" {
		t.Fatal("back before a refresh", p.listed)
	}
	if !usable("前进") {
		t.Fatal("the step waits for the server")
	}
	listing(p, tt, "one", "/var")
	if !usable("前进") {
		t.Fatal("the refresh after a step made it a new move")
	}
	click(t, tt, "前进")
	if p.listed[len(p.listed)-1] != "one:/srv/a" {
		t.Fatal("forward after a refresh", p.listed)
	}
	listing(p, tt, "one", "/srv/a")
	// Another session's folders are its own.
	session(t, p, tt, "two", "two", remoteHost("two"))
	listing(p, tt, "two", "/home")
	if usable("后退") {
		t.Fatal("a switch of session went into the history")
	}
}

func TestToolbarDownloadsCreatesAndDeletesWhatIsSelected(t *testing.T) {
	a, p, tt := fixture(t)
	var picks []appui.FilePick
	a.PickFiles = func(o appui.FilePick, done func([]string)) {
		picks = append(picks, o)
		done([]string{"/Users/me/Downloads"})
	}
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "x", Path: "/srv/x"}, sftpfs.Entry{Name: "y", Path: "/srv/y"})
	for _, name := range []string{"下载选中项", "删除选中项"} {
		if info, ok := tt.Access(name); !ok || !info.Disabled {
			t.Fatal(name, "is offered with nothing selected", info)
		}
	}
	click(t, tt, "选择 x")
	if e := tt.ClickWith(ui.Cmd, "选择 y"); e != nil {
		t.Fatal(e)
	}
	click(t, tt, "下载选中项")
	tt.Frame()
	if len(picks) != 1 || !picks[0].Directory || len(p.queued) != 2 || p.queued[1].Local != filepath.FromSlash("/Users/me/Downloads/y") {
		t.Fatal("download of two", picks, p.queued)
	}
	click(t, tt, "删除选中项")
	has(t, tt, "删除 2 项")
	click(t, tt, "删除 2 项")
	if len(p.actions) != 2 || p.actions[0][0] != "remove" {
		t.Fatal("delete of two", p.actions)
	}
	click(t, tt, "新建")
	has(t, tt, "新建目录…", "新建文件…")
	click(t, tt, "新建目录…")
	has(t, tt, "新建目录")
}

func TestFilesPanelOfAnEndedConnectionSaysSoAndOffersNothing(t *testing.T) {
	_, p, tt := fixture(t)
	s := session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"})
	if tt.HasText("文件操作不可用") {
		t.Fatal("the hint shows on a live connection")
	}
	for _, name := range []string{"上传", "新建", "刷新", "上级目录", "更多操作"} {
		if info, ok := tt.Access(name); !ok || info.Disabled {
			t.Fatal(name, "is not usable on a live connection", info)
		}
	}
	s.Terminal.Close()
	<-s.Terminal.Done()
	tt.Frame()
	has(t, tt, "连接已断开，文件操作不可用", "a.txt") // the list stays as it was, to read
	for _, name := range []string{"上传", "新建", "刷新", "上级目录", "更多操作"} {
		if info, ok := tt.Access(name); !ok || !info.Disabled {
			t.Fatal(name, "is offered on a connection that ended", info)
		}
	}
	// Nothing opens from the list either: the menu is not there, and Return does nothing.
	n := len(p.listed)
	if e := tt.RightClick("选择 a.txt"); e == nil && len(tt.Menu()) > 0 {
		t.Fatal("a menu on a list of an ended connection", tt.Menu())
	}
	click(t, tt, "选择 a.txt")
	tt.Key(0, ui.KeyEnter)
	if len(p.opened) != 0 || len(p.listed) != n {
		t.Fatal("Return acted on a dead connection", p.opened, p.listed[n:])
	}
}

// A home of dotfiles is not an empty folder: they show by default. The toolbar toggle hides them, in the
// list and the tree, and the choice outlives the window.
func TestHiddenFilesShowByDefaultAndTheToolbarToggleIsRemembered(t *testing.T) {
	p := newPlatform(t)
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/home/u", sftpfs.Entry{Name: ".bashrc", Path: "/home/u/.bashrc"}, sftpfs.Entry{Name: ".ssh", Path: "/home/u/.ssh", Directory: true})
	has(t, tt, ".bashrc", ".ssh", "2 项")
	if tt.HasText("空目录") {
		t.Fatal("a home of dotfiles looks empty")
	}
	click(t, tt, "更多操作")
	if slices.Contains(tt.Menu(), "显示隐藏文件") {
		t.Fatal("the toggle is still in the menu too", tt.Menu())
	}
	tt.CloseMenu()
	click(t, tt, "显示隐藏文件")
	if tt.HasText(".bashrc") || tt.HasText("目录 /home/u/.ssh") {
		t.Fatal("dotfiles shown after hiding", tt.Texts())
	}
	if v := p.UIState("sftp-hidden"); v != "false" {
		t.Fatal("not remembered", v)
	}
	// A new window keeps them hidden.
	b := appui.New(p)
	bt := ui.NewTester(b.View, 1280, 800)
	session(t, p, bt, "two", "two", remoteHost("two"))
	click(t, bt, "SFTP")
	listing(p, bt, "two", "/home/u", sftpfs.Entry{Name: ".bashrc", Path: "/home/u/.bashrc"}, sftpfs.Entry{Name: "app", Path: "/home/u/app"})
	if bt.HasText(".bashrc") || !bt.HasText("app") {
		t.Fatal("hidden not remembered", bt.Texts())
	}
}

// The path row is an address bar: crumbs to click, and a click on the rest of it takes a typed path;
// Enter goes there (~ is the home folder), Escape leaves it as it was.
func TestAddressBarTakesATypedPath(t *testing.T) {
	p := newPlatform(t)
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 800)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/var/log/nginx")
	has(t, tt, "var", "log", "nginx", "输入路径")
	click(t, tt, "log")
	if p.listed[len(p.listed)-1] != "one:/var/log" {
		t.Fatal("crumb", p.listed)
	}
	listing(p, tt, "one", "/var/log/nginx")
	n := len(p.listed)
	click(t, tt, "输入路径")
	tt.Key(appMod()&^ui.Shift, ui.KeyA)
	tt.Type("/etc")
	tt.Key(0, ui.KeyEscape)
	if len(p.listed) != n || tt.HasText("/etc") {
		t.Fatal("Escape went somewhere", p.listed[n:])
	}
	has(t, tt, "输入路径")
	for typed, want := range map[string]string{"  /opt/app ": "one:/opt/app", "~": "one:.", "~/logs": "one:logs"} {
		click(t, tt, "输入路径")
		tt.Key(appMod()&^ui.Shift, ui.KeyA)
		tt.Type(typed)
		tt.Key(0, ui.KeyEnter)
		if p.listed[len(p.listed)-1] != want {
			t.Fatalf("typed %q: listed %v", typed, p.listed[len(p.listed)-1])
		}
	}
}

// Back on a session's tab, its last folder shows at once, toolbar and all; the server's answer then brings the
// rows up to date.
func TestSwitchingTabsShowsTheLastListAtOnce(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"}, sftpfs.Entry{Name: "b.txt", Path: "/srv/b.txt"})
	click(t, tt, "选择 a.txt")
	session(t, p, tt, "two", "two", remoteHost("two"))
	if tt.HasText("a.txt") {
		t.Fatal("two shows the files of one")
	}
	listing(p, tt, "two", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"})
	has(t, tt, "1 项") // the selection of one stays with one
	n := len(p.listed)
	click(t, tt, "one")
	has(t, tt, "a.txt", "b.txt", "2 项")
	if info, ok := tt.Access("上传"); !ok || info.Disabled {
		t.Fatal("the toolbar waits for the server", info)
	}
	if !slices.Equal(p.listed[n:], []string{"one:/srv"}) {
		t.Fatal("not refreshed once", p.listed[n:])
	}
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "c.txt", Path: "/srv/c.txt"})
	has(t, tt, "c.txt", "1 项")
	if tt.HasText("a.txt") {
		t.Fatal("the old rows stay", tt.Texts())
	}
}

// Going back to a folder seen is immediate. The answer that follows is no move, and keeps the selection and a
// path being typed.
func TestGoingBackToAFolderSeenIsImmediate(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	srv := []sftpfs.Entry{{Name: "a.txt", Path: "/srv/a.txt"}, {Name: "b.txt", Path: "/srv/b.txt"}, {Name: "sub", Path: "/srv/sub", Directory: true}}
	listing(p, tt, "one", "/srv", srv...)
	// Far more rows than /srv has: the list shrinks in the frame of the key, scrolled down.
	var many []sftpfs.Entry
	for i := range 200 {
		many = append(many, sftpfs.Entry{Name: fmt.Sprintf("f%03d", i), Path: fmt.Sprintf("/srv/sub/f%03d", i)})
	}
	listing(p, tt, "one", "/srv/sub", many...)
	click(t, tt, "选择 f000")
	tt.Key(0, ui.KeyEnd)
	tt.Key(0, ui.KeyBackspace)
	has(t, tt, "a.txt", "b.txt", "3 项")
	if p.listed[len(p.listed)-1] != "one:/srv" {
		t.Fatal("not refreshed", p.listed)
	}
	click(t, tt, "选择 b.txt")
	click(t, tt, "输入路径")
	tt.Key(appMod()&^ui.Shift, ui.KeyA)
	tt.Type("/etc")
	listing(p, tt, "one", "/srv", append([]sftpfs.Entry{{Name: "0.txt", Path: "/srv/0.txt"}}, srv...)...)
	has(t, tt, "0.txt", "已选 1 / 4 项")
	tt.Key(0, ui.KeyEnter)
	if p.listed[len(p.listed)-1] != "one:/etc" {
		t.Fatal("the answer took the path being typed", p.listed)
	}
	click(t, tt, "历史目录")
	if got := tt.Menu(); !slices.Equal(got, []string{"/srv/sub"}) {
		t.Fatal("history menu", got)
	}
	tt.CloseMenu()
	click(t, tt, "后退")
	has(t, tt, "f000", "200 项")
	click(t, tt, "后退")
	has(t, tt, "a.txt")
	if info, _ := tt.Access("后退"); !info.Disabled {
		t.Fatal("the refresh went into the history")
	}
}

// A folder shown from the cache that cannot be listed any more keeps its rows, says why, and waits for the
// server the next time.
func TestACachedFolderThatFailsIsForgotten(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"})
	listing(p, tt, "one", "/var", sftpfs.Entry{Name: "v.txt", Path: "/var/v.txt"})
	click(t, tt, "后退")
	p.events = append(p.events, appui.Event{FilesFailed: &appui.FileFailure{Session: "one", Path: "/srv", Err: "permission denied"}})
	tt.Frame()
	has(t, tt, "a.txt", "权限不足")
	click(t, tt, "前进")
	has(t, tt, "v.txt")
	click(t, tt, "后退")
	if tt.HasText("a.txt") {
		t.Fatal("still shown from the cache")
	}
	has(t, tt, "v.txt") // as any folder on its way
}

// The list of a connection that ended is there to read, and its server is not asked.
func TestSwitchingToAnEndedSessionAsksNothing(t *testing.T) {
	_, p, tt := fixture(t)
	s := session(t, p, tt, "one", "one", remoteHost("one"))
	click(t, tt, "SFTP")
	listing(p, tt, "one", "/srv", sftpfs.Entry{Name: "a.txt", Path: "/srv/a.txt"})
	session(t, p, tt, "two", "two", remoteHost("two"))
	listing(p, tt, "two", "/tmp")
	s.Terminal.Close()
	<-s.Terminal.Done()
	n := len(p.listed)
	click(t, tt, "one")
	has(t, tt, "a.txt", "连接已断开，文件操作不可用")
	if len(p.listed) != n {
		t.Fatal("asked", p.listed[n:])
	}
}
