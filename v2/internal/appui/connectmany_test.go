package appui_test

import (
	"fmt"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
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

// lightAndDark writes the window as dir/name-light.png and dir/name-dark.png.
func lightAndDark(t *testing.T, tt *ui.Tester, dir, name string) {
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

// TestConnectManyShots renders the menus and questions of connecting to several hosts, light and dark, into
// $NEXTSHELL_SHOTS. The menus are the window's own there: the system draws them in the app.
func TestConnectManyShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	shot := func(tt *ui.Tester, name string) { t.Helper(); lightAndDark(t, tt, dir, name) }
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

// ends closes the terminals of sessions, as a network loss does.
func ends(tt *ui.Tester, sessions ...*appui.Session) {
	for _, s := range sessions {
		s.Terminal.Close()
		<-s.Terminal.Done()
	}
	tt.Frame()
}

// back is the session that replaces old, as Reconnect and ReconnectMany would report it.
func back(t *testing.T, p *fakePlatform, tt *ui.Tester, old *appui.Session) *appui.Session {
	t.Helper()
	s := &appui.Session{ID: old.ID + "'", Replaces: old.ID, Title: old.Connection.Name, Terminal: newTerminal(t, "$ "), Connection: old.Connection}
	p.events = append(p.events, appui.Event{Session: s})
	tt.Frame()
	return s
}
func backFails(p *fakePlatform, tt *ui.Tester, old *appui.Session, why string, auth bool) {
	p.events = append(p.events, appui.Event{Failed: old.Connection.ID, Reconnect: old.ID, Host: old.Connection.Name, Message: why, AuthFailed: auth && old.Connection.ID != ""})
	tt.Frame()
}

// states are what the tabs say, by the label of their dots.
func states(tt *ui.Tester) (out []string) {
	for _, s := range tt.Texts() {
		if v, ok := strings.CutPrefix(s, "状态 "); ok {
			out = append(out, v)
		}
	}
	return out
}

// lost is a window with live web, dead web, a shell that exited, dead web again, dead db, and a dead quick
// connection; db shows.
func lost(t *testing.T) (*appui.App, *fakePlatform, *ui.Tester, map[string]*appui.Session) {
	t.Helper()
	p := newPlatform(t)
	web := saveHost(t, p, model.Connection{Name: "web", Host: "web", User: "u"})
	db := saveHost(t, p, model.Connection{Name: "db", Host: "db", User: "u"})
	a, tt := start(p)
	m := map[string]*appui.Session{}
	for _, v := range []struct {
		id string
		cc model.Connection
	}{{"live", web}, {"web1", web}, {"shell", model.Connection{Name: "本地终端"}}, {"web2", web}, {"db", db}, {"quick", model.Connection{Name: "u@quick", Host: "quick", Port: 22, User: "u"}}} {
		m[v.id] = session(t, p, tt, v.id, v.cc.Name, v.cc)
	}
	click(t, tt, "db")
	ends(tt, m["web1"], m["shell"], m["web2"], m["db"], m["quick"])
	return a, p, tt, m
}

func TestReconnectAllInPlace(t *testing.T) {
	a, p, tt, m := lost(t)
	// Offered on the card, in every tab's menu and in the palette; the shell is not counted.
	has(t, tt, "全部重新连接（4 个）")
	for _, tab := range []string{"web", "本地终端"} {
		if got := menuOf(t, tt, tab); !slices.Contains(got, "全部重新连接（4 个）") {
			t.Fatalf("%q", got)
		}
		tt.CloseMenu()
	}
	click(t, tt, "全部重新连接（4 个）")
	tt.Frame()
	if len(p.manyBack) != 1 || !slices.Equal(p.manyBack[0], []string{"db", "web1", "web2", "quick"}) || p.reconnected != 0 {
		t.Fatal(p.manyBack, p.reconnected)
	}
	if got := states(tt); !slices.Equal(got, []string{"已连接", "连接中", "已退出", "连接中", "连接中", "连接中"}) {
		t.Fatal(got)
	}
	if tt.HasText("连接中 web") || tt.HasText("全部重新连接") {
		t.Fatal(tt.Texts())
	}

	// The one that shows comes alive under the command bar being typed in; the others change nothing.
	click(t, tt, "命令输入")
	tt.Type("up")
	back(t, p, tt, m["web2"])
	back(t, p, tt, m["db"])
	tt.Type("time")
	tt.Key(0, ui.KeyEnter)
	if !slices.Equal(p.sent, []string{"uptime"}) || a.Tabs[a.Active].ID != "db'" {
		t.Fatal(p.sent, ids(a), a.Active)
	}
	if got := states(tt); !slices.Equal(got, []string{"已连接", "连接中", "已退出", "已连接", "已连接", "连接中"}) {
		t.Fatal(got) // the other tab of web still waits
	}
	back(t, p, tt, m["quick"])
	back(t, p, tt, m["web1"])
	if got := ids(a); got != "liveweb1'shellweb2'db'quick'" || a.Tabs[a.Active].ID != "db'" {
		t.Fatal(got, a.Active)
	}
	if tt.HasText("个会话") || len(p.closed) != 4 || slices.Contains(p.closed, "live") {
		t.Fatal(p.closed, tt.Texts())
	}
	if got := menuOf(t, tt, "db"); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "全部重新连接") }) {
		t.Fatalf("%q", got)
	}
	tt.CloseMenu()
}

// The terminal that shows takes the keyboard its predecessor had.
func TestReconnectAllKeepsTheTerminalTheKeyboard(t *testing.T) {
	a, p, tt, m := lost(t)
	click(t, tt, "Terminal")
	menuPick(t, tt, "db", "全部重新连接（4 个）")
	far := typedBack(t, p, tt, m["db"])
	tt.Type("ls")
	receives(t, far, "ls")
	back(t, p, tt, m["web1"])
	tt.Type("-l")
	receives(t, far, "-l")
	if a.Tabs[a.Active].ID != "db'" {
		t.Fatal(a.Active)
	}
}

// What lies over the window keeps the keyboard as the terminal under it comes alive.
func TestReconnectAllUnderThePaletteAndAQuestion(t *testing.T) {
	_, p, tt, m := lost(t)
	click(t, tt, "全部重新连接（4 个）")
	tt.Key(appMod(), ui.KeyK)
	tt.Type("re")
	far := typedBack(t, p, tt, m["db"])
	tt.Type("boot")
	if !tt.HasText("没有结果") || !tt.Focused("命令面板") {
		t.Fatal(tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	click(t, tt, "Terminal")
	tt.Type("ls")
	receives(t, far, "ls") // and nothing before it

	// So does the question of another tab of the run, on the control it was on.
	_, p, tt, m = lost(t)
	click(t, tt, "全部重新连接（4 个）")
	pr, _ := prompt(p, tt, appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "u@web:22", Many: true, CanRemember: true, Questions: []string{"密码"}, Echo: []bool{false}})
	tt.Type("secret")
	tt.Key(0, ui.KeyTab)
	typedBack(t, p, tt, m["db"])
	tt.Key(0, ui.KeySpace)
	click(t, tt, "连接")
	if got := answer(t, pr); !slices.Equal(got, []string{"secret"}) || !pr.Remember {
		t.Fatal(got, pr.Remember)
	}
}

// Nor does a single 重新连接 take the keyboard from the palette; from the command bar it does.
func TestReconnectUnderThePalette(t *testing.T) {
	_, p, tt, m := lost(t)
	click(t, tt, "重新连接")
	tt.Key(appMod(), ui.KeyK)
	tt.Type("re")
	far := typedBack(t, p, tt, m["db"])
	tt.Type("boot")
	if !tt.HasText("没有结果") || !tt.Focused("命令面板") {
		t.Fatal(tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	click(t, tt, "Terminal")
	tt.Type("ls")
	receives(t, far, "ls") // and nothing before it

	_, p, tt, m = lost(t)
	click(t, tt, "命令输入")
	tt.Key(0, ui.KeyEnter)
	far = typedBack(t, p, tt, m["db"])
	tt.Type("ls")
	receives(t, far, "ls")
}

// The grid the user watches the sessions return in stays, with the keyboard in it.
func TestReconnectAllKeepsTheGrid(t *testing.T) {
	a, p, tt, m := lost(t)
	menuPick(t, tt, "db", "全部重新连接（4 个）")
	click(t, tt, "监视网格")
	back(t, p, tt, m["web1"])
	back(t, p, tt, m["db"])
	if !a.GridOn() || !tt.Focused("会话预览 db") || a.Tabs[a.Active].ID != "db'" {
		t.Fatal(a.GridOn(), a.Active)
	}
}

// A close being asked about is still of a tab that comes back meanwhile, and says that it is connected again.
func TestReconnectAllUnderACloseQuestion(t *testing.T) {
	a, p, tt, m := lost(t)
	menuPick(t, tt, "db", "全部重新连接（4 个）")
	menuPick(t, tt, "db", "关闭其他")
	has(t, tt, "关闭 5 个标签页？", "其中 1 个连接未断开，关闭会中断正在运行的命令。")
	back(t, p, tt, m["web1"])
	has(t, tt, "关闭 5 个标签页？", "其中 2 个连接未断开，关闭会中断正在运行的命令。")
	click(t, tt, "断开并关闭")
	tt.Frame()
	if got := ids(a); got != "db" || !slices.Contains(p.closed, "web1'") {
		t.Fatal(got, p.closed)
	}
}

// Ctrl+Tab goes back to the tab used before, whichever session returned last.
func TestReconnectAllKeepsTheOrderOfUse(t *testing.T) {
	a, p, tt, m := lost(t)
	click(t, tt, "web (2)")
	click(t, tt, "db")
	click(t, tt, "全部重新连接（4 个）")
	for _, id := range []string{"db", "web2", "quick", "web1"} {
		back(t, p, tt, m[id])
	}
	tt.HoldModifiers(ui.Ctrl)
	tt.Key(ui.Ctrl, ui.KeyTab)
	tt.HoldModifiers(0)
	tt.Frame()
	if a.Tabs[a.Active].ID != "web1'" {
		t.Fatal(a.Tabs[a.Active].ID)
	}
}

// typedBack is back, with the server's end of the new session's connection.
func typedBack(t *testing.T, p *fakePlatform, tt *ui.Tester, old *appui.Session) net.Conn {
	t.Helper()
	near, far := net.Pipe()
	term, e := terminal.New(terminal.Options{Conn: near, NoClipboardWrite: true, Padding: kit.TerminalPadding})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { far.Close(); term.Close() })
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: old.ID + "'", Replaces: old.ID, Title: old.Title, Terminal: term, Connection: old.Connection}})
	tt.Frame()
	return far
}

func TestReconnectAllFromTheBannerAndThePalette(t *testing.T) {
	_, p, tt, m := lost(t)
	tt.Key(appMod(), ui.KeyB)
	has(t, tt, "按回车重新连接")
	click(t, tt, "Terminal")
	click(t, tt, "全部重新连接（4 个）")
	if len(p.manyBack) != 1 || tt.HasText("按回车重新连接") || tt.Focused("发送") {
		t.Fatal(p.manyBack)
	}
	far := typedBack(t, p, tt, m["db"])
	tt.Type("cd")
	receives(t, far, "cd")

	_, p, tt, m = lost(t)
	tt.Key(appMod(), ui.KeyK)
	tt.Type("重连")
	has(t, tt, "全部重新连接")
	click(t, tt, "全部重新连接")
	if len(p.manyBack) != 1 {
		t.Fatal(p.manyBack)
	}
	// With one tab left there is nothing to do together.
	for _, id := range []string{"web1", "web2", "quick", "db"} {
		back(t, p, tt, m[id])
	}
	s := session(t, p, tt, "one", "one", remoteHost("one"))
	ends(tt, s)
	has(t, tt, "已断开 · 按回车重新连接")
	if tt.HasText("全部重新连接") {
		t.Fatal(tt.Texts())
	}
	// A shell's card stays as it is.
	s = session(t, p, tt, "two", "two", remoteHost("two"))
	l := session(t, p, tt, "l", "本地终端", model.Connection{})
	ends(tt, s, l)
	has(t, tt, "终端已退出 · 按回车重新打开")
	if tt.HasText("全部重新连接") {
		t.Fatal(tt.Texts())
	}
}

// Failures of a batch make one message, which tells the tabs of one host apart.
func TestReconnectAllSumsUpFailures(t *testing.T) {
	_, p, tt, m := lost(t)
	click(t, tt, "全部重新连接（4 个）")
	backFails(p, tt, m["web2"], "ssh: unable to authenticate", true)
	backFails(p, tt, m["quick"], "connection refused", false)
	back(t, p, tt, m["db"])
	if tt.HasText("保存并重试") || tt.HasText("个会话") {
		t.Fatal("told before the end", tt.Texts())
	}
	if got := states(tt); !slices.Equal(got, []string{"已连接", "连接中", "已退出", "失败", "已连接", "失败"}) {
		t.Fatal(got)
	}
	back(t, p, tt, m["web1"])
	has(t, tt, "已重新连接 2 个会话，2 个失败：web (3)、u@quick")
	click(t, tt, "详情")
	if all := strings.Join(tt.Texts(), "\n"); !strings.Contains(all, "web (3)：认证失败：用户名、密码或密钥不正确\nu@quick：连接被拒绝：目标端口未开启 SSH 服务") {
		t.Fatal(all)
	}
	click(t, tt, "关闭")
	// Alone, a refused login asks as before.
	click(t, tt, "重新连接 web (3)")
	backFails(p, tt, m["web2"], "ssh: unable to authenticate", true)
	has(t, tt, "登录失败：web")
}

// A tab that failed and is tried again before the end counts as that try ends, in the run or by itself.
func TestReconnectAllCountsTheLastTry(t *testing.T) {
	_, p, tt, m := lost(t)
	click(t, tt, "全部重新连接（4 个）")
	backFails(p, tt, m["web2"], "connection refused", false)
	backFails(p, tt, m["quick"], "connection refused", false)
	backFails(p, tt, m["db"], "connection refused", false)
	click(t, tt, "重新连接") // db, by itself
	back(t, p, tt, m["db"])
	menuPick(t, tt, "web (3)", "全部重新连接（2 个）")
	backFails(p, tt, m["quick"], "i/o timeout", false)
	back(t, p, tt, m["web2"])
	back(t, p, tt, m["web1"])
	has(t, tt, "已重新连接 2 个会话，1 个失败：u@quick")
}

// The first new tab comes forward whatever the user did while tabs were only reconnecting.
func TestConnectManyComesForwardBesideAReconnect(t *testing.T) {
	a, p, tt, mt := manyHosts(t, 4)
	ends(tt, arrives(t, p, tt, "h01"), arrives(t, p, tt, "h02"))
	click(t, tt, "全部重新连接（2 个）")
	click(t, tt, "Terminal")
	menuPick(t, mt, "机房", "连接全部（2 个主机）")
	arrives(t, p, tt, "h03")
	if got := a.Tabs[a.Active].Title; got != "h03" {
		t.Fatal(got)
	}
}

// A tab's reconnect is its own: asked twice it is one, and giving it up, with Esc or its tab, leaves the other
// tab of the host waiting.
func TestReconnectIsTheTabsOwn(t *testing.T) {
	a, p, tt, m := lost(t)
	menuPick(t, tt, "web (2)", "重新连接")
	menuPick(t, tt, "web (3)", "重新连接")
	click(t, tt, "web (2)")
	click(t, tt, "Terminal")
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.KeyEnter)
	if p.reconnected != 2 {
		t.Fatal(p.reconnected)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if got := states(tt); !slices.Equal(p.cancelled, []string{"web1"}) || got[1] != "已断开" || got[3] != "连接中" {
		t.Fatal(p.cancelled, got)
	}
	backFails(p, tt, m["web1"], "late", false) // it was on its way as Esc was pressed
	if tt.HasText("late") {
		t.Fatal("a reconnect given up reported")
	}
	click(t, tt, "关闭标签页 web (3)")
	if !slices.Equal(p.cancelled, []string{"web1", "web2"}) {
		t.Fatal(p.cancelled)
	}
	n := len(a.Tabs)
	late := back(t, p, tt, m["web2"]) // finished as its tab closed
	if len(a.Tabs) != n || !slices.Contains(p.closed, late.ID) {
		t.Fatal(ids(a), p.closed)
	}
	// The unsaved one says it too, and a new tab to a host is not a reconnect of its ended one.
	menuPick(t, tt, "u@quick", "重新连接")
	menuPick(t, tt, "db", "复制会话")
	has(t, tt, "连接中 db")
	if got := states(tt); !slices.Equal(got, []string{"已连接", "已断开", "已退出", "已断开", "连接中"}) {
		t.Fatal(got)
	}
}

// 连接全部 and 全部重新连接 at once are one run: one count, one 全部取消, one message.
func TestConnectAndReconnectTogether(t *testing.T) {
	a, p, tt, mt := manyHosts(t, 4)
	h1, h2 := arrives(t, p, tt, "h01"), arrives(t, p, tt, "h02")
	menuPick(t, mt, "机房", "连接全部（2 个主机）")
	ends(tt, h1, h2)
	click(t, tt, "全部重新连接（2 个）")
	if got := menuOf(t, tt, "h01"); !slices.Contains(got, "全部取消（4 个）") {
		t.Fatalf("%q", got)
	}
	tt.CloseMenu()
	if got := menuOf(t, mt, "机房"); got[0] != "已全部连接" {
		t.Fatalf("%q", got)
	}
	mt.CloseMenu()
	arrives(t, p, tt, "h03")
	back(t, p, tt, h2)
	fails(t, p, tt, "h04", "connection refused", false)
	if tt.HasText("个失败") {
		t.Fatal("told before the end")
	}
	backFails(p, tt, h1, "connection refused", false)
	has(t, tt, "已连接 1 个主机、重新连接 1 个会话，2 个失败：h04、h01")
	if got := tabNames(a); !slices.Equal(got, []string{"h01", "h02", "h03"}) {
		t.Fatal(got)
	}

	// 全部取消 gives up both kinds, and no more.
	ends(tt, a.Tabs[1], a.Tabs[2])
	menuPick(t, tt, "h01", "全部重新连接（3 个）")
	menuPick(t, tt, "h02", "全部取消（3 个）")
	if got := states(tt); len(p.cancelled) != 3 || slices.Contains(got, "连接中") {
		t.Fatal(p.cancelled, got)
	}
	if got := menuOf(t, tt, "h02"); !slices.Contains(got, "全部重新连接（3 个）") {
		t.Fatalf("%q", got)
	}
	tt.CloseMenu()
}

// TestReconnectAllShots renders 全部重新连接 from the loss to its message, light and dark, into $NEXTSHELL_SHOTS.
func TestReconnectAllShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render screenshots")
	}
	p := newPlatform(t)
	a, _ := start(p)
	tt := ui.NewTester(func(c *ui.Context) { c.SetMenuPresentation(ui.PopoverMenus); a.View(c) }, 1280, 800)
	shot := func(name string) { t.Helper(); lightAndDark(t, tt, dir, name) }
	var olds []*appui.Session
	for i, n := range []string{"web-01", "web-01", "web-02", "db-master", "redis", "gateway", "build"} {
		olds = append(olds, session(t, p, tt, fmt.Sprint("s", i), n, saveHost(t, p, model.Connection{ID: "id-" + n, Name: n, Host: n + ".example", User: "root", Monitor: true})))
	}
	click(t, tt, "web-02")
	ends(tt, olds[:6]...)
	shot("1-card")
	tt.RightClick("db-master")
	shot("5-tab-menu")
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	tt.Key(appMod(), ui.KeyB)
	shot("2-banner")
	tt.Key(appMod(), ui.KeyB)
	click(t, tt, "全部重新连接（6 个）")
	back(t, p, tt, olds[0])
	back(t, p, tt, olds[3])
	shot("3-midway")
	tt.RightClick("redis")
	shot("5-tab-menu-midway")
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	back(t, p, tt, olds[2])
	back(t, p, tt, olds[4])
	backFails(p, tt, olds[1], "i/o timeout", false)
	backFails(p, tt, olds[5], "connection refused", false)
	shot("4-summary")
	click(t, tt, "详情")
	shot("4-summary-details")
}
