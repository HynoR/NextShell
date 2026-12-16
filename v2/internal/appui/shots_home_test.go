package appui_test

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/testutil"
)

// TestHomeShots renders the home page with many hosts, few, one and none, and while searching.
func TestHomeShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	if e := os.MkdirAll(dir, 0o755); e != nil {
		t.Fatal(e)
	}
	p := newPlatform(t)
	for i, f := range [][3]string{{"a", "客户 A · 电商平台", ""}, {"a1", "华东生产", "a"}, {"k", "Kubernetes 节点", "a1"}, {"b", "客户 B", ""}, {"c", "内部基础设施", ""}} {
		if e := p.SaveFolder(model.Folder{ID: f[0], Name: f[1], ParentID: f[2], SortIndex: i}); e != nil {
			t.Fatal(e)
		}
	}
	names := []string{"web", "redis", "mysql-master", "gitlab-runner-linux-amd64", "prod-cn-east-1-k8s-node", "订单服务"}
	users := []string{"root", "ubuntu", "administrator", "deploy", "ec2-user"}
	var ids []string
	for i := range 130 {
		cc := model.Connection{Name: fmt.Sprintf("%s-%02d", names[i%6], i), Host: fmt.Sprintf("10.%d.%d.%d", i%6, i%4, i+1), User: users[i%5], FolderID: []string{"a", "a1", "k", "b", "c"}[i%5], Favorite: i%19 == 3}
		if i%7 == 0 {
			cc.Host = fmt.Sprintf("ec2-54-210-%d-17.compute-1.amazonaws.com", i)
		}
		if i%9 == 2 {
			cc.Port = 2222
		}
		if i == 8 {
			cc.Color = "#ef4444"
		}
		ids = append(ids, saveHost(t, p, cc).ID)
	}
	shot := func(tt *ui.Tester, name string) {
		for mode, dark := range map[string]bool{"light": false, "dark": true} {
			tt.SetDark(dark)
			tt.Frame()
			tt.Frame()
			f, e := os.Create(filepath.Join(dir, name+"-"+mode+".png"))
			if e != nil {
				t.Fatal(e)
			}
			if e = png.Encode(f, tt.Image()); e != nil {
				t.Fatal(e)
			}
			f.Close()
		}
		tt.SetDark(false)
	}
	_, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(tt, "home-fresh-import")
	p.SaveUIState("recent", strings.Join([]string{ids[8], ids[4], ids[14], ids[9], ids[5], ids[16], ids[3], ids[41], ids[60], ids[2], ids[7]}, "\n"))
	_, tt = start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(tt, "home-130")
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	shot(tt, "home-130-chosen")
	tt.Key(0, ui.KeyEscape)
	tt.Type("k8s 华东")
	shot(tt, "home-130-typed")
	tt.Key(0, ui.KeyEnter)
	if len(p.connects) != 0 {
		t.Fatal(p.connects)
	}
	shot(tt, "home-130-enter")
	tt.Key(0, ui.KeyEscape)
	tt.Key(0, ui.KeyEscape)
	click(t, tt, "展开活动栏")
	tt.SetSize(900, 560)
	shot(tt, "home-900-activity")
	tt.Key(appMod(), ui.KeyK)
	shot(tt, "home-palette")
	tt.Key(0, ui.KeyEscape)
	tt.Type("zzz")
	shot(tt, "home-none")
	p4 := newPlatform(t)
	for i := range 8 {
		ids = append(ids, saveHost(t, p4, model.Connection{Name: fmt.Sprintf("box-%d", i), Host: fmt.Sprintf("192.168.1.%d", i+10), User: "root"}).ID)
	}
	p4.SaveUIState("recent", strings.Join(ids[len(ids)-2:], "\n"))
	_, t4 := start(p4)
	t4.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(t4, "home-8")
	// Over a background picture: the rail and the page are translucent, as every other column.
	p5 := newPlatform(t)
	for i := range 8 {
		saveHost(t, p5, model.Connection{Name: fmt.Sprintf("box-%d", i), Host: fmt.Sprintf("192.168.1.%d", i+10), User: "root"})
	}
	p5.SetDataDir(t.TempDir())
	a5, t5 := start(p5)
	t5.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	a5.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{testutil.Picture(t)}) }
	click(t, ui.NewTester(a5.SettingsView, 880, 760), "选择背景图")
	shot(t5, "home-8-picture")
	t4.Type("deploy@10.0.0.9")
	shot(t4, "home-direct")
	p3 := newPlatform(t)
	ids = []string{saveHost(t, p3, model.Connection{Name: "root@133.167.103.224", Host: "133.167.103.224", User: "root"}).ID, saveHost(t, p3, model.Connection{Name: "133.167.103.224", Host: "133.167.103.224", User: "debian"}).ID}
	p3.SaveUIState("recent", strings.Join(ids, "\n"))
	_, t3 := start(p3)
	t3.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	shot(t3, "home-2")
	p2 := newPlatform(t)
	saveHost(t, p2, model.Connection{Name: "a-very-long-host-name-that-goes-on-and-on-prod-cn-east-1-kubernetes-node-group-blue-0001", Host: "ec2-54-210-17-17.compute-1.amazonaws.com.internal.example.com", User: "administrator-of-everything"})
	_, t2 := start(p2)
	shot(t2, "home-one")
	_, _, e := fixture(t)
	shot(e, "home-first-run")
}
