package appui_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// spacesFixture is an admin signed in to a panel with a shared space 运维, with in 本机 the folder 生产
// holding web-1 and web-2, the first with a key, and bastion at the top. It returns the spaces' IDs.
func spacesFixture(t *testing.T) (a *appui.App, p *fakePlatform, tt, mt *ui.Tester, personal, shared string) {
	t.Helper()
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	srv := httptest.NewServer(ref)
	t.Cleanup(srv.Close)
	ctx := context.Background()
	admin, _ := syncapi.New(srv.URL, "", syncapi.Options{})
	if _, e := admin.Login(ctx, syncapi.DeviceLogin{User: "alice", Password: "alice-pw"}); e != nil {
		t.Fatal(e)
	}
	if _, e := admin.CreateSpace(ctx, "运维"); e != nil {
		t.Fatal(e)
	}
	p = newPlatform(t)
	f := model.Folder{ID: p.NewID(), Name: "生产"}
	if e := p.SaveFolder(f); e != nil {
		t.Fatal(e)
	}
	k, e := p.GenerateKey("k", "ed25519", "")
	if e != nil {
		t.Fatal(e)
	}
	saveHost(t, p, model.Connection{Name: "web-1", Host: "10.0.0.1", User: "root", FolderID: f.ID, Auth: "key", KeyID: k.ID})
	saveHost(t, p, model.Connection{Name: "web-2", Host: "10.0.0.2", User: "root", FolderID: f.ID})
	saveHost(t, p, model.Connection{Name: "bastion", Host: "1.2.3.4", User: "ops"})
	p.SyncSignIn(srv.URL, "", "alice", "alice-pw", "")
	for deadline := time.Now().Add(5 * time.Second); len(p.SyncOverview().Spaces) < 2 || p.SyncOverview().State != "idle"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not signed in", p.SyncOverview())
		}
	}
	for _, sp := range p.SyncOverview().Spaces {
		if sp.Personal {
			personal = sp.ID
		} else {
			shared = sp.ID
		}
	}
	a, tt = start(p)
	return a, p, tt, ui.NewTester(a.ManagerView, 1100, 700), personal, shared
}

func scopeOf(t *testing.T, p *fakePlatform, name string) string {
	t.Helper()
	c := stored(t, p, name)
	return c.ScopeID()
}

// Hosts and folders drag between 本机 and the spaces. Others losing or gaining them is asked about first; a
// few into the personal space just go, and the message names them.
func TestDragMovesBetweenSpaces(t *testing.T) {
	_, p, _, mt, personal, shared := spacesFixture(t)
	click(t, mt, "本机")
	was := stored(t, p, "bastion").ID
	drag(t, mt, "bastion", "个人空间")
	if c := stored(t, p, "bastion"); c.ScopeID() != personal || c.ID == was {
		t.Fatalf("%+v", c)
	}
	has(t, mt, "已移动主机「bastion」到「个人空间」")
	if mt.HasText("撤销") {
		t.Fatal("a move to another place offers an undo")
	}

	drag(t, mt, "生产", "运维")
	if scopeOf(t, p, "web-1") != model.LocalScope {
		t.Fatal("moved into a shared space unasked")
	}
	has(t, mt, "文件夹「生产」（2 个主机）", "能看到「运维」的人都会得到这些主机")
	click(t, mt, "取消")
	if scopeOf(t, p, "web-1") != model.LocalScope {
		t.Fatal("moved though cancelled")
	}
	drag(t, mt, "生产", "运维")
	click(t, mt, "移动")
	web := stored(t, p, "web-1")
	if web.ScopeID() != shared || scopeOf(t, p, "web-2") != shared {
		t.Fatal("not moved")
	}
	s, _ := p.Snapshot()
	if len(s.Folders) != 1 || s.Folders[0].ScopeID() != shared || web.FolderID != s.Folders[0].ID || len(s.Keys) != 1 || web.KeyID != s.Keys[0].ID {
		t.Fatalf("%+v %+v", s.Folders, s.Keys)
	}

	click(t, mt, "个人空间")
	drag(t, mt, "bastion", "本机")
	if scopeOf(t, p, "bastion") != personal {
		t.Fatal("left the space unasked")
	}
	has(t, mt, "从你的其他设备上消失")
	click(t, mt, "移动")
	if scopeOf(t, p, "bastion") != model.LocalScope {
		t.Fatal("did not leave the space")
	}

	// Rows of two places do not go together.
	click(t, mt, "全部主机")
	click(t, mt, "bastion")
	mt.ClickWith(ui.Cmd, "web-1")
	drag(t, mt, "bastion", "个人空间")
	has(t, mt, "请分开移动")
	if scopeOf(t, p, "bastion") != model.LocalScope || scopeOf(t, p, "web-1") != shared {
		t.Fatal("moved rows of two places")
	}
}

// The menus and the choice bar offer the other places, with their folders.
func TestMenusMoveBetweenSpaces(t *testing.T) {
	_, p, _, mt, personal, _ := spacesFixture(t)
	if e := p.SaveFolder(model.Folder{ID: p.NewID(), Name: "云", Meta: model.Meta{Scope: personal}}); e != nil {
		t.Fatal(e)
	}
	a, _ := start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "本机")
	menu := func(name string, path ...string) {
		t.Helper()
		mt.RightClick(name)
		if e := mt.ChooseMenuItem(path...); e != nil {
			t.Fatal(path, e)
		}
		mt.Frame()
	}
	menu("bastion", "移动到", "个人空间", "云")
	s, _ := p.Snapshot()
	i := slices.IndexFunc(s.Folders, func(f model.Folder) bool { return f.Name == "云" })
	if c := stored(t, p, "bastion"); c.ScopeID() != personal || c.FolderID != s.Folders[i].ID {
		t.Fatalf("%+v", c)
	}
	menu("生产", "移动到", "个人空间", "顶层")
	if scopeOf(t, p, "web-1") != personal {
		t.Fatal("the folder did not move")
	}
	click(t, mt, "个人空间")
	menu("web-1", "移动到", "本机")
	click(t, mt, "移动")
	if c := stored(t, p, "web-1"); c.ScopeID() != model.LocalScope || c.FolderID != "" {
		t.Fatalf("%+v", c)
	}
	click(t, mt, "web-2")
	click(t, mt, "移动到…")
	if e := mt.ChooseMenuItem("运维"); e != nil {
		t.Fatal(e)
	}
	has(t, mt, "从你的其他设备上消失", "能看到「运维」的人都会得到")
}

// The banner above 本机 moves it all, or goes for good; the empty personal space offers the same.
func TestBannerAndEmptySpaces(t *testing.T) {
	_, p, _, mt, personal, _ := spacesFixture(t)
	if mt.HasText("不会同步") {
		t.Fatal("the banner shows away from 本机")
	}
	click(t, mt, "运维")
	has(t, mt, "这个空间还没有主机")
	click(t, mt, "个人空间")
	has(t, mt, "个人空间还是空的", "移入本机的 3 个主机…", "拖到左侧的「个人空间」")
	click(t, mt, "本机")
	has(t, mt, "这 3 个主机只在这台设备上，不会同步")
	click(t, mt, "不再提示")
	if mt.HasText("不会同步") {
		t.Fatal("still there")
	}
	a, _ := start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "本机")
	if mt.HasText("不会同步") {
		t.Fatal("back after a restart")
	}
	p.SaveUIState("localBanner", "")
	a, _ = start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "本机")
	click(t, mt, "全部移到个人空间…")
	has(t, mt, "3 个主机和 1 个文件夹", "服务器能读取这些数据")
	if scopeOf(t, p, "web-1") != model.LocalScope {
		t.Fatal("moved unasked")
	}
	click(t, mt, "全部移动")
	for _, name := range []string{"web-1", "web-2", "bastion"} {
		if scopeOf(t, p, name) != personal {
			t.Fatal(name, "did not move")
		}
	}
	mt.Advance(10 * time.Second)
	if mt.HasText("不会同步") {
		t.Fatal("the banner stays with nothing to move")
	}
	click(t, mt, "个人空间")
	wantRows(t, mt, "生产", "web-1", "web-2", "bastion")

	// Nothing to move in: no button.
	p2, _ := p.Snapshot()
	for _, c := range p2.Connections {
		p.Delete("connection", c.ID)
	}
	p.DeleteFolders([]string{p2.Folders[0].ID})
	a, _ = start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "个人空间")
	has(t, mt, "个人空间还是空的")
	if mt.HasText("移入本机的") {
		t.Fatal("offers to move nothing")
	}
}

// What remembers hosts by ID follows a move: recent hosts, the tabs to restore, an open session's dot, the
// open form, and which folders are open.
func TestWhatRemembersAHostFollowsItsMove(t *testing.T) {
	a, p, tt, mt, personal, _ := spacesFixture(t)
	web := stored(t, p, "web-1")
	s := session(t, p, tt, "one", "web-1", web)
	click(t, mt, "web-1")
	click(t, mt, "连接") // makes it recent
	click(t, mt, "编辑…")
	click(t, mt, "名称")
	mt.Type("x")
	drag(t, mt, "生产", "个人空间")
	now := stored(t, p, "web-1")
	if now.ScopeID() != personal || now.ID == web.ID {
		t.Fatalf("%+v", now)
	}
	if s.Connection.ID != now.ID || s.Connection.KeyID != now.KeyID {
		t.Fatalf("the session has %+v", s.Connection)
	}
	if got := strings.Split(p.UIState("recent"), "\n")[0]; got != now.ID {
		t.Fatal("recent", got)
	}
	a.SaveOpenTabs()
	if got := p.UIState("tabs"); got != now.ID {
		t.Fatal("tabs", got)
	}
	click(t, mt, "保存主机")
	got, _ := p.Snapshot()
	saved := 0
	for _, c := range got.Connections {
		if c.ID == now.ID && c.Name != "web-1" && c.ScopeID() == personal && c.FolderID == now.FolderID {
			saved++
		}
	}
	if saved != 1 || len(got.Connections) != 3 {
		t.Fatalf("the form saved %+v", got.Connections)
	}
	for _, f := range got.Folders {
		if !strings.Contains(p.UIState("treeFolds"), f.ID) && p.UIState("treeFolds") != "" {
			t.Fatal("folds", p.UIState("treeFolds"))
		}
	}
}

// At the bottom of the manager a click syncs; where that cannot help it opens the settings.
func TestManagerSyncButton(t *testing.T) {
	p := &servicesPlatform{fakePlatform: newPlatform(t)}
	p.sync = appui.SyncOverview{SignedIn: true, State: "idle", LastSync: "17:58:12"}
	a := appui.New(p)
	a.ShowSettings = func() { p.settingsShown++ }
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "已同步")
	if p.connects != 1 || p.settingsShown != 0 {
		t.Fatal(p.connects, p.settingsShown)
	}
	has(t, mt, "同步中")
	tip := func(label string, parts ...string) {
		t.Helper()
		info, _ := mt.Access(label)
		for _, part := range parts {
			if !strings.Contains(info.Description, part) {
				t.Fatalf("%s: tooltip %q lacks %q", label, info.Description, part)
			}
		}
	}
	tip("同步中", "点击立即同步", "上次同步 17:58:12")
	for _, state := range []string{"error", "signed_out"} {
		p.sync.State, p.sync.Error = state, "连不上服务器"
		p.events = append(p.events, appui.Event{Synced: true})
		ui.NewTester(a.View, 1280, 800).Frame()
		mt.Frame()
		shown := p.settingsShown
		label := map[string]string{"error": "同步出错", "signed_out": "需重新登录"}[state]
		tip(label, "点击打开云同步设置", "连不上服务器")
		click(t, mt, label)
		if p.connects != 1 || p.settingsShown != shown+1 {
			t.Fatal(state, p.connects, p.settingsShown)
		}
	}
}

// snippetIn is the scope of the snippet called name.
func snippetIn(t *testing.T, p *fakePlatform, name string) string {
	t.Helper()
	s, e := p.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range s.Commands {
		if c.Name == name {
			return c.ScopeID()
		}
	}
	t.Fatal("no snippet", name)
	return ""
}

// A snippet's menu moves it between 本机 and the spaces, and asks as hosts do: when others lose or gain it.
func TestSnippetMenuMovesBetweenSpaces(t *testing.T) {
	_, p, _, _, personal, shared := spacesFixture(t)
	if e := p.SaveCommand(model.Command{ID: p.NewID(), Name: "重启", Group: "Web", Text: "reboot"}); e != nil {
		t.Fatal(e)
	}
	_, tt := start(p)
	tt.SetSize(1280, 1100) // the row in view
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	move := func(to string) {
		t.Helper()
		if e := tt.RightClick("片段 重启"); e != nil {
			t.Fatal(e)
		}
		if e := tt.ChooseMenuItem("移动到", to); e != nil {
			t.Fatal(to, e)
		}
		tt.Frame()
	}
	move("本机") // where it is
	move("个人空间")
	if snippetIn(t, p, "重启") != personal {
		t.Fatal("did not move")
	}
	has(t, tt, "已移动片段「重启」到「个人空间」")
	move("运维")
	has(t, tt, "移到「运维」？", "它会从你的其他设备上消失", "能看到「运维」的人都会得到这个片段")
	click(t, tt, "取消")
	if snippetIn(t, p, "重启") != personal {
		t.Fatal("moved though cancelled")
	}
	move("运维")
	click(t, tt, "移动")
	if snippetIn(t, p, "重启") != shared {
		t.Fatal("did not move into the shared space")
	}
	move("本机")
	has(t, tt, "能看到「运维」的人都会失去它")
	click(t, tt, "移动")
	if snippetIn(t, p, "重启") != model.LocalScope {
		t.Fatal("did not come back")
	}
}

// snippetReadOnly has the snippets in a shared space a member only reads.
type snippetReadOnly struct{ *fakePlatform }

func (p snippetReadOnly) Snapshot() (appui.Snapshot, error) {
	s, e := p.fakePlatform.Snapshot()
	s.Spaces = []storage.SyncSpace{{ID: "me", Personal: true, Writable: true}, {ID: "ops", Name: "运维"}}
	for i := range s.Commands {
		if s.Commands[i].Name == "重启" {
			s.Commands[i].Scope = "ops"
		}
	}
	return s, e
}

// A snippet of a read-only space does not move out, and its copy is saved in 本机. Signed out there is
// nowhere to move one to.
func TestReadOnlySnippetStaysAndCopiesToThisDevice(t *testing.T) {
	p := newPlatform(t)
	if e := p.SaveCommand(model.Command{ID: p.NewID(), Name: "重启", Group: "Web", Text: "reboot"}); e != nil {
		t.Fatal(e)
	}
	for _, on := range []appui.Platform{p, snippetReadOnly{p}} {
		tt := ui.NewTester(appui.New(on).View, 1280, 1100)
		session(t, p, tt, "one", "one", remoteHost("one"))
		tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
		if e := tt.RightClick("片段 重启"); e != nil {
			t.Fatal(e, tt.Texts())
		}
		if tt.ChooseMenuItem("移动到", "本机") == nil {
			t.Fatalf("%T offers to move it", on)
		}
		if _, ro := on.(snippetReadOnly); !ro {
			continue
		}
		if e := tt.RightClick("片段 重启"); e != nil {
			t.Fatal(e)
		}
		if e := tt.ChooseMenuItem("另存为副本…"); e != nil {
			t.Fatal(e)
		}
		tt.Frame()
		click(t, tt, "保存片段")
		if snippetIn(t, p, "重启 副本") != model.LocalScope {
			t.Fatal("the copy is not in 本机")
		}
	}
}

// TestSnippetMoveShots renders the question before a snippet goes to a shared space.
func TestSnippetMoveShots(t *testing.T) {
	shot := shooter(t)
	_, p, _, _, _, _ := spacesFixture(t)
	if e := p.SaveCommand(model.Command{ID: p.NewID(), Name: "重启 nginx", Group: "Web", Text: "sudo systemctl restart nginx"}); e != nil {
		t.Fatal(e)
	}
	_, tt := start(p)
	tt.SetTitleBar(ui.TitleBar{Height: 44, Left: 72})
	tt.SetSize(1280, 1100)
	session(t, p, tt, "one", "one", remoteHost("one"))
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	if e := tt.RightClick("片段 重启 nginx"); e != nil {
		t.Fatal(e)
	}
	if e := tt.ChooseMenuItem("移动到", "运维"); e != nil {
		t.Fatal(e)
	}
	tt.Frame()
	shot(tt, "snippet-move-shared")
}
