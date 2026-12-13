package appui_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
)

// importFixture opens the import dialog from the welcome page with FinalShell chosen; the folder picker
// answers with *dir.
func importFixture(t *testing.T) (*appui.App, *ui.Tester, *ui.Tester, *string) {
	t.Helper()
	a, _, tt := fixture(t)
	dir := new(string)
	a.PickFiles = func(_ appui.FilePick, done func([]string)) { done([]string{*dir}) }
	click(t, tt, "导入 NextShell 1.x / FinalShell 主机")
	mt := manager(a)
	click(t, mt, "FinalShell")
	return a, tt, mt, dir
}

// shows frames both windows (the main one hears the platform) until mt shows text.
func shows(t *testing.T, tt, mt *ui.Tester, text string) {
	t.Helper()
	waitFor(t, func() bool { tt.Frame(); mt.Frame(); return mt.HasText(text) }, text+" in "+join(mt.Texts()))
}
func join(ss []string) (s string) {
	for _, v := range ss {
		s += v + " | "
	}
	return s
}

const noFinalShellHosts = "没有找到 FinalShell 的主机：请选择 FinalShell 的配置目录，里面应有 conn 文件夹"

// A preview that fails says why in the import dialog, which is in the host manager's window. The failure
// was a toast of the main window, behind the manager, so 预览 seemed to do nothing (a user's report: a
// FinalShell folder with no hosts in it).
func TestImportPreviewFailureShowsInTheDialog(t *testing.T) {
	_, tt, mt, dir := importFixture(t)
	*dir = t.TempDir()
	click(t, mt, "选择配置目录")
	click(t, mt, "预览")
	shows(t, tt, mt, noFinalShellHosts)
	for _, w := range []*ui.Tester{tt, mt} {
		for _, s := range w.Texts() {
			if s == "no importable connections" || s == "无法导入：no importable connections" {
				t.Fatal("the raw failure was toasted", w.Texts())
			}
		}
	}
	if !mt.HasText("预览") || mt.HasText("正在读取…") {
		t.Fatal("the preview button did not come back after the failure", mt.Texts())
	}
	// Another folder chosen: the failure was about the old one.
	*dir = t.TempDir()
	click(t, mt, "选择配置目录")
	mt.Frame()
	if mt.HasText(noFinalShellHosts) {
		t.Fatal("the failure stayed after another folder was chosen", mt.Texts())
	}
}

// A new preview drops the old one: its import button would import what was chosen before. A failure
// after a good preview leaves no import button behind.
func TestImportPreviewAgainDropsTheOldPreview(t *testing.T) {
	_, tt, mt, dir := importFixture(t)
	good := t.TempDir()
	os.MkdirAll(filepath.Join(good, "conn"), 0700)
	os.WriteFile(filepath.Join(good, "conn", "a_connect_config.json"), []byte(`{"name":"web","host":"10.0.0.1","port":22,"user_name":"root","authentication_type":1}`), 0600)
	*dir = good
	click(t, mt, "选择配置目录")
	click(t, mt, "预览")
	shows(t, tt, mt, "将导入 1 个主机")
	*dir = t.TempDir()
	click(t, mt, "选择配置目录")
	click(t, mt, "预览")
	if mt.HasText("将导入 1 个主机") || mt.HasText("导入 1 个主机") {
		t.Fatal("the old preview stayed while the new one runs", mt.Texts())
	}
	shows(t, tt, mt, noFinalShellHosts)
	if mt.HasText("导入 1 个主机") {
		t.Fatal("the import button of the old preview is back", mt.Texts())
	}
}

// With the dialog closed before the failure arrives, it is a toast as before: nothing would show it.
func TestImportFailureAfterTheDialogClosedIsToasted(t *testing.T) {
	_, tt, mt, dir := importFixture(t)
	*dir = t.TempDir()
	click(t, mt, "选择配置目录")
	click(t, mt, "预览")
	click(t, mt, "取消")
	waitFor(t, func() bool { tt.Frame(); return tt.HasText("no importable connections") }, "the toast in the main window: "+join(tt.Texts()))
}
