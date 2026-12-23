package appui_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// importSizes are the manager's sizes: as it opens, and its least.
var importSizes = [][2]int{{1100, 700}, {appui.ManagerMinWidth, 420}}

func bulkPreview(n, existing, warnings int) *appui.ImportPreview {
	p := &appui.ImportPreview{Token: "t", Count: n}
	for i := range n {
		p.Names = append(p.Names, fmt.Sprintf("prod-web-%04d", i+1))
	}
	for i := range existing {
		p.Targets = append(p.Targets, fmt.Sprintf("0b1c2d3e-%04d · old-web-%04d", i, i+1))
	}
	for i := range warnings {
		p.Warnings = append(p.Warnings, fmt.Sprintf("conn/broken-%d.json: unexpected end of JSON input", i+1))
	}
	return p
}

// importing opens the import dialog on preview, nil for none.
func importing(t *testing.T, w, h int, preview *appui.ImportPreview) *ui.Tester {
	t.Helper()
	a, p, tt := fixture(t)
	click(t, tt, "导入 NextShell / FinalShell 主机")
	mt := ui.NewTester(a.ManagerView, w, h)
	mt.Frame()
	if preview != nil {
		p.events = append(p.events, appui.Event{Import: preview})
		tt.Frame()
		mt.Frame()
	}
	return mt
}

// insideWindow fails unless the button label shows whole within the window's height h.
func insideWindow(t *testing.T, tt *ui.Tester, h int, label string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(label)
	info, seen := tt.AccessByRole(ui.RoleButton, label)
	if !ok || !seen || r.Y < 0 || r.Y+r.H > float32(h) || info.Bounds.H < r.H-1 {
		t.Fatalf("%s at %v (visible %v) in a window %d high", label, r, info.Bounds, h)
	}
	return r
}

func TestImportButtonsStayInTheWindow(t *testing.T) {
	for _, size := range importSizes {
		for _, n := range []int{0, 10, 100, 1000} {
			for _, existing := range []int{0, n} {
				for _, warnings := range []int{0, 3, n} {
					mt := importing(t, size[0], size[1], bulkPreview(n, existing, warnings))
					label := fmt.Sprintf("导入 %d 个主机", n)
					if existing > 0 { // skipped, so the count would promise too many
						label = "导入"
					}
					commit := insideWindow(t, mt, size[1], label)
					insideWindow(t, mt, size[1], "取消")
					// Nothing above reaches into the buttons, and the summary is whole.
					for _, s := range []string{fmt.Sprintf("文件中有 %d 个主机", n), fmt.Sprintf("其中 %d 个已存在，导入时跳过", existing)} {
						r, ok := mt.Find(s)
						if info, _ := mt.Access(s); (ok || existing > 0) && (r.Y < 0 || r.Y+r.H > commit.Y || info.Bounds.H < r.H-1) {
							t.Fatalf("%v n=%d: %s at %v, visible %v", size, n, s, r, info.Bounds)
						}
					}
					if list, ok := mt.Access("导入明细"); ok && (list.Bounds.Y+list.Bounds.H > commit.Y || list.Bounds.H < 60 && n > 0) {
						t.Fatalf("%v n=%d: the list is at %v", size, n, list.Bounds)
					}
					if built := len(mt.Texts()); built > 300 {
						t.Fatalf("%v n=%d: %d texts in a frame", size, n, built)
					}
				}
			}
		}
	}
	mt := importing(t, appui.ManagerMinWidth, 420, nil)
	insideWindow(t, mt, 420, "预览")
}

// All the lines a preview can have, and the import that failed, leave the buttons their place.
func TestImportFailureWithAFullPreviewFits(t *testing.T) {
	a, p, tt := fixture(t)
	click(t, tt, "导入 NextShell / FinalShell 主机")
	mt := ui.NewTester(a.ManagerView, appui.ManagerMinWidth, 420)
	preview := bulkPreview(1000, 1000, 3)
	preview.PasswordsUnavailable, preview.KeysNeedRebind = 5, 6
	p.events = append(p.events, appui.Event{Import: preview})
	tt.Frame()
	p.events = append(p.events, appui.Event{ForImport: true, Message: "disk I/O error"})
	tt.Frame()
	mt.Frame()
	has(t, mt, "无法导入：disk I/O error", "5 个主机不含密码，连接时需输入", "6 个主机缺少对应的密钥，导入密钥后会自动绑定")
	insideWindow(t, mt, 420, "导入")
}

// The hosts already here lead the list, by name, once each; the wheel reaches the last of the file.
func TestImportListsWhatExistsFirstAndScrolls(t *testing.T) {
	preview := bulkPreview(1000, 2, 0)
	preview.Targets = append(preview.Targets, preview.Targets[0])
	mt := importing(t, 1100, 700, preview)
	has(t, mt, "其中 2 个已存在，导入时跳过", "已存在的主机（2）", "old-web-0001", "old-web-0002", "要导入的主机（1000）", "prod-web-0001")
	click(t, mt, "覆盖")
	has(t, mt, "其中 2 个已存在，导入时覆盖")
	click(t, mt, "导入 1000 个主机")
	has(t, mt, "将覆盖 2 个已有主机的配置。")
	click(t, mt, "取消")
	r, _ := mt.Access("导入明细")
	mt.Scroll(r.Bounds.X+40, r.Bounds.Y+40, 0, 100000)
	mt.Frame()
	has(t, mt, "prod-web-1000")
}

// Many warnings are announced above the list and lead it.
func TestImportWarningsAreNotBuried(t *testing.T) {
	mt := importing(t, appui.ManagerMinWidth, 420, bulkPreview(1000, 1000, 40))
	has(t, mt, "有 40 条提示，列在最前", "提示（40）", "「conn/broken-1.json」无法读取，已跳过")
}

// A long script or output scrolls in its question, with the buttons in the window.
func TestAlertButtonsStayInTheWindow(t *testing.T) {
	for _, lines := range []int{1, 1000} {
		long := strings.Repeat("echo a line of a script\n", lines)
		for _, text := range [][2]string{{long, ""}, {"将向以下 2 个会话发送：", long}} {
			tt := ui.NewTester(func(c *ui.Context) {
				open := true
				kit.AlertWith(c, &open, "发送到全部会话？", text[0], text[1], nil, kit.BackOut("取消"), kit.Action("发送", true))
			}, 900, 560)
			tt.Frame()
			insideWindow(t, tt, 560, "取消")
			insideWindow(t, tt, 560, "发送")
		}
	}
}

func TestBatchAuthButtonsStayInTheWindow(t *testing.T) {
	p := newPlatform(t)
	for i := range 200 {
		saveHost(t, p, model.Connection{Name: fmt.Sprintf("h%03d", i), Host: "10.0.0.1", User: "u"})
	}
	for _, size := range importSizes {
		mt := ui.NewTester(appui.New(p).ManagerView, size[0], size[1])
		click(t, mt, "全部主机")
		click(t, mt, "h000")
		mt.Key(ui.Cmd, ui.KeyA)
		menuPick(t, mt, "h000", "绑定认证…")
		insideWindow(t, mt, size[1], "应用到 200 个主机")
		choose(t, mt, "认证方式", "密码")
		insideWindow(t, mt, size[1], "应用到 200 个主机")
	}
}

// batchFails refuses the batch paths, as a full disk does, and counts the single ones.
type batchFails struct {
	*fakePlatform
	fail    bool
	singles int
}

func (p *batchFails) SaveConnection(c model.Connection, s *string) error {
	p.singles++
	return p.fakePlatform.SaveConnection(c, s)
}
func (p *batchFails) Delete(kind, id string) error {
	p.singles++
	return p.fakePlatform.Delete(kind, id)
}
func (p *batchFails) SaveConnections(cs []model.Connection, secret *string) error {
	if p.fail {
		return errors.New("disk full")
	}
	return p.fakePlatform.SaveConnections(cs, secret)
}
func (p *batchFails) DeleteConnections(ids []string) error {
	if p.fail {
		return errors.New("disk full")
	}
	return p.fakePlatform.DeleteConnections(ids)
}

// bins is how many hosts are in the recycle bin and out of it.
func (p *batchFails) bins(t *testing.T) (in, out int) {
	t.Helper()
	snap, e := p.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range snap.Connections {
		if c.Deleted {
			in++
		} else {
			out++
		}
	}
	return in, out
}

func binFixture(t *testing.T, trashed, kept int) (*batchFails, *appui.App, *ui.Tester) {
	t.Helper()
	p := &batchFails{fakePlatform: newPlatform(t)}
	for i := range trashed + kept {
		saveHost(t, p.fakePlatform, model.Connection{Name: fmt.Sprintf("h%d", i+1), Host: "10.0.0.1", User: "u", Deleted: i < trashed})
	}
	a := appui.New(p)
	return p, a, manager(a)
}

func toasted(tt *ui.Tester, prefix string) bool {
	return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// A restore, an emptying or a move to the bin that fails says only that, and changes nothing.
func TestBulkHostActionsSayWhatHappened(t *testing.T) {
	p, _, mt := binFixture(t, 5, 2)
	click(t, mt, "回收站")
	click(t, mt, "全选")
	p.fail = true
	click(t, mt, "恢复所选 5 个")
	has(t, mt, "disk full", "恢复所选 5 个") // still chosen, for another try
	click(t, mt, "清空回收站（5）")
	click(t, mt, "删除 5 个主机")
	if in, out := p.bins(t); in != 5 || out != 2 || toasted(mt, "已恢复") || toasted(mt, "已永久删除") {
		t.Fatal(in, out, mt.Texts())
	}
	p.fail = false
	click(t, mt, "恢复所选 5 个")
	has(t, mt, "已恢复 5 个主机")
	if in, out := p.bins(t); in != 0 || out != 7 || p.singles != 0 {
		t.Fatal(in, out, p.singles)
	}

	p, _, mt = binFixture(t, 0, 3)
	click(t, mt, "全部主机")
	click(t, mt, "h1")
	mt.ClickWith(ui.Shift, "h3")
	p.fail = true
	mt.Key(0, ui.KeyDelete)
	mt.Frame()
	if in, _ := p.bins(t); in != 0 || toasted(mt, "已将") || !mt.HasText("disk full") {
		t.Fatal(in, mt.Texts())
	}
	p.fail = false
	mt.Key(0, ui.KeyDelete)
	mt.Frame()
	has(t, mt, "已将 3 个主机移入回收站")
	click(t, mt, "撤销")
	if in, out := p.bins(t); in != 0 || out != 3 {
		t.Fatal(in, out)
	}
}

// opsReadOnly puts h1 in a shared space a member only reads.
type opsReadOnly struct{ *batchFails }

func (p opsReadOnly) Snapshot() (appui.Snapshot, error) {
	s, e := p.batchFails.Snapshot()
	s.Spaces = []storage.SyncSpace{{ID: "ops", Name: "运维"}}
	for i, c := range s.Connections {
		if c.Name == "h1" {
			s.Connections[i].Scope = "ops"
		}
	}
	return s, e
}

// A read-only space's host in the bin does not keep the others from being restored or emptied.
func TestBinLeavesAReadOnlySpacesHosts(t *testing.T) {
	p, _, _ := binFixture(t, 3, 0)
	mt := manager(appui.New(opsReadOnly{p}))
	click(t, mt, "回收站")
	click(t, mt, "全选")
	has(t, mt, "h1", "恢复所选 2 个", "清空回收站（2）")
	click(t, mt, "清空回收站（2）")
	click(t, mt, "删除 2 个主机")
	has(t, mt, "h1", "已永久删除 2 个主机")
	if in, _ := p.bins(t); in != 1 {
		t.Fatal(in)
	}
	if toasted(mt, "清空回收站") {
		t.Fatal("offers to empty what may not be deleted", mt.Texts())
	}
}

func TestImportShots(t *testing.T) {
	shot := shooter(t)
	for _, n := range []int{10, 1000} {
		for _, size := range importSizes {
			mt := importing(t, size[0], size[1], bulkPreview(n, n*3/10, 1))
			shot(mt, fmt.Sprintf("import-%d-%dx%d", n, size[0], size[1]))
		}
	}
	shot(importing(t, 1100, 700, bulkPreview(1000, 300, 12)), "import-1000-warnings")
	shot(importing(t, 1100, 700, nil), "import-empty")
	for _, size := range importSizes {
		mt := importing(t, size[0], size[1], nil)
		click(t, mt, "SSH 配置")
		shot(mt, fmt.Sprintf("import-ssh-empty-%d", size[0]))
	}
	config := bulkPreview(10, 0, 0)
	config.PasswordsUnavailable, config.KeysNeedRebind = 8, 2
	config.Warnings = []string{"需经跳板机或代理命令连接，直接连接可能失败：prod-web-0003、prod-web-0004", "密钥文件「id_work」不会导入，使用它的主机：prod-web-0001、prod-web-0002", "通配符 Host 只用作默认值，不导入：*"}
	a, p, tt := fixture(t)
	click(t, tt, "导入 NextShell / FinalShell 主机")
	mt := manager(a)
	click(t, mt, "SSH 配置")
	p.events = append(p.events, appui.Event{Import: config})
	tt.Frame()
	shot(mt, "import-ssh-preview")
	p = newPlatform(t)
	demo(t, p)
	mt = manager(appui.New(p))
	click(t, mt, "全部主机")
	click(t, mt, "legacy-box")
	mt.Key(ui.Cmd, ui.KeyA)
	menuPick(t, mt, "legacy-box", "绑定认证…")
	shot(mt, "batch")
}
