package appui_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// Reconnecting replaces the session: a live one loses what runs in it, so the tab menu and the palette ask
// first. A session that already ended reconnects at once.
func TestReconnectOfALiveSessionAsksFirst(t *testing.T) {
	a, p, tt := fixture(t)
	s := session(t, p, tt, "x", "live", remoteHost("live"))
	tt.RightClick("live")
	tt.ChooseMenuItem("重新连接")
	has(t, tt, "重新连接 live？", "正在运行的命令会中断", "断开并重新连接")
	if p.reconnected != 0 {
		t.Fatal("reconnected a live session without asking")
	}
	click(t, tt, "取消")
	if p.reconnected != 0 || tt.HasText("断开并重新连接") {
		t.Fatal("cancel reconnected", p.reconnected)
	}
	// The palette's action asks the same.
	tt.Key(appMod(), ui.KeyK)
	tt.Type("重新连接")
	tt.Key(0, ui.KeyEnter)
	has(t, tt, "重新连接 live？")
	click(t, tt, "断开并重新连接")
	if p.reconnected != 1 {
		t.Fatal("confirmed reconnect", p.reconnected)
	}
	// Once the session has ended there is nothing to lose.
	s.Terminal.Close()
	<-s.Terminal.Done()
	tt.Frame()
	tt.RightClick("live")
	tt.ChooseMenuItem("重新连接")
	if p.reconnected != 2 || tt.HasText("断开并重新连接") {
		t.Fatal("an ended session asked", p.reconnected)
	}
	_ = a
}

// A local shell is asked about too; 不再询问 on closing connected tabs covers SSH tabs only.
func TestReconnectConfirmLocalAndPreference(t *testing.T) {
	p := newPlatform(t)
	prefs := p.Preferences()
	prefs.NoTabConfirm = true
	if e := p.SavePreferences(prefs); e != nil {
		t.Fatal(e)
	}
	_, tt := start(p)
	session(t, p, tt, "ssh", "web", remoteHost("web"))
	session(t, p, tt, "sh", "zsh", model.Connection{})
	tt.RightClick("web")
	tt.ChooseMenuItem("重新连接")
	if p.reconnected != 1 {
		t.Fatal("the preference not to ask was ignored", p.reconnected)
	}
	tt.RightClick("zsh")
	tt.ChooseMenuItem("重新连接")
	has(t, tt, "重新打开 zsh？", "将结束终端内正在运行的程序")
	if p.reconnected != 1 {
		t.Fatal("a local shell was replaced unasked")
	}
	click(t, tt, "结束并重新打开")
	if p.reconnected != 2 {
		t.Fatal(p.reconnected)
	}
}

// Closing tabs with unsaved files asks with 取消 as the default: Enter keeps the edits; with nothing at
// stake Enter still confirms.
func TestUnsavedCloseDefaultsToCancel(t *testing.T) {
	a, p, tt, _, _ := editorFixture(t)
	open(p, tt, "one", "/etc/app.conf", "a=1\n")
	tt.Type("x")
	click(t, tt, "关闭标签页 one")
	has(t, tt, "以下文件有未保存的修改", "不保存并关闭")
	tt.Key(0, ui.KeyEnter)
	if len(a.Tabs) != 1 || a.DirtyDocumentCount() != 1 || tt.HasText("不保存并关闭") {
		t.Fatal("Enter discarded the edits", len(a.Tabs), a.DirtyDocumentCount())
	}
	click(t, tt, "关闭标签页 one")
	click(t, tt, "不保存并关闭")
	if len(a.Tabs) != 0 {
		t.Fatal("the button no longer closes", len(a.Tabs))
	}
	// No unsaved file: Enter on the default 断开并关闭 closes.
	session(t, p.fakePlatform, tt, "two", "two", remoteHost("two"))
	click(t, tt, "关闭标签页 two")
	tt.Key(0, ui.KeyEnter)
	if len(a.Tabs) != 0 {
		t.Fatal("Enter no longer confirms a plain close", len(a.Tabs))
	}
}

// The command bar names its target and keeps a line for each tab: a command typed for one server is never
// sent to the next tab's, and it is still there when the tab comes back.
func TestCommandBarKeepsALinePerSessionAndNamesItsTarget(t *testing.T) {
	a, p, tt := fixture(t)
	session(t, p, tt, "A", "prod-web-01", remoteHost("a"))
	session(t, p, tt, "B", "db-master", remoteHost("b"))
	has(t, tt, "→ db-master")
	click(t, tt, "命令输入")
	tt.Type("systemctl restart nginx")
	click(t, tt, "prod-web-01")
	has(t, tt, "→ prod-web-01")
	if tt.HasText("→ db-master") {
		t.Fatal("the bar still names the previous tab")
	}
	inputIs(t, tt, "")
	click(t, tt, "命令输入")
	tt.Type("uptime")
	click(t, tt, "db-master")
	inputIs(t, tt, "systemctl restart nginx")
	click(t, tt, "命令输入")
	tt.Key(0, ui.KeyEnter)
	if len(p.sent) != 1 || p.sent[0] != "systemctl restart nginx" {
		t.Fatal("sent", p.sent)
	}
	inputIs(t, tt, "")
	click(t, tt, "prod-web-01")
	inputIs(t, tt, "uptime")
	// A reconnect keeps the line with its tab; closing the tab drops it.
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "A2", Replaces: "A", Terminal: newTerminal(t, "$ "), Connection: remoteHost("a")}})
	tt.Frame()
	inputIs(t, tt, "uptime")
	click(t, tt, "db-master")
	click(t, tt, "关闭标签页 prod-web-01")
	click(t, tt, "断开并关闭")
	session(t, p, tt, "C", "cache-01", remoteHost("c"))
	inputIs(t, tt, "")
	if len(a.Tabs) != 2 {
		t.Fatal(len(a.Tabs))
	}
}

// A multi-line snippet cannot go into the bar: clicking it says where to send it, and what was typed stays.
func TestMultiLineSnippetClickSaysWhereToSend(t *testing.T) {
	p := newPlatform(t)
	if e := p.SaveCommand(model.Command{ID: p.NewID(), Name: "部署", Group: "默认", Text: "cd /srv\n./deploy.sh"}); e != nil {
		t.Fatal(e)
	}
	_, tt := start(p)
	session(t, p, tt, "A", "prod", remoteHost("a"))
	click(t, tt, "命令输入")
	tt.Type("ls")
	click(t, tt, "命令库")
	click(t, tt, "片段 部署")
	tt.Frame()
	has(t, tt, "多行片段请点 ▶ 发送")
	inputIs(t, tt, "ls")
}

// A session that has ended shows it in the bar: Return reconnects instead of sending; a shortcut moves the
// keyboard into the bar and Esc gives it back to the terminal.
func TestCommandBarOnAnEndedSessionAndKeyboardHandOff(t *testing.T) {
	_, p, tt := fixture(t)
	s := session(t, p, tt, "x", "gone", remoteHost("gone"))
	tt.Key(appMod(), ui.KeyL)
	tt.Type("hi")
	inputIs(t, tt, "hi")
	tt.Key(0, ui.KeyEscape)
	tt.Type("there")
	inputIs(t, tt, "hi") // the terminal has the keys again
	s.Terminal.Close()
	<-s.Terminal.Done()
	tt.Frame()
	if got := barPlaceholder(tt); got != "连接已断开，回车重新连接" {
		t.Fatal("placeholder", got)
	}
	if e := tt.Click("发送"); e == nil && len(p.sent) != 0 {
		t.Fatal("sent to an ended session", p.sent)
	}
	click(t, tt, "命令输入")
	tt.Key(0, ui.KeyEnter)
	if p.reconnected != 1 || len(p.sent) != 0 {
		t.Fatal("Return on an ended session", p.reconnected, p.sent)
	}
	inputIs(t, tt, "hi") // the line waits for the new session
}

func barPlaceholder(tt *ui.Tester) string {
	for _, v := range tt.AccessAll() {
		if v.Name == "命令输入" && v.Role == ui.RoleTextField {
			return v.Placeholder
		}
	}
	return ""
}

// An agent request that waits for approval shows a toast with a way to the activity column; nothing
// moves while it shows: no raise, no tab switch.
func TestPendingAgentRequestToastDoesNotTakeTheFocus(t *testing.T) {
	a, p, tt, raised, _ := agentFixture(t)
	p.events = append(p.events, appui.Event{Agent: &appui.AgentNotice{Tool: "exec"}})
	tt.Frame()
	raisedBefore := len(*raised)
	if tt.HasText("Agent 请求等待批准") {
		t.Fatal("a call that needs no approval said so")
	}
	p.events = append(p.events, appui.Event{Agent: &appui.AgentNotice{Tool: "exec", Pending: true}})
	tt.Frame()
	has(t, tt, "Agent 请求等待批准", "去批准", "展开活动栏")
	if len(*raised) != raisedBefore || a.Active != 0 {
		t.Fatal("the toast took the window or the tab", *raised, a.Active)
	}
	click(t, tt, "去批准")
	if tt.HasText("展开活动栏") || len(*raised) != raisedBefore || a.Active != 0 {
		t.Fatal("去批准 should open the activity column and nothing else", tt.Texts())
	}
}

// The toast says what the agent asks and where; 去批准 shows the card even when the agent section was folded.
func TestPendingAgentToastNamesTheRequest(t *testing.T) {
	sp := &servicesPlatform{fakePlatform: newPlatform(t)}
	a := appui.New(sp)
	tt := ui.NewTester(a.View, 1280, 800)
	session(t, sp.fakePlatform, tt, "one", "user-tab", remoteHost("one"))
	now := time.Now()
	click(t, tt, "展开活动栏")
	has(t, tt, "MCP 服务未开启")
	click(t, tt, "Agent 活动") // folded
	tt.Advance(time.Second)
	tt.Frame()
	if tt.HasText("MCP 服务未开启") {
		t.Fatal("the agent section did not fold")
	}
	click(t, tt, "收起活动栏")
	sp.agent.Pending = []agent.Pending{
		{ID: "old", Client: "claude", Tool: "exec", TargetName: "db-master", Summary: "df -h", CreatedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute)},
		{ID: "new", Client: "claude", Tool: "exec", TargetName: "prod-web-01", Summary: "systemctl restart nginx", CreatedAt: now, ExpiresAt: now.Add(time.Minute)},
	}
	sp.events = append(sp.events, appui.Event{Agent: &appui.AgentNotice{Tool: "exec", Pending: true}})
	tt.Frame()
	has(t, tt, "2 个 Agent 请求等待批准", "prod-web-01 · systemctl restart nginx")
	click(t, tt, "去批准")
	has(t, tt, "批准", "df -h", "claude · 执行命令")
	sp.agent.Pending = sp.agent.Pending[1:]
	sp.events = append(sp.events, appui.Event{Agent: &appui.AgentNotice{Tool: "exec", Pending: true}})
	tt.Frame()
	has(t, tt, "Agent 请求等待批准", "prod-web-01 · systemctl restart nginx")
	// A script is one line in the toast.
	sp.agent.Pending = []agent.Pending{{ID: "multi", Client: "claude", Tool: "exec", TargetName: "prod-web-01", Summary: "cd /srv\n  make deploy", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	sp.events = append(sp.events, appui.Event{Agent: &appui.AgentNotice{Tool: "exec", Pending: true}})
	tt.Frame()
	has(t, tt, "prod-web-01 · cd /srv make deploy")
}

// The 「+」 menu heads its lists of hosts, the headings no choice: 最近连接 holds only hosts connected to,
// 收藏 the other favorites, and with neither, 主机 the first hosts.
func TestPlusMenuHeadsTheRecentHosts(t *testing.T) {
	p := newPlatform(t)
	web := saveHost(t, p, model.Connection{Name: "prod-web", Host: "10.0.0.1", User: "root"})
	saveHost(t, p, model.Connection{Name: "db", Host: "10.0.0.2", User: "root"})
	_, tt := start(p)
	session(t, p, tt, "A", "tab-A", remoteHost("A"))
	click(t, tt, "新建标签页")
	menu := tt.Menu()
	if !contains(menu, "主机") || !contains(menu, "prod-web") || contains(menu, "最近连接") || contains(menu, "收藏") {
		t.Fatal("never connected, no favorites", menu)
	}
	if e := tt.ChooseMenuItem("主机"); e == nil && len(p.connects) != 0 {
		t.Fatal("the heading connected", p.connects)
	}
	tt.Key(0, ui.KeyEscape)

	if e := p.SaveUIState("recent", web.ID); e != nil {
		t.Fatal(e)
	}
	fav := saveHost(t, p, model.Connection{Name: "bastion", Host: "10.0.0.3", User: "root", Favorite: true})
	_, tt = start(p)
	session(t, p, tt, "B", "tab-B", remoteHost("B"))
	click(t, tt, "新建标签页")
	menu = tt.Menu()
	recent, favs := slices.Index(menu, "最近连接"), slices.Index(menu, "收藏")
	if recent < 0 || favs < 0 || slices.Index(menu, "prod-web") != recent+1 || slices.Index(menu, fav.Name) != favs+1 || contains(menu, "db") || contains(menu, "主机") {
		t.Fatal("recent and favorites", menu)
	}
	if e := tt.ChooseMenuItem("最近连接"); e == nil && len(p.connects) != 0 {
		t.Fatal("the heading connected", p.connects)
	}
}

// homeHeading reports s as a heading of the home page: the title bar's button 主机 is not one.
func homeHeading(tt *ui.Tester, s string) bool {
	_, ok := tt.AccessByRole(ui.RoleText, s)
	return ok
}

// exactText reports an element whose whole text is s (HasText finds s inside a longer one).
func exactText(tt *ui.Tester, s string) bool {
	for _, v := range tt.Texts() {
		if v == s {
			return true
		}
	}
	return false
}

// The home page says 最近连接 only of hosts connected to, as the 「+」 menu does; the other favorites
// are under a heading of their own, and other hosts show only while there are neither.
func TestHomeHeadsRecentOnlyHostsConnectedTo(t *testing.T) {
	p := newPlatform(t)
	web := saveHost(t, p, model.Connection{Name: "prod-web", Host: "10.0.0.1", User: "root"})
	db := saveHost(t, p, model.Connection{Name: "db", Host: "10.0.0.2", User: "root"})
	for _, v := range []struct {
		recent    string
		favorite  bool // db is one
		want, not []string
	}{
		{"", false, []string{"主机", "prod-web", "db"}, []string{"最近连接", "收藏"}},
		{"", true, []string{"收藏", "db"}, []string{"最近连接", "主机", "prod-web"}},
		{web.ID, false, []string{"最近连接", "prod-web"}, []string{"收藏", "主机", "db"}},
		{web.ID, true, []string{"最近连接", "收藏", "prod-web", "db"}, []string{"主机"}},
		{web.ID + "\n" + db.ID, true, []string{"最近连接", "prod-web", "db"}, []string{"收藏", "主机"}},
	} {
		db.Favorite = v.favorite
		saveHost(t, p, db)
		if e := p.SaveUIState("recent", v.recent); e != nil {
			t.Fatal(e)
		}
		_, tt := start(p)
		shown := func(s string) bool { return homeHeading(tt, s) || s != "主机" && exactText(tt, s) }
		for _, s := range v.want {
			if !shown(s) {
				t.Fatalf("recent %q: no %s in %q", v.recent, s, tt.Texts())
			}
		}
		for _, s := range v.not {
			if shown(s) {
				t.Fatalf("recent %q: %s in %q", v.recent, s, tt.Texts())
			}
		}
	}
}
