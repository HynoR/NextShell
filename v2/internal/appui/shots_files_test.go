package appui_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

// TestScreenshotsFiles renders the SFTP chmod dialog and a finished transfer that shows where it went.
func TestScreenshotsFiles(t *testing.T) {
	shot := shooter(t)
	p := newPlatform(t)
	_, db := demo(t, p)
	a, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	session(t, p, tt, "s1", "db-master", db)
	click(t, tt, "SFTP")
	now := time.Now()
	listing(p, tt, "s1", "/srv/app",
		sftpfs.Entry{Name: "releases", Path: "/srv/app/releases", Directory: true, Mode: "drwxr-xr-x", Modified: now.Add(-50 * time.Hour)},
		sftpfs.Entry{Name: "deploy.sh", Path: "/srv/app/deploy.sh", Size: 2048, Mode: "-rwxr-x---", Modified: now.Add(-time.Hour)})
	if e := tt.RightClick("选择 deploy.sh"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("修改权限…"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	shot(tt, "files-1-chmod")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	a.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{"/Users/me/Downloads/deploy.sh"}) }
	click(t, tt, "选择 deploy.sh")
	click(t, tt, "下载选中项")
	p.jobs = []transfer.Job{{ID: "job", Label: "下载 deploy.sh ← db-master:/srv/app", State: "done", Bytes: 2048, Attempt: 1}}
	click(t, tt, "展开活动栏")
	shot(tt, "files-2-done-transfer")

	// ⌘F in the list: the search in the path row, and how many names match.
	click(t, tt, "收起活动栏")
	click(t, tt, "选择 deploy.sh")
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Type("dep")
	tt.Frame()
	shot(tt, "files-3-find")
	tt.Type("x")
	tt.Frame()
	shot(tt, "files-4-find-none")
	tt.SetSize(900, 700)
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	shot(tt, "files-5-find-narrow")
}
