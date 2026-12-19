package appui_test

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// TestManagerTreeShots renders the manager with 120 hosts in folders into $NEXTSHELL_SHOTS.
func TestManagerTreeShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	if e := os.MkdirAll(dir, 0o755); e != nil {
		t.Fatal(e)
	}
	p := newPlatform(t)
	for i, f := range [][3]string{{"prod", "生产", ""}, {"web", "Web", "prod"}, {"data", "数据库", "prod"}, {"stage", "预发布", ""}, {"test", "测试", ""}, {"office", "办公室", ""}} {
		if e := p.SaveFolder(model.Folder{ID: f[0], Name: f[1], ParentID: f[2], SortIndex: i}); e != nil {
			t.Fatal(e)
		}
	}
	for i := range 120 {
		in := []string{"web", "web", "data", "stage", "test", "office"}[i%6]
		saveHost(t, p, model.Connection{Name: fmt.Sprintf("%s-%02d", in, i/6+1+20*(i%2)), Host: fmt.Sprintf("10.%d.0.%d", i%6, i+1), User: "root", FolderID: in, Favorite: i%17 == 0})
	}
	saveHost(t, p, model.Connection{Name: "bastion", Host: "jump.example.com", Port: 2222, User: "ops"})
	a, _ := start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	shot := func(name string) {
		for mode, dark := range map[string]bool{"light": false, "dark": true} {
			mt.SetDark(dark)
			mt.Frame()
			f, e := os.Create(filepath.Join(dir, name+"-"+mode+".png"))
			if e != nil {
				t.Fatal(e)
			}
			png.Encode(f, mt.Image())
			f.Close()
		}
	}
	shot("30-tree")
	click(t, mt, "全部展开")
	click(t, mt, "web-03")
	shot("30b-tree-host")
	mt.ClickWith(ui.Cmd, "web-05")
	mt.ClickWith(ui.Cmd, "数据库")
	shot("30c-tree-picked")
	from, _ := pmTile(mt, "web-03")
	mt.Press(from.Bounds.X+90, from.Bounds.Y+12)
	mt.Move(from.Bounds.X+95, from.Bounds.Y+24)
	to, _ := mt.Find("全部主机")
	mt.Move(to.X+40, to.Y+10)
	mt.Frame()
	mt.Frame()
	shot("30d-tree-drag")
	mt.Key(0, ui.KeyEscape)
	mt.Release(0, 0)
	click(t, mt, "搜索主机")
	mt.Type("data-1")
	shot("30e-tree-search")
	click(t, mt, "回收站")
	shot("30f-trash")
	// The title strip at the manager's narrowest, beside the Windows controls: blank room to drag by.
	click(t, mt, "全部主机")
	mt.SetSize(appui.ManagerMinWidth, 700)
	mt.SetTitleBar(ui.TitleBar{Height: 32, Right: 138})
	shot("30g-toolbar-narrow-windows")
}
