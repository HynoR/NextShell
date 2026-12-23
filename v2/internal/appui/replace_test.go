package appui_test

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

// replacePlatform numbers the jobs it queues, and runs them as the test says.
type replacePlatform struct {
	*fakePlatform
	replaced []string
}

func (p *replacePlatform) QueueTransfer(r appui.TransferRequest) (string, error) {
	id := fmt.Sprint("j", len(p.jobs)+1)
	p.queued = append(p.queued, r)
	p.jobs = append(p.jobs, transfer.Job{ID: id, Label: "上传 " + path.Base(r.Remote) + " → prod-web-01:" + path.Dir(r.Remote), State: "running", Session: r.Session, Attempt: 1})
	return id, nil
}
func (p *replacePlatform) ReplaceTransfer(id string, seen *sftpfs.Existing) error {
	j := p.job(id)
	if j == nil || j.State != "failed" || j.Exists != seen {
		return errors.New("the job has changed since")
	}
	p.replaced = append(p.replaced, id)
	j.State, j.Error, j.Exists = "running", "", nil
	j.Attempt++
	return nil
}
func (p *replacePlatform) job(id string) *transfer.Job {
	if i := slices.IndexFunc(p.jobs, func(j transfer.Job) bool { return j.ID == id }); i >= 0 {
		return &p.jobs[i]
	}
	return nil
}

var replaceAt = time.Date(2025, 11, 2, 15, 4, 0, 0, time.Local)

// taken fails job id on the file at its destination.
func (p *replacePlatform) taken(id string) {
	i := slices.IndexFunc(p.jobs, func(j transfer.Job) bool { return j.ID == id })
	j := &p.jobs[i]
	j.State, j.Error = "failed", "remote destination exists"
	j.Exists = &sftpfs.Existing{Path: p.queued[i].Remote, Size: 2048, ModTime: replaceAt}
}

func replaceFixture(t *testing.T) (*replacePlatform, *ui.Tester, func(names ...string)) {
	t.Helper()
	p := &replacePlatform{fakePlatform: newPlatform(t)}
	a := appui.New(p)
	tt := ui.NewTester(a.View, 1280, 1000)
	session(t, p.fakePlatform, tt, "s1", "prod-web-01", model.Connection{Name: "prod-web-01", Host: "10.0.0.1", User: "root"})
	click(t, tt, "SFTP")
	listing(p.fakePlatform, tt, "s1", "/srv/app", sftpfs.Entry{Name: "config.yaml", Path: "/srv/app/config.yaml", Size: 2048, Mode: "-rw-r--r--", Modified: replaceAt})
	return p, tt, func(names ...string) {
		t.Helper()
		var files []string
		for _, n := range names {
			files = append(files, "/Users/me/"+n)
		}
		a.PickFiles = func(_ appui.FilePick, done func([]string)) { done(files) }
		click(t, tt, "上传")
	}
}

// One conflict: the toast and the row ask, 取消 (where Enter goes) replaces nothing, 覆盖 replaces that file.
func TestOneConflictAsksBeforeReplacing(t *testing.T) {
	p, tt, upload := replaceFixture(t)
	upload("config.yaml")
	p.taken("j1")
	tt.Frame()
	has(t, tt, "config.yaml（prod-web-01） 上传失败：目标已存在", "覆盖…")
	click(t, tt, "覆盖…")
	has(t, tt, "覆盖 prod-web-01 上的「config.yaml」？", "prod-web-01:/srv/app/config.yaml", "2.0K，修改于 2025-11-02", "无法恢复")
	tt.Key(0, ui.KeyEnter)
	if len(p.replaced) != 0 || tt.HasText("覆盖 prod-web-01 上的") {
		t.Fatal("Enter backs out", p.replaced)
	}
	click(t, tt, "1 个传输失败")
	if tt.HasText("详情") {
		t.Fatal("覆盖… takes the place of 详情")
	}
	has(t, tt, "重试", "移除 上传 config.yaml → prod-web-01:/srv/app")
	click(t, tt, "覆盖…")
	click(t, tt, "覆盖")
	if !slices.Equal(p.replaced, []string{"j1"}) {
		t.Fatal(p.replaced)
	}
	// Like 重试, it lands again: the folder shown is listed once more.
	n := len(p.listed)
	p.job("j1").State = "done"
	tt.Frame()
	if len(p.listed) != n+1 || p.listed[n] != "s1:/srv/app" {
		t.Fatal("the list is not refreshed", p.listed[n:])
	}
	// A folder or a link in the way has the reason and 详情, and nothing to agree to.
	p.jobs = []transfer.Job{{ID: "f", Label: "上传 site → prod-web-01:/srv", State: "failed", Error: "remote destination is an existing folder", Session: "s1", Attempt: 1}}
	tt.Advance(20 * time.Second)
	tt.Frame()
	has(t, tt, "目标位置已有同名文件夹", "详情")
	if tt.HasText("覆盖…") {
		t.Fatal("a folder is offered for replacing")
	}
}

// Several of a batch, failing in different frames, are one toast; other failures and other batches are not
// counted in it.
func TestConflictsOfABatchShareAToast(t *testing.T) {
	p, tt, upload := replaceFixture(t)
	upload("a", "b", "c", "d")
	p.taken("j1")
	tt.Frame()
	p.taken("j2")
	p.job("j4").State, p.job("j4").Error = "failed", "permission denied"
	tt.Frame()
	has(t, tt, "2 个文件在目标位置已存在", "d（prod-web-01） 上传失败：权限不足")
	p.taken("j3")
	upload("other")
	p.taken("j5")
	tt.Frame()
	has(t, tt, "3 个文件在目标位置已存在", "other（prod-web-01） 上传失败：目标已存在")
	if tt.HasText("2 个文件在目标位置已存在") || tt.HasText("a（prod-web-01） 上传失败") {
		t.Fatal("the batch has one toast", tt.Texts())
	}
}

// The confirmation is for the jobs it lists, as they were: one retried, one removed and one that failed
// after it opened are left alone.
func TestConfirmReplacesExactlyWhatItLists(t *testing.T) {
	p, tt, upload := replaceFixture(t)
	names := []string{"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "late"}
	upload(names...)
	for i := range 10 {
		p.taken(fmt.Sprint("j", i+1))
	}
	tt.Frame()
	click(t, tt, "10 个传输失败，1 个进行中")
	click(t, tt, "传输操作")
	if e := tt.ChooseMenuItem("覆盖同名文件…（10）"); e != nil {
		t.Fatal(e, tt.Menu())
	}
	tt.Frame()
	has(t, tt, "覆盖 10 个文件？", "prod-web-01:/srv/app/f1\n", "prod-web-01:/srv/app/f8\n", "等 10 个", "无法恢复")
	if tt.HasText("prod-web-01:/srv/app/f9\n") {
		t.Fatal("too long a list")
	}
	p.taken("j2") // retried meanwhile, and failed again
	p.taken("j11")
	p.jobs = slices.DeleteFunc(p.jobs, func(j transfer.Job) bool { return j.ID == "j3" })
	tt.Frame()
	click(t, tt, "覆盖 10 个文件")
	if want := []string{"j1", "j4", "j5", "j6", "j7", "j8", "j9", "j10"}; !slices.Equal(p.replaced, want) {
		t.Fatal(p.replaced)
	}
	has(t, tt, "2 个任务已有变化，未覆盖")
}

// A download's conflict is on this machine; a closed tab leaves the name the list gives the server.
func TestConflictsNameTheMachine(t *testing.T) {
	p, tt, _ := replaceFixture(t)
	p.jobs = []transfer.Job{
		{ID: "d", Label: "下载 syslog ← prod-web-01:/var/log", State: "failed", Error: "local destination exists", Session: "s1", Attempt: 1, Exists: &sftpfs.Existing{Path: "/Users/me/Downloads/syslog", Local: true, Size: 10, ModTime: replaceAt}},
	}
	tt.Frame()
	click(t, tt, "覆盖…")
	has(t, tt, "覆盖本机的「syslog」？", "/Users/me/Downloads/syslog\n")
	click(t, tt, "取消")
	p.jobs = []transfer.Job{
		{ID: "u", Label: "复制 f ← prod-web-01:/a → db-master:/b", State: "failed", Error: "remote destination exists", Session: "s1", Target: "closed", Attempt: 1, Exists: &sftpfs.Existing{Path: "/b/f", ModTime: replaceAt}},
	}
	tt.Advance(20 * time.Second)
	tt.Frame()
	click(t, tt, "1 个传输失败")
	click(t, tt, "覆盖…")
	has(t, tt, "覆盖 db-master 上的「f」？", "db-master:/b/f")
}

// TestScreenshotsReplace renders the queue with a conflict among other rows, its confirmation, the one for
// several files, and the toast they share.
func TestScreenshotsReplace(t *testing.T) {
	shot := shooter(t)
	p, tt, upload := replaceFixture(t)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	tt.SetSize(1280, 800)
	upload("config.yaml", "nginx.conf", "release-2025.11.tar.gz")
	for _, id := range []string{"j1", "j2", "j3"} {
		p.taken(id)
	}
	tt.Frame()
	tt.Advance(time.Second) // it slides in
	shot(tt, "replace-1-batch-toast")
	click(t, tt, "覆盖…")
	shot(tt, "replace-2-confirm-several")
	click(t, tt, "取消")
	tt.Advance(20 * time.Second)
	now := time.Now()
	p.jobs = []transfer.Job{
		{ID: "1", Label: "上传 release.tar.gz → prod-web-01:/srv/app", State: "running", Bytes: 48 << 20, Total: 120 << 20, Attempt: 1, Started: now.Add(-20 * time.Second)},
		{ID: "2", Label: "下载 syslog ← prod-web-01:/var/log", State: "done", Bytes: 2200000, Attempt: 1, Started: now.Add(-time.Minute), Finished: now.Add(-50 * time.Second)},
		{ID: "3", Label: "上传 config.yaml → prod-web-01:/srv/app", State: "failed", Error: "remote destination exists", Session: "s1", Bytes: 4 << 20, Total: 5 << 20, Attempt: 3, Started: now.Add(-2 * time.Second), Finished: now, Exists: &sftpfs.Existing{Path: "/srv/app/config.yaml", Size: 2048, ModTime: replaceAt}},
		{ID: "4", Label: "上传 hosts → prod-web-01:/etc", State: "failed", Error: "permission denied", Attempt: 1},
		{ID: "5", Label: "上传 site → prod-web-01:/srv", State: "failed", Error: "remote destination is an existing folder", Attempt: 1},
	}
	tt.Frame()
	tt.Advance(20 * time.Second)
	click(t, tt, "3 个传输失败，1 个进行中")
	shot(tt, "replace-3-queue-row")
	click(t, tt, "覆盖…")
	shot(tt, "replace-4-confirm-one")
}
