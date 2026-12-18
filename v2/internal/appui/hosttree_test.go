package appui_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// treeFixture is 生产 › Web › web-1, web-2, web-10; 生产 › db; 测试 (empty); and bastion at the top.
func treeFixture(t *testing.T) (*appui.App, *fakePlatform, *ui.Tester) {
	t.Helper()
	p := newPlatform(t)
	for _, f := range []model.Folder{{ID: "prod", Name: "生产"}, {ID: "web", Name: "Web", ParentID: "prod"}, {ID: "test", Name: "测试", SortIndex: 1}} {
		if e := p.SaveFolder(f); e != nil {
			t.Fatal(e)
		}
	}
	for i, n := range []string{"web-10", "web-2", "web-1"} {
		saveHost(t, p, model.Connection{Name: n, Host: fmt.Sprintf("10.0.0.%d", i+1), User: "root", FolderID: "web"})
	}
	saveHost(t, p, model.Connection{Name: "db", Host: "10.0.1.1", User: "root", FolderID: "prod"})
	saveHost(t, p, model.Connection{Name: "bastion", Host: "1.2.3.4", User: "ops"})
	a, _ := start(p)
	return a, p, ui.NewTester(a.ManagerView, 1100, 700)
}

// treeRows are the rows the tree shows, top to bottom.
func treeRows(tt *ui.Tester) []string {
	var out []string
	for _, v := range tt.AccessAll() {
		if v.Role == ui.RoleTreeItem && v.Bounds.X > 180 {
			out = append(out, v.Name)
		}
	}
	return out
}

func wantRows(t *testing.T, tt *ui.Tester, want ...string) {
	t.Helper()
	tt.Frame()
	if got := treeRows(tt); !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
}

func in(t *testing.T, p *fakePlatform, name string) string { return stored(t, p, name).FolderID }

func TestTreeShowsHostsInTheirFoldersNaturallySorted(t *testing.T) {
	_, p, mt := treeFixture(t)
	wantRows(t, mt, "生产", "Web", "web-1", "web-2", "web-10", "db", "测试", "bastion")
	click(t, mt, "按地址排序")
	wantRows(t, mt, "生产", "Web", "web-10", "web-2", "web-1", "db", "测试", "bastion")
	click(t, mt, "按名称排序")
	click(t, mt, "按名称排序")
	wantRows(t, mt, "生产", "Web", "web-10", "web-2", "web-1", "db", "测试", "bastion")
	click(t, mt, "按名称排序")

	// What is closed stays closed the next time, and folders made since are open.
	click(t, mt, "全部折叠")
	wantRows(t, mt, "生产", "测试", "bastion")
	if e := p.SaveFolder(model.Folder{ID: "new", Name: "新", SortIndex: 2}); e != nil {
		t.Fatal(e)
	}
	saveHost(t, p, model.Connection{Name: "n", Host: "n", User: "u", FolderID: "new"})
	a, _ := start(p)
	again := ui.NewTester(a.ManagerView, 1100, 700)
	wantRows(t, again, "生产", "测试", "新", "n", "bastion")
	click(t, again, "全部折叠")
	click(t, again, "全部展开")
	wantRows(t, again, "生产", "Web", "web-1", "web-2", "web-10", "db", "测试", "新", "n", "bastion")
}

// A search opens the way to what it finds, and leaves the tree as it was.
func TestTreeSearchOpensAndRestores(t *testing.T) {
	_, _, mt := treeFixture(t)
	click(t, mt, "全部折叠")
	click(t, mt, "搜索主机")
	mt.Type("web-2")
	wantRows(t, mt, "生产", "Web", "web-2")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Type("测试") // an empty folder is found by its name
	wantRows(t, mt, "测试")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Key(0, ui.KeyBackspace)
	wantRows(t, mt, "生产", "测试", "bastion")
}

// Rows drag by any part of them, several at once, folders too, onto a folder or a host in it; 撤销 puts each
// back where it was.
func TestTreeDragMovesAndUndoes(t *testing.T) {
	_, p, mt := treeFixture(t)
	drag(t, mt, "bastion", "db") // a host stands for the folder around it
	if in(t, p, "bastion") != "prod" {
		t.Fatal("bastion in", in(t, p, "bastion"))
	}
	click(t, mt, "撤销")
	if in(t, p, "bastion") != "" {
		t.Fatal("not undone", in(t, p, "bastion"))
	}
	mt.Advance(10 * time.Second)

	click(t, mt, "bastion")
	mt.ClickWith(ui.Cmd, "web-1")
	has(t, mt, "已选 2")
	drag(t, mt, "bastion", "测试")
	if in(t, p, "bastion") != "test" || in(t, p, "web-1") != "test" || in(t, p, "web-2") != "web" {
		t.Fatal("moved", in(t, p, "bastion"), in(t, p, "web-1"), in(t, p, "web-2"))
	}
	click(t, mt, "撤销")
	if in(t, p, "bastion") != "" || in(t, p, "web-1") != "web" {
		t.Fatal("not undone", in(t, p, "bastion"), in(t, p, "web-1"))
	}
	mt.Advance(10 * time.Second)

	parent := func(id string) string {
		s, _ := p.Snapshot()
		i := slices.IndexFunc(s.Folders, func(f model.Folder) bool { return f.ID == id })
		return s.Folders[i].ParentID
	}
	drag(t, mt, "Web", "测试")
	if parent("web") != "test" {
		t.Fatal("folder in", parent("web"))
	}
	drag(t, mt, "测试", "Web") // a folder does not go into itself
	if parent("test") != "" {
		t.Fatal("folder in its own child")
	}
	drag(t, mt, "Web", "全部主机") // the place on the left is the top
	if parent("web") != "" {
		t.Fatal("not at the top", parent("web"))
	}
}

// Deleting a folder says how many hosts go to the recycle bin, which the manager shows itself.
func TestDeleteFolderWithHosts(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "生产")
	click(t, mt, "删除…")
	has(t, mt, "删除文件夹「生产」", "4 个主机会移入回收站，恢复后回到顶层。文件夹和子文件夹直接删除，无法恢复。")
	click(t, mt, "取消")
	wantRows(t, mt, "生产", "Web", "web-1", "web-2", "web-10", "db", "测试", "bastion")
	click(t, mt, "删除…")
	click(t, mt, "删除文件夹")
	wantRows(t, mt, "测试", "bastion")
	click(t, mt, "回收站")
	has(t, mt, "web-1", "web-2", "web-10", "db", "清空回收站（4）")
	click(t, mt, "恢复")
	s, _ := p.Snapshot()
	if n := len(slices.DeleteFunc(s.Connections, func(c model.Connection) bool { return c.Deleted })); n != 2 {
		t.Fatal(n, "hosts after one came back")
	}
}

// New records go where the choice is.
func TestNewFolderAndHostGoWhereChosen(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "web-1")
	click(t, mt, "新建文件夹")
	mt.Type("内层")
	mt.Key(0, ui.KeyEnter)
	s, _ := p.Snapshot()
	i := slices.IndexFunc(s.Folders, func(f model.Folder) bool { return f.Name == "内层" })
	if i < 0 || s.Folders[i].ParentID != "web" {
		t.Fatal(s.Folders)
	}
	mt.Frame()
	click(t, mt, "+ 新建主机") // the folder just made is chosen
	pmClickField(t, mt, "地址")
	mt.Type("10.9.9.9")
	pmClickField(t, mt, "用户名")
	mt.Type("root")
	click(t, mt, "保存主机")
	if in(t, p, "10.9.9.9") != s.Folders[i].ID {
		t.Fatal("host in", in(t, p, "10.9.9.9"))
	}
}

// Favorites and recents list hosts alone, with the folder each is in.
func TestFavoritesAndRecentsAreFlat(t *testing.T) {
	_, p, mt := treeFixture(t)
	if e := mt.RightClick("web-2"); e != nil {
		t.Fatal(e)
	}
	mt.ChooseMenuItem("收藏")
	click(t, mt, "收藏")
	wantRows(t, mt, "web-2")
	has(t, mt, "生产 / Web")
	click(t, mt, "最近连接")
	has(t, mt, "还没有连接过主机")
	_ = p
}

// The first click of a double click where the card will open still lets the second reach the row.
func TestDoubleClickUnderTheClosedCardConnects(t *testing.T) {
	_, p, mt := treeFixture(t)
	v, _ := pmTile(mt, "web-2")
	x, y := v.Bounds.X+v.Bounds.W-20, v.Bounds.Y+v.Bounds.H/2
	mt.ClickAt(x, y)
	if mt.HasText("复制地址 root@10.0.0.2:22") {
		t.Fatal("the card opened over the spot clicked")
	}
	mt.ClickAt(x, y)
	if len(p.connects) != 1 || p.connects[0].Name != "web-2" {
		t.Fatal("no connect", p.connects)
	}
}

// Hundreds of hosts build no more than the rows in view.
func TestTreeOfManyHostsStaysQuick(t *testing.T) {
	p := newPlatform(t)
	for i := range 20 {
		p.SaveFolder(model.Folder{ID: fmt.Sprint("f", i), Name: fmt.Sprint("组", i)})
	}
	for i := range 600 {
		saveHost(t, p, model.Connection{Name: fmt.Sprintf("host-%d", i), Host: "h", User: "u", FolderID: fmt.Sprint("f", i%20)})
	}
	a, _ := start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	if rows := treeRows(mt); len(rows) != 20 {
		t.Fatal("many hosts do not start as folders alone", rows)
	}
	v, _ := pmTile(mt, "组0")
	mt.ClickAt(v.Bounds.X+40, v.Bounds.Y+10)
	mt.ClickAt(v.Bounds.X+40, v.Bounds.Y+10)
	mt.Frame()
	a, _ = start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 800) // rows of 32: room for more than the 20 folders
	if rows := treeRows(mt); len(rows) < 22 || rows[1] != "host-0" {
		t.Fatal("the folder opened is not kept open", rows)
	}
	// Scrolled into a folder, the tree names it at the top; a click goes back to it.
	if _, ok := mt.AccessByRole(ui.RoleButton, "回到文件夹 组0"); ok {
		t.Fatal("folder named twice")
	}
	mt.Scroll(600, 400, 0, 400)
	mt.Frame()
	click(t, mt, "回到文件夹 组0")
	mt.Frame()
	if rows := treeRows(mt); rows[0] != "组0" {
		t.Fatal("not back at the folder", rows)
	}
	n := 0
	for _, s := range treeRows(mt) {
		if strings.HasPrefix(s, "host-") {
			n++
		}
	}
	if n == 0 || n > 60 {
		t.Fatal(n, "host rows built")
	}
	began := time.Now()
	for range 100 {
		mt.Frame()
	}
	t.Logf("a frame takes %v", time.Since(began)/100)
}

// A range or Cmd+A in a search takes the hosts found, not the folders on the way to them with all the
// hosts the search hides; a folder counts what was found in it.
func TestSearchActsOnlyOnWhatItFound(t *testing.T) {
	_, p, mt := treeFixture(t)
	saveHost(t, p, model.Connection{Name: "x-web", Host: "x", User: "u", FolderID: "test"})
	saveHost(t, p, model.Connection{Name: "hidden", Host: "y", User: "u", FolderID: "test"})
	a, _ := start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "搜索主机")
	mt.Type("web-1")
	wantRows(t, mt, "生产", "Web", "web-1", "web-10")
	folderCounts(t, mt, "生产", "2")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Type("x-we")
	wantRows(t, mt, "测试", "x-web")
	click(t, mt, "x-web")
	mt.ClickWith(ui.Cmd, "测试")
	has(t, mt, "已选 1")
	click(t, mt, "移入回收站")
	if !stored(t, p, "x-web").Deleted || stored(t, p, "hidden").Deleted {
		t.Fatal("deleted more than was found")
	}
	click(t, mt, "搜索主机")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Type("测试") // a folder's name finds what is in it too
	wantRows(t, mt, "测试", "hidden")
	folderCounts(t, mt, "测试", "1")
}

// The form of a host moved meanwhile saves it where it is now, and that of one deleted closes.
func TestFormFollowsItsHost(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "bastion")
	click(t, mt, "编辑…")
	drag(t, mt, "bastion", "测试")
	pmClickField(t, mt, "地址")
	mt.Type("9")
	click(t, mt, "保存主机")
	if c := stored(t, p, "bastion"); c.FolderID != "test" || c.Host == "1.2.3.4" {
		t.Fatal(c.FolderID, c.Host)
	}
	click(t, mt, "编辑…")
	click(t, mt, "移入回收站")
	if mt.HasText("编辑主机") || !stored(t, p, "bastion").Deleted {
		t.Fatal("the form of a deleted host stays", mt.Texts())
	}
}

// Rows out of sight are out of the choice: the bar, the card and 新建 go by what the user sees.
func TestHiddenRowsAreNotActedOn(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "bastion")
	mt.ClickWith(ui.Cmd, "web-1")
	has(t, mt, "已选 2")
	click(t, mt, "搜索主机")
	mt.Type("bast")
	mt.Frame()
	has(t, mt, "已选 1", "复制地址 ops@1.2.3.4:22")
	if mt.HasText("复制地址 root@10.0.0.3:22") {
		t.Fatal("the card is a hidden host's")
	}
	click(t, mt, "搜索主机")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Type("db")
	mt.Frame()
	if mt.HasText("已选 1") {
		t.Fatal("a hidden host is chosen")
	}
	click(t, mt, "新建文件夹")
	mt.Type("顶上")
	mt.Key(0, ui.KeyEnter)
	s, _ := p.Snapshot()
	i := slices.IndexFunc(s.Folders, func(f model.Folder) bool { return f.Name == "顶上" })
	if i < 0 || s.Folders[i].ParentID != "" {
		t.Fatal("made inside a folder out of sight", s.Folders)
	}
}

func TestEmptyPlaceHasNoChoice(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "收藏")
	click(t, mt, "搜索主机")
	mt.Type("web-2")
	mt.Frame()
	click(t, mt, "web-2")
	has(t, mt, "已选 1")
	click(t, mt, "搜索主机")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Key(0, ui.KeyBackspace)
	mt.Frame()
	has(t, mt, "还没有收藏")
	if mt.HasText("已选 1") || mt.HasText("移入回收站") {
		t.Fatal("acts on rows not shown", mt.Texts())
	}
	_ = p
}

// A reload while searching keeps the results where they were, and closed what the user closed.
func TestReloadKeepsTheSearchInPlace(t *testing.T) {
	p := newPlatform(t)
	p.SaveFolder(model.Folder{ID: "f", Name: "F"})
	for i := range 200 {
		saveHost(t, p, model.Connection{Name: fmt.Sprintf("h%03d", i), Host: "x", User: "u", FolderID: "f"})
	}
	a, _ := start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "搜索主机")
	mt.Type("h")
	mt.Scroll(600, 400, 0, 2400)
	mt.Frame()
	mt.Frame()
	before := treeRows(mt)
	name := before[5]
	if e := mt.RightClick(name); e != nil {
		t.Fatal(e)
	}
	if e := mt.ChooseMenuItem("收藏"); e != nil {
		t.Fatal(e)
	}
	mt.Frame()
	mt.Frame()
	if after := treeRows(mt); !slices.Contains(after, name) || before[0] == "F" {
		t.Fatal("jumped", before, after)
	}
}

// A drag let go on the column titles is given up; on the room below the rows it goes to the top.
func TestDropOutsideTheRows(t *testing.T) {
	_, p, mt := treeFixture(t)
	drag(t, mt, "web-1", "按地址排序")
	if in(t, p, "web-1") != "web" {
		t.Fatal("moved by a drop on the titles", in(t, p, "web-1"))
	}
}

// Folding the folder of the host being edited asks nothing and keeps the form.
func TestFoldingKeepsTheForm(t *testing.T) {
	_, _, mt := treeFixture(t)
	click(t, mt, "web-1")
	click(t, mt, "编辑…")
	pmClickField(t, mt, "地址")
	mt.Type("9")
	click(t, mt, "Web")
	has(t, mt, "放弃未保存的修改？") // another choice still asks
	click(t, mt, "继续编辑")
	v, _ := pmTile(mt, "Web")
	mt.ClickAt(v.Bounds.X+28, v.Bounds.Y+15) // its arrow
	mt.Frame()
	if mt.HasText("放弃未保存的修改？") || !mt.HasText("编辑主机") || mt.HasText("web-2") {
		t.Fatal(mt.Texts())
	}
	click(t, mt, "全部折叠")
	click(t, mt, "全部展开") // one press each, whatever was closed by hand
	wantRows(t, mt, "生产", "Web", "web-1", "web-2", "web-10", "db", "测试", "bastion")
}

// What a search was for stays in sight once it is cleared, also in a folder that was closed.
func TestClearedSearchLeavesTheChoiceInSight(t *testing.T) {
	_, _, mt := treeFixture(t)
	click(t, mt, "全部折叠")
	click(t, mt, "搜索主机")
	mt.Type("web-2")
	mt.Frame()
	click(t, mt, "web-2")
	click(t, mt, "搜索主机")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Key(0, ui.KeyBackspace)
	mt.Frame()
	mt.Frame()
	wantRows(t, mt, "生产", "Web", "web-1", "web-2", "web-10", "db", "测试", "bastion")
	has(t, mt, "已选 1", "复制地址 root@10.0.0.2:22")
}

// A closed folder says what its hosts' rows would: here that one lacks its key.
func TestClosedFolderShowsMissingKeys(t *testing.T) {
	_, p, _ := treeFixture(t)
	saveHost(t, p, model.Connection{Name: "legacy", Host: "l", User: "u", Auth: "key", NeedsKeyRebind: true, OriginalAuth: "key", FolderID: "web"})
	a, _ := start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	if mt.HasText("5 个主机，1 个缺少密钥") {
		t.Fatal("marked though open")
	}
	click(t, mt, "全部折叠")
	mt.Frame()
	has(t, mt, "5 个主机，1 个缺少密钥")
}

func TestImportShowsWhereHostsWent(t *testing.T) {
	_, p, mt := treeFixture(t)
	id := stored(t, p, "web-2").ID
	a, tt := start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "密钥")
	p.events = append(p.events, appui.Event{Message: "已导入 1 个主机，跳过 0 个", Imported: id})
	tt.Frame()
	mt.Frame()
	mt.Frame()
	has(t, mt, "已选 1", "4 个主机，1 个子文件夹")
}
