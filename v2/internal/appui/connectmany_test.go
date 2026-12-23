package appui_test

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// menuOf is the context menu of row.
func menuOf(t *testing.T, tt *ui.Tester, row string) []string {
	t.Helper()
	tt.Frame()
	if e := tt.RightClick(row); e != nil {
		t.Fatal(e)
	}
	return tt.Menu()
}
func menuPick(t *testing.T, tt *ui.Tester, row, item string) {
	t.Helper()
	menuOf(t, tt, row)
	if e := tt.ChooseMenuItem(item); e != nil {
		t.Fatal(e, tt.Menu())
	}
	tt.Frame()
}

func tabNames(a *appui.App) []string {
	var out []string
	for _, s := range a.Tabs {
		out = append(out, s.Title)
	}
	return out
}

// arrives is host name's session, as ConnectMany would report it.
func arrives(t *testing.T, p *fakePlatform, tt *ui.Tester, name string) *appui.Session {
	t.Helper()
	return session(t, p, tt, "s-"+name, name, stored(t, p, name))
}
func fails(t *testing.T, p *fakePlatform, tt *ui.Tester, name, why string, auth bool) {
	t.Helper()
	p.events = append(p.events, appui.Event{Failed: stored(t, p, name).ID, Host: name, Message: why, AuthFailed: auth})
	tt.Frame()
}

func TestFolderConnectsAllInTreeOrder(t *testing.T) {
	a, p, mt := treeFixture(t)
	raised := 0
	a.RaiseWindow = func(bool) { raised++ }
	if got := menuOf(t, mt, "生产"); got[0] != "连接全部（4 个主机）" || got[1] != "-" && got[1] != "" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	menuPick(t, mt, "生产", "连接全部（4 个主机）")
	want := []string{"web-1", "web-2", "web-10", "db"}
	if len(p.many) != 1 || !slices.Equal(p.many[0], want) || len(p.connects) != 0 || raised != 1 {
		t.Fatal(p.many, p.connects, raised)
	}
	// Nothing is left to open; the empty folder never had anything.
	if got := menuOf(t, mt, "生产"); got[0] != "已全部连接" {
		t.Fatalf("%q", got)
	}
	if mt.ChooseMenuItem("已全部连接") == nil {
		mt.Frame()
	}
	mt.CloseMenu()
	if got := menuOf(t, mt, "测试"); got[0] != "连接全部（0 个主机）" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	if len(p.many) != 1 {
		t.Fatal("a disabled item connected", p.many)
	}

	// The tabs take the order of the tree, whichever connects first; the first of them shows.
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	for _, n := range []string{"web-10", "db", "web-1", "web-2"} {
		arrives(t, p, tt, n)
	}
	if got := tabNames(a); !slices.Equal(got, want) || a.Active != 0 {
		t.Fatal(got, a.Active)
	}

	// A session that ended counts as not connected, and gets a new tab, as with 连接.
	a.Tabs[1].Terminal.Close()
	<-a.Tabs[1].Terminal.Done()
	menuPick(t, mt, "生产", "连接全部（1 个主机）")
	if len(p.connects) != 1 || p.connects[0].Name != "web-2" || len(p.many) != 1 {
		t.Fatal(p.connects, p.many)
	}
}

func TestSelectionConnects(t *testing.T) {
	_, p, mt := treeFixture(t)
	mt.Frame()
	// A range with Shift, right-clicked inside: the folder brings what it holds, each host once.
	click(t, mt, "Web")
	if e := mt.ClickWith(ui.Shift, "db"); e != nil {
		t.Fatal(e)
	}
	has(t, mt, "已选 5")
	if got := menuOf(t, mt, "web-2"); got[0] != "连接（4 个主机）" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	has(t, mt, "已选 5") // still all of them
	menuPick(t, mt, "Web", "连接（4 个主机）")
	if len(p.many) != 1 || !slices.Equal(p.many[0], []string{"web-1", "web-2", "web-10", "db"}) {
		t.Fatal(p.many)
	}
	// Outside of it, the row alone counts.
	if got := menuOf(t, mt, "bastion"); got[0] != "连接" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
}

// In a search a range takes the hosts found, not all of the folders that lead to them.
func TestSelectionConnectsInASearch(t *testing.T) {
	_, p, mt := treeFixture(t)
	click(t, mt, "搜索主机")
	mt.Type("web-1")
	wantRows(t, mt, "生产", "Web", "web-1", "web-10")
	if got := menuOf(t, mt, "生产"); got[0] != "连接全部（2 个主机）" { // those in sight
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	click(t, mt, "生产")
	mt.ClickWith(ui.Shift, "web-10")
	menuPick(t, mt, "web-1", "连接（2 个主机）")
	if len(p.many) != 1 || !slices.Equal(p.many[0], []string{"web-1", "web-10"}) {
		t.Fatal(p.many)
	}
}

// A flat place (收藏) takes a range too.
func TestSelectionConnectsInAFlatList(t *testing.T) {
	a, p, _ := treeFixture(t)
	for _, n := range []string{"web-1", "web-2", "bastion"} {
		cc := stored(t, p, n)
		cc.Favorite = true
		p.SaveConnection(cc, nil)
	}
	a, _ = start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "收藏")
	wantRows(t, mt, "bastion", "web-1", "web-2")
	click(t, mt, "bastion")
	mt.ClickWith(ui.Shift, "web-2")
	menuPick(t, mt, "web-1", "连接（3 个主机）")
	if len(p.many) != 1 || !slices.Equal(p.many[0], []string{"bastion", "web-1", "web-2"}) {
		t.Fatal(p.many)
	}
}

// manyHosts is a manager and a main window on n hosts h01, h02, … in folder 机房.
func manyHosts(t *testing.T, n int) (*appui.App, *fakePlatform, *ui.Tester, *ui.Tester) {
	t.Helper()
	p := newPlatform(t)
	if e := p.SaveFolder(model.Folder{ID: "f", Name: "机房"}); e != nil {
		t.Fatal(e)
	}
	for i := range n {
		saveHost(t, p, model.Connection{Name: fmt.Sprintf("h%02d", i+1), Host: fmt.Sprintf("10.0.0.%d", i+1), User: "root", FolderID: "f"})
	}
	a, tt := start(p)
	return a, p, tt, ui.NewTester(a.ManagerView, 1100, 700)
}

func TestConnectManyAsksAboveTen(t *testing.T) {
	_, p, _, mt := manyHosts(t, 11)
	menuPick(t, mt, "机房", "连接全部（11 个主机）")
	has(t, mt, "同时连接 11 个主机？", "每个主机会各打开一个标签页。")
	if len(p.many) != 0 {
		t.Fatal("connected before the answer")
	}
	click(t, mt, "取消")
	if len(p.many) != 0 || mt.HasText("同时连接 11 个主机？") {
		t.Fatal("cancel")
	}
	p.SaveUIState("recent", "old")
	menuPick(t, mt, "机房", "连接全部（11 个主机）")
	click(t, mt, "连接")
	if len(p.many) != 1 || len(p.many[0]) != 11 {
		t.Fatal(p.many)
	}

	_, p, _, mt = manyHosts(t, 10)
	menuPick(t, mt, "机房", "连接全部（10 个主机）")
	if len(p.many) != 1 {
		t.Fatal("ten hosts asked")
	}
}

// The first hosts of a batch go on top of the recent ones, which stay.
func TestConnectManyKeepsTheRecentHosts(t *testing.T) {
	a, p, _, _ := manyHosts(t, 8)
	old := saveHost(t, p, model.Connection{Name: "old", Host: "old", User: "u"})
	p.SaveUIState("recent", old.ID)
	a, _ = start(p)
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	menuPick(t, mt, "机房", "连接全部（8 个主机）")
	var want []string
	for i := range 5 {
		want = append(want, stored(t, p, fmt.Sprintf("h%02d", i+1)).ID)
	}
	if got := strings.Fields(p.UIState("recent")); !slices.Equal(got, append(want, old.ID)) {
		t.Fatal(got)
	}
}

// Failures of a batch make one message at its end, and no dialog, also for a refused login.
func TestConnectManySumsUpFailures(t *testing.T) {
	a, p, tt, mt := manyHosts(t, 5)
	menuPick(t, mt, "机房", "连接全部（5 个主机）")
	tt.Frame()
	has(t, tt, "连接中 h01", "连接中 h05")
	fails(t, p, tt, "h02", "ssh: unable to authenticate", true)
	fails(t, p, tt, "h04", "dial tcp: connection refused", false)
	arrives(t, p, tt, "h01")
	fails(t, p, tt, "h05", "已取消", false) // its question was declined: that is no failure
	for _, s := range tt.Texts() {
		if strings.Contains(s, "失败") {
			t.Fatal("told before the end:", s)
		}
	}
	arrives(t, p, tt, "h03")
	has(t, tt, "已连接 2 个主机，2 个失败：h02、h04")
	if tt.HasText("登录失败：h02") || tt.HasText("保存并重试") {
		t.Fatal("the retry dialog opened")
	}
	click(t, tt, "详情")
	if all := strings.Join(tt.Texts(), "\n"); !strings.Contains(all, "h02：认证失败：用户名、密码或密钥不正确\nh04：连接被拒绝：目标端口未开启 SSH 服务") {
		t.Fatal(all)
	}
	if got := tabNames(a); !slices.Equal(got, []string{"h01", "h03"}) {
		t.Fatal(got)
	}
	// The tree marks them, and the next press opens what is missing: alone, as 连接 does.
	if got := menuOf(t, mt, "机房"); got[0] != "连接全部（3 个主机）" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	click(t, mt, "取消选择")
	click(t, mt, "全部折叠")
	has(t, mt, "5 个主机，2 个已连接，2 个连接失败")
	// Outside of a batch a refused login asks as before.
	fails(t, p, tt, "h02", "ssh: unable to authenticate", true)
	has(t, tt, "登录失败：h02")
}

// What the user does in the main window decides what shows: a later tab of the batch stays behind.
func TestConnectManyDoesNotTakeTheFocus(t *testing.T) {
	a, p, tt, mt := manyHosts(t, 4)
	menuPick(t, mt, "机房", "连接全部（4 个主机）")
	arrives(t, p, tt, "h03")
	arrives(t, p, tt, "h04") // after the one that shows
	if a.Tabs[a.Active].Title != "h03" {
		t.Fatal(a.Active)
	}
	arrives(t, p, tt, "h02") // before it, and nothing was done yet
	if a.Tabs[a.Active].Title != "h02" {
		t.Fatal(a.Active)
	}
	tt.Type("l")
	tt.Key(0, ui.KeyL)
	arrives(t, p, tt, "h01")
	if got := tabNames(a); a.Tabs[a.Active].Title != "h02" || !slices.Equal(got, []string{"h01", "h02", "h03", "h04"}) {
		t.Fatal(got, a.Active)
	}
}

// A password being typed stays in its box as tabs open behind the question.
func TestConnectManyTabsOpenBehindAQuestion(t *testing.T) {
	_, p, tt, mt := manyHosts(t, 3)
	menuPick(t, mt, "机房", "连接全部（3 个主机）")
	done := make(chan struct{})
	q := &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "h03 · root@10.0.0.3:22", Many: true, Questions: []string{"密码"}, Echo: []bool{false}, Answers: make(chan []string, 1), Done: done}
	p.events = append(p.events, appui.Event{Prompt: q})
	tt.Frame()
	has(t, tt, "h03 · root@10.0.0.3:22", "全部取消（3 个）")
	tt.Type("sec")
	arrives(t, p, tt, "h02")
	arrives(t, p, tt, "h01")
	tt.Type("ret")
	tt.Key(0, ui.KeyEnter)
	select {
	case got := <-q.Answers:
		if len(got) != 1 || got[0] != "secret" {
			t.Fatal(got)
		}
	default:
		t.Fatal("not answered", tt.Texts())
	}
}

// The hosts still waiting can be given up one by one, by their tab, or all at once: from a question, the
// 连接中 page or a tab's menu.
func TestConnectManyCancel(t *testing.T) {
	a, p, tt, mt := manyHosts(t, 4)
	menuPick(t, mt, "机房", "连接全部（4 个主机）")
	tt.Frame()
	has(t, tt, "正在连接 h01…", "全部取消（4 个）")
	click(t, tt, "取消连接 h04")
	if !slices.Equal(p.cancelled, []string{stored(t, p, "h04").ID}) {
		t.Fatal(p.cancelled)
	}
	arrives(t, p, tt, "h02")
	if e := tt.RightClick("连接中 h01"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("全部取消（2 个）"); e != nil {
		t.Fatal(e, tt.Menu())
	}
	tt.Frame()
	if len(p.cancelled) != 3 || tt.HasText("连接中 h01") || tt.HasText("连接中 h03") || len(a.Tabs) != 1 {
		t.Fatal(p.cancelled, tt.Texts())
	}
	if got := menuOf(t, mt, "机房"); got[0] != "连接全部（3 个主机）" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()

	// Pressed while a batch runs, it adds to it: one message at the end.
	menuPick(t, mt, "机房", "连接全部（3 个主机）")
	tt.Frame()
	click(t, tt, "取消连接 h04")
	click(t, tt, "取消连接 h03")
	menuPick(t, mt, "机房", "连接全部（2 个主机）")
	fails(t, p, tt, "h01", "connection refused", false)
	arrives(t, p, tt, "h03")
	fails(t, p, tt, "h04", "connection refused", false)
	has(t, tt, "已连接 1 个主机，2 个失败：h01、h04")
}

// spacePlatform shows the folder 机房 and its hosts in a shared space a member only reads.
type spacePlatform struct{ *fakePlatform }

func (p spacePlatform) Snapshot() (appui.Snapshot, error) {
	s, e := p.fakePlatform.Snapshot()
	s.Spaces = []storage.SyncSpace{{ID: "ops", Name: "运维"}}
	for i := range s.Folders {
		s.Folders[i].Scope = "ops"
	}
	for i := range s.Connections {
		s.Connections[i].Scope = "ops"
	}
	return s, e
}

func TestReadOnlySpaceConnectsMany(t *testing.T) {
	_, p, _, _ := manyHosts(t, 3)
	a := appui.New(spacePlatform{p})
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "全部主机")
	if got := menuOf(t, mt, "机房"); got[0] != "连接全部（3 个主机）" || slices.Contains(got, "重命名…") || slices.Contains(got, "删除文件夹…") || !slices.Contains(got, "导出…") {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	click(t, mt, "h01")
	mt.ClickWith(ui.Shift, "h02")
	if got := menuOf(t, mt, "h02"); got[0] != "连接（2 个主机）" || slices.Contains(got, "移入回收站") {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	menuPick(t, mt, "机房", "连接全部（3 个主机）")
	if len(p.many) != 1 || len(p.many[0]) != 3 {
		t.Fatal(p.many)
	}
}

// The retry dialog saves the host, which a read-only space refuses: its failure is told as any other.
func TestReadOnlySpaceHasNoRetryDialog(t *testing.T) {
	p := newPlatform(t)
	saveHost(t, p, model.Connection{Name: "h01", Host: "10.0.0.1", User: "root"})
	tt := ui.NewTester(appui.New(spacePlatform{p}).View, 1280, 800)
	tt.Frame()
	fails(t, p, tt, "h01", "ssh: unable to authenticate", true)
	if tt.HasText("保存并重试") {
		t.Fatal("offers to save a read-only host")
	}
	has(t, tt, "连接 h01 失败：认证失败：用户名、密码或密钥不正确")
}

// TestConnectManyShots renders the menus and questions of connecting to several hosts, light and dark, into
// $NEXTSHELL_SHOTS. The menus are the window's own there: the system draws them in the app.
func TestConnectManyShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	shot := func(tt *ui.Tester, name string) {
		t.Helper()
		for mode, dark := range map[string]bool{"light": false, "dark": true} {
			tt.SetDark(dark)
			tt.Advance(time.Second)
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
	a, p, tt, _ := manyHosts(t, 23)
	mt := ui.NewTester(func(c *ui.Context) { c.SetMenuPresentation(ui.PopoverMenus); a.ManagerView(c) }, 960, 640)
	mt.Frame()
	mt.RightClick("机房")
	shot(mt, "menu-folder")
	mt.Key(0, ui.KeyEscape)
	mt.Advance(time.Second)
	click(t, mt, "h02")
	mt.ClickWith(ui.Shift, "h06")
	mt.RightClick("h04")
	shot(mt, "menu-selection")
	mt.Key(0, ui.KeyEscape)
	mt.Advance(time.Second)
	mt.RightClick("机房")
	click(t, mt, "连接全部（23 个主机）")
	shot(mt, "confirm")
	click(t, mt, "连接")
	mt.RightClick("机房")
	shot(mt, "menu-all-connected")
	mt.Key(0, ui.KeyEscape)
	shot(tt, "connecting")
	q := &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "h03 · root@10.0.0.3:22", Many: true, CanRemember: true, Questions: []string{"密码"}, Echo: []bool{false}, Answers: make(chan []string, 1), Done: make(chan struct{})}
	p.events = append(p.events, appui.Event{Prompt: q})
	shot(tt, "question")
	click(t, tt, "取消")
	for i := range 23 {
		if n := fmt.Sprintf("h%02d", i+1); i == 4 || i == 11 {
			fails(t, p, tt, n, "connection refused", false)
		} else {
			arrives(t, p, tt, n)
		}
		if i == 5 {
			shot(tt, "connecting-some-open")
		}
	}
	shot(tt, "summary")
}

// The first-seen key of a batch can be trusted for all hosts still waiting, by a click: the answer says so. The
// changed-key dialog, a lone host and a single connect have no such button.
func TestConnectManyTrustAll(t *testing.T) {
	_, p, tt, mt := manyHosts(t, 5)
	menuPick(t, mt, "机房", "连接全部（5 个主机）")
	key := appui.Prompt{Kind: appui.PromptHostKey, Host: "h03 · 10.0.0.3:22", Fingerprint: "SHA256:abc", Many: true}
	pr, _ := prompt(p, tt, key)
	has(t, tt, "全部取消（5 个）", "全部信任", "信任并连接")
	tt.Key(0, ui.KeyEnter) // Enter backs out, as without the button
	if got := answer(t, pr); got != nil || pr.TrustRest {
		t.Fatal("enter trusted", got)
	}
	pr, _ = prompt(p, tt, key)
	click(t, tt, "全部信任")
	if got := answer(t, pr); got == nil || !pr.TrustRest {
		t.Fatal("not trusted for all", got, pr.TrustRest)
	}
	pr, _ = prompt(p, tt, key)
	click(t, tt, "信任并连接")
	if got := answer(t, pr); got == nil || pr.TrustRest {
		t.Fatal("trusted for all by the one host's button")
	}

	changed := appui.Prompt{Kind: appui.PromptHostKeyChanged, Host: "h03 · 10.0.0.3:22", Fingerprint: "SHA256:new", OldFingerprint: "SHA256:old", Many: true}
	pr, _ = prompt(p, tt, changed)
	has(t, tt, "主机指纹已变化", "全部取消（5 个）")
	if tt.HasText("全部信任") {
		t.Fatal("on the changed key")
	}
	click(t, tt, "断开")
	answer(t, pr)

	for _, h := range []string{"h01", "h02", "h04", "h05"} {
		arrives(t, p, tt, h)
	}
	pr, _ = prompt(p, tt, key)
	if tt.HasText("全部信任") || tt.HasText("全部取消") {
		t.Fatal("with one host waiting")
	}
	click(t, tt, "取消")
	answer(t, pr)

	key.Many = false
	pr, _ = prompt(p, tt, key)
	if tt.HasText("全部信任") {
		t.Fatal("on a single connect")
	}
	click(t, tt, "取消")
	answer(t, pr)
}
