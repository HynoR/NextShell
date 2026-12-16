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

const noHostFound = "没有匹配的主机"

func homeHosts(t *testing.T, p *fakePlatform, n int) (out []model.Connection) {
	t.Helper()
	for i := range n {
		out = append(out, saveHost(t, p, model.Connection{Name: fmt.Sprintf("host-%02d", i), Host: fmt.Sprintf("10.0.0.%d", i+1), User: "u"}))
	}
	return out
}

// The title bar's field is the page's only input: typing works at once, whatever was clicked before.
func TestHomeTypingAlwaysReachesTheSearch(t *testing.T) {
	for name, do := range map[string]func(*ui.Tester){
		"start":            func(tt *ui.Tester) {},
		"blank list":       func(tt *ui.Tester) { tt.ClickAt(600, 700) },
		"blank strip":      func(tt *ui.Tester) { tt.ClickAt(60, 70) },
		"blank title bar":  func(tt *ui.Tester) { tt.ClickAt(200, 20) },
		"a way in":         func(tt *ui.Tester) { click(t, tt, "密钥") },
		"palette, Esc":     func(tt *ui.Tester) { tt.Key(appMod(), ui.KeyK); tt.Frame(); tt.Key(0, ui.KeyEscape) },
		"palette, outside": func(tt *ui.Tester) { tt.Key(appMod(), ui.KeyK); tt.Frame(); tt.ClickAt(1000, 700) },
		"activity column":  func(tt *ui.Tester) { click(t, tt, "展开活动栏") },
		"activity folded": func(tt *ui.Tester) {
			click(t, tt, "展开活动栏")
			tt.Frame()
			click(t, tt, "收起活动栏")
		},
		"search icon":           func(tt *ui.Tester) { r, _ := tt.Find("快速连接"); tt.ClickAt(r.X-12, r.Y+r.H/2) },
		"search's edge":         func(tt *ui.Tester) { r, _ := tt.Find("快速连接"); tt.ClickAt(r.X+20, r.Y-4) },
		"shortcut badge":        func(tt *ui.Tester) { r, _ := tt.Find("快速连接"); tt.ClickAt(r.X+r.W+16, r.Y+r.H/2) },
		"title bar gap":         func(tt *ui.Tester) { tt.ClickAt(3, 20) },
		"folded activity strip": func(tt *ui.Tester) { tt.ClickAt(1262, 700) },
		"cancelled connection": func(tt *ui.Tester) {
			tt.Type("host-03")
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			tt.Key(0, ui.KeyEscape)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t)
			if e := p.SaveFolder(model.Folder{ID: "f", Name: "生产"}); e != nil {
				t.Fatal(e)
			}
			for _, cc := range homeHosts(t, p, 12)[:3] {
				cc.FolderID = "f"
				saveHost(t, p, cc)
			}
			_, tt := start(p)
			do(tt)
			tt.Frame()
			tt.Frame()
			tt.Type("zzz")
			tt.Frame()
			if !tt.HasText(noHostFound) {
				t.Fatal("typing did not reach the search", tt.Texts())
			}
		})
	}
}

// What had the keyboard is gone: the search has it again, once no dialog is left.
func TestHomeSearchHasTheKeyboardAfterDialogs(t *testing.T) {
	cancel := func(tt *ui.Tester) { tt.Frame(); tt.Key(0, ui.KeyEscape) }
	password := func(done chan struct{}) appui.Event {
		return appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "u@10.0.0.1:22", Questions: []string{"密码"}, Answers: make(chan []string, 1), Done: done}}
	}
	for name, v := range map[string]struct {
		do   func(a *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection)
		want bool
	}{
		"refused login": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection) {
			click(t, tt, cc.Name)
			tt.Frame()
			p.events = append(p.events, appui.Event{Failed: cc.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password]"})
			cancel(tt)
		}, true},
		"password declined": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			p.events = append(p.events, password(make(chan struct{})))
			cancel(tt)
		}, true},
		"link": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			p.events = append(p.events, appui.Event{Link: "https://example.com"})
			cancel(tt)
		}, true},
		"agent's tab closed": {func(a *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection) {
			p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "bg", Title: "bg", Terminal: newTerminal(t, "$ "), Connection: cc, ByAgent: true}})
			tt.Frame()
			has(t, tt, "+ 新建主机", "关闭标签页 bg")
			click(t, tt, "关闭标签页 bg")
			tt.Frame()
			if tt.HasText("断开并关闭") {
				click(t, tt, "断开并关闭")
			}
		}, true},
		// The server gave up while the password was being typed: its rest must not show in the search.
		"password withdrawn": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			done := make(chan struct{})
			p.events = append(p.events, password(done))
			tt.Frame()
			tt.Type("hun")
			close(done)
		}, false},
		"password withdrawn as the connection fails": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection) {
			click(t, tt, cc.Name)
			done := make(chan struct{})
			p.events = append(p.events, password(done))
			tt.Frame()
			tt.Type("hun")
			close(done)
			p.events = append(p.events, appui.Event{Failed: cc.ID, Message: "连接超时"})
		}, false},
		"host key prompt withdrawn": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			done := make(chan struct{})
			p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptHostKey, Host: "h", Fingerprint: "f", Answers: make(chan []string, 1), Done: done}})
			tt.Frame()
			close(done)
		}, true},
		"password withdrawn, another dialog closed": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			done := make(chan struct{})
			p.events = append(p.events, password(done))
			tt.Frame()
			close(done)
			tt.Frame()
			p.events = append(p.events, appui.Event{Link: "https://example.com"})
			cancel(tt)
		}, true},
		"password withdrawn, then a click": {func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection) {
			done := make(chan struct{})
			p.events = append(p.events, password(done))
			tt.Frame()
			close(done)
			tt.Frame()
			tt.ClickAt(600, 700)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t)
			cc := homeHosts(t, p, 3)[0]
			a, tt := start(p)
			v.do(a, p, tt, cc)
			for range 3 {
				tt.Frame()
			}
			tt.Type("zzz")
			tt.Frame()
			if got := tt.HasText(noHostFound); got != v.want {
				t.Fatalf("typing reached the search: %v, want %v: %q", got, v.want, tt.Texts())
			}
		})
	}
}

// What was typed for one host is never sent to the next one that asks.
func TestWithdrawnPasswordStaysWithItsHost(t *testing.T) {
	p := newPlatform(t)
	_, tt := start(p)
	gone, b := make(chan struct{}), make(chan []string, 1)
	p.events = append(p.events,
		appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "root@a:22", Questions: []string{"密码"}, Answers: make(chan []string, 1), Done: gone}},
		appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "root@b:22", Questions: []string{"密码"}, Answers: b, Done: make(chan struct{})}})
	tt.Frame()
	has(t, tt, "root@a:22")
	tt.Type("hunter")
	close(gone)
	tt.Frame()
	tt.Frame()
	has(t, tt, "root@b:22")
	tt.Type("b")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := <-b; !slices.Equal(got, []string{"b"}) {
		t.Fatalf("host b was sent %q", got)
	}
}

// Tab reaches what lies over the page, such as a toast's button, and the search leaves it the keyboard.
func TestHomeSearchLetsTabReachAToast(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 3)
	_, tt := start(p)
	p.events = append(p.events, appui.Event{Failed: "x", Message: "连接被拒绝"})
	tt.Frame()
	has(t, tt, "详情")
	for range 30 {
		tt.Key(0, ui.KeyTab)
		tt.Frame()
		tt.Frame()
		for _, e := range tt.AccessAll() {
			if e.Focused && e.Name == "详情" {
				return
			}
		}
	}
	t.Fatal("Tab never reaches 详情")
}

// A route trace stays open over the page when its session closes: its buttons keep the keyboard they are given.
func TestHomeSearchLeavesTheRouteTraceTheKeyboard(t *testing.T) {
	p := newPlatform(t)
	cc := homeHosts(t, p, 3)[0]
	a, tt := start(p)
	session(t, p, tt, "s", "one", cc)
	click(t, tt, "PING 延迟 —，点击路由追踪")
	tt.Frame()
	a.Tabs, a.Active = nil, -1
	tt.Frame()
	tt.Frame()
	has(t, tt, "关闭路由追踪", "+ 新建主机")
	for range 30 {
		tt.Key(0, ui.KeyTab)
		tt.Frame()
		tt.Frame()
		for _, e := range tt.AccessAll() {
			if e.Focused && e.Name == "关闭路由追踪" {
				return
			}
		}
	}
	t.Fatal("Tab never reaches 关闭路由追踪")
}

// Text no host has opens the palette; the Enter still held must not run its first result.
func TestHomeHeldEnterStopsAtThePalette(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 3)
	a, tt := start(p)
	shown := 0
	a.ShowSettings = func() { shown++ }
	tt.Type("网络工具")
	tt.KeyDown(ui.KeyEnter)
	for range 4 {
		tt.Frame()
		tt.KeyRepeat(0, ui.KeyEnter)
	}
	if shown != 0 {
		t.Fatal("a held Enter ran a palette action")
	}
	tt.KeyUp(ui.KeyEnter)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if shown != 1 {
		t.Fatal("Enter did not run it", shown)
	}
}

// Keys go on to an open menu of the window, not to the search.
func TestHomeSearchLeavesMenusTheKeyboard(t *testing.T) {
	p := newPlatform(t)
	cc := homeHosts(t, p, 3)[0]
	_, tt := start(p)
	p.events = append(p.events, appui.Event{Session: &appui.Session{ID: "bg", Title: "bg", Terminal: newTerminal(t, "$ "), Connection: cc, ByAgent: true}})
	tt.Frame()
	click(t, tt, "新建标签页")
	for range 3 {
		tt.Frame()
	}
	if len(tt.Menu()) == 0 {
		t.Fatal("no menu")
	}
	tt.ChooseMenuItem("host-01")
	tt.Frame()
	if len(p.connects) != 1 || p.connects[0].Name != "host-01" {
		t.Fatal(p.connects)
	}
}

// A held Enter chooses the first of several matches and stops there, and never trusts a host key.
func TestHomeHeldEnter(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 3)
	_, tt := start(p)
	tt.Type("host-0")
	tt.KeyDown(ui.KeyEnter)
	for range 5 {
		tt.KeyRepeat(0, ui.KeyEnter)
		tt.Frame()
	}
	if len(p.connects) != 0 {
		t.Fatal("a held Enter connected", p.connects)
	}
	tt.KeyUp(ui.KeyEnter)
	tt.KeyDown(ui.KeyEnter)
	if len(p.connects) != 1 {
		t.Fatal("the second Enter did not connect")
	}
	answers := make(chan []string, 1)
	p.events = append(p.events, appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptHostKey, Host: "10.0.0.1:22", Fingerprint: "SHA256:x", Answers: answers, Done: make(chan struct{})}})
	tt.Frame()
	tt.Frame()
	for range 3 {
		tt.KeyRepeat(0, ui.KeyEnter)
		tt.Frame()
	}
	select {
	case v := <-answers:
		t.Fatal("a held Enter answered the host key dialog", v)
	default:
	}
	tt.KeyUp(ui.KeyEnter)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if v := <-answers; v == nil {
		t.Fatal("Enter did not trust the host key")
	}
}

// The login of a saved host, as 复制地址 copies it, is that host with its key, and so is a name with an @.
func TestHomeEnterPrefersTheSavedHost(t *testing.T) {
	p := newPlatform(t)
	saveHost(t, p, model.Connection{Name: "prod2", Host: "10.0.0.8", User: "deploy", Auth: "agent"})
	saveHost(t, p, model.Connection{Name: "deploy@web", Host: "10.0.0.5", Port: 2222, User: "root"})
	saveHost(t, p, model.Connection{Name: "a", Host: "10.0.0.9", User: "x"})
	saveHost(t, p, model.Connection{Name: "b", Host: "10.0.0.9", User: "x"})
	for text, want := range map[string]string{
		"deploy@10.0.0.8": "prod2", "deploy@10.0.0.8:22": "prod2", "deploy@web": "deploy@web",
		"deploy@10.0.0.8:2200": "unsaved", "root@10.0.0.8": "unsaved", "x@10.0.0.9": "",
	} {
		p.connects = nil
		_, tt := start(p)
		tt.Type(text)
		tt.Key(0, ui.KeyEnter)
		got := ""
		for _, cc := range p.connects {
			got = cc.Name
			if cc.ID == "" {
				got = "unsaved"
			}
		}
		if got != want {
			t.Fatalf("%q connected %q, want %q", text, got, want)
		}
	}
}

// A password dialog that comes while the page shows, or comes back, keeps the keyboard: the search shows
// what is typed into it in the clear.
func TestHomeSearchNeverTakesAPassword(t *testing.T) {
	prompt := func(done chan struct{}) appui.Event {
		return appui.Event{Prompt: &appui.Prompt{Kind: appui.PromptPassword, Title: "输入密码", Host: "u@10.0.0.1:22", Questions: []string{"密码"}, Answers: make(chan []string, 1), Done: done}}
	}
	for name, do := range map[string]func(a *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection, done chan struct{}){
		"unsaved host": func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection, done chan struct{}) {
			tt.Type("u@10.9.9.9")
			tt.Key(0, ui.KeyEnter)
			p.events = append(p.events, prompt(done))
		},
		"saved host": func(_ *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection, done chan struct{}) {
			click(t, tt, cc.Name)
			p.events = append(p.events, prompt(done))
		},
		"from the palette": func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection, done chan struct{}) {
			tt.Key(appMod(), ui.KeyK)
			tt.Type("u@10.9.9.9")
			tt.Key(0, ui.KeyEnter)
			p.events = append(p.events, prompt(done))
		},
		"over the palette": func(_ *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection, done chan struct{}) {
			tt.Key(appMod(), ui.KeyK)
			tt.Frame()
			p.events = append(p.events, prompt(done))
			tt.Frame()
		},
		// The page comes back in the frame the dialog opens in.
		"refused login": func(_ *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection, _ chan struct{}) {
			click(t, tt, cc.Name)
			tt.Frame()
			p.events = append(p.events, appui.Event{Failed: cc.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password]"})
		},
		"last tab closed": func(a *appui.App, p *fakePlatform, tt *ui.Tester, cc model.Connection, done chan struct{}) {
			session(t, p, tt, "s", "s", cc)
			p.events = append(p.events, prompt(done))
			tt.Frame()
			a.Tabs, a.Active = nil, -1
		},
		"activity column moves": func(a *appui.App, p *fakePlatform, tt *ui.Tester, _ model.Connection, done chan struct{}) {
			click(t, tt, "展开活动栏")
			p.events = append(p.events, prompt(done))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t)
			cc := homeHosts(t, p, 3)[0]
			a, tt := start(p)
			do(a, p, tt, cc, make(chan struct{}))
			tt.Frame()
			tt.Frame()
			tt.Type("hunter2")
			tt.Frame()
			if info, ok := tt.Access("快速连接"); ok && strings.Contains(info.Value, "hunter2") || tt.HasText("hunter2") || tt.HasText(noHostFound) {
				t.Fatal("the password went into the search", tt.Texts())
			}
			var keyboard []string
			for _, e := range tt.AccessAll() {
				if e.Focused {
					keyboard = append(keyboard, e.Name)
				}
			}
			if !slices.Equal(keyboard, []string{"密码"}) {
				t.Fatalf("the keyboard is in %q", keyboard)
			}
		})
	}
}

func TestHomeKeys(t *testing.T) {
	p := newPlatform(t)
	hosts := homeHosts(t, p, 4)
	if e := p.SaveUIState("recent", hosts[2].ID+"\n"+hosts[1].ID); e != nil {
		t.Fatal(e)
	}
	names := func() (out []string) {
		for _, cc := range p.connects {
			out = append(out, cc.Name)
		}
		p.connects = nil
		return out
	}
	press := func(keys ...ui.Key) *ui.Tester {
		_, tt := start(p)
		for _, k := range keys {
			tt.Key(0, k)
		}
		tt.Frame()
		return tt
	}
	press(ui.KeyEnter)
	if got := names(); got != nil {
		t.Fatal("Enter on the empty field connected", got)
	}
	press(ui.KeyDown, ui.KeyUp, ui.KeyEnter) // ↑ from the first row: nothing chosen again
	if got := names(); got != nil {
		t.Fatal("Enter with the choice cleared connected", got)
	}
	press(ui.KeyDown, ui.KeyEnter) // each connect puts its host first
	if got := names(); !slices.Equal(got, []string{"host-02"}) {
		t.Fatal("↓ Enter", got)
	}
	press(ui.KeyDown, ui.KeyDown, ui.KeyDown, ui.KeyEnter) // past the heading 其他主机
	if got := names(); !slices.Equal(got, []string{"host-00"}) {
		t.Fatal("↓↓↓ Enter", got)
	}
	tt := press(ui.KeyDown)
	tt.Type("x")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText(noHostFound) || !tt.HasText("host-03") {
		t.Fatal("Esc did not clear the search", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if got := names(); got != nil {
		t.Fatal("Esc kept a choice", got)
	}
}

// 10.0.0.1 is also the start of 10.0.0.10: the whole address wins. Hosts of one name are several.
func TestHomeEnterNeverGuessesBetweenHosts(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 11)
	saveHost(t, p, model.Connection{Name: "twin", Host: "10.1.0.1", User: "u"})
	saveHost(t, p, model.Connection{Name: "Twin", Host: "10.1.0.2", User: "u"})
	saveHost(t, p, model.Connection{Name: "tagged", Host: "10.1.0.3", User: "u", Tags: []string{"gpu"}})
	for text, want := range map[string]string{"10.0.0.1": "10.0.0.1", "twin": "", "gpu": ""} {
		p.connects = nil
		_, tt := start(p)
		tt.Type(text)
		tt.Key(0, ui.KeyEnter)
		got := ""
		for _, cc := range p.connects {
			got += cc.Host
		}
		if got != want {
			t.Fatalf("%q connected %q, want %q", text, got, want)
		}
	}
}

// An input method's text counts once it is committed, also when Enter comes in the same frame.
func TestHomeSearchWithAnInputMethod(t *testing.T) {
	p := newPlatform(t)
	saveHost(t, p, model.Connection{Name: "订单服务", Host: "10.0.0.1", User: "u"})
	saveHost(t, p, model.Connection{Name: "db", Host: "10.0.0.2", User: "u"})
	_, tt := start(p)
	tt.Compose("ding", 4)
	tt.Frame()
	has(t, tt, "订单服务", "db")
	tt.Type("订单")
	tt.Key(0, ui.KeyEnter)
	if len(p.connects) != 1 || p.connects[0].Name != "订单服务" {
		t.Fatal(p.connects)
	}
}

// ⌘K takes the text along and leaves it where it was. The title bar has one search: the page's field, or
// the button of the palette while a session shows; a page that comes back starts empty.
func TestHomeSearchIsTheOneSearch(t *testing.T) {
	p := newPlatform(t)
	cc := homeHosts(t, p, 3)[0]
	a, tt := start(p)
	tt.Type("host-0")
	tt.Key(appMod(), ui.KeyK)
	tt.Frame()
	if info, ok := tt.Access("命令面板"); !ok || info.Value != "host-0" {
		t.Fatal("palette opened on", info.Value)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	tt.Frame()
	tt.Type("1")
	tt.Frame()
	if info, _ := tt.Access("快速连接"); info.Value != "host-01" {
		t.Fatal("after Esc the field has", info.Value)
	}
	one := func(want, not string) {
		t.Helper()
		if !exactText(tt, want) || exactText(tt, not) {
			t.Fatalf("want %s, not %s: %q", want, not, tt.Texts())
		}
	}
	one("快速连接", "快速连接主机")
	session(t, p, tt, "s", "s", cc)
	tt.Frame()
	one("快速连接主机", "快速连接")
	a.Tabs, a.Active = nil, -1
	tt.Frame()
	tt.Frame()
	one("快速连接", "快速连接主机")
	if info, _ := tt.Access("快速连接"); info.Value != "" {
		t.Fatal("the page came back with", info.Value)
	}
}

// The cards are a grid: ↑ and ↓ go to the line above and below, ← and → along it, past a heading too.
func TestHomeArrowsFollowTheGrid(t *testing.T) {
	p := newPlatform(t)
	hosts := homeHosts(t, p, 8)
	p.SaveUIState("recent", hosts[0].ID+"\n"+hosts[1].ID) // 0 1 | 2 3 4 | 5 6 7
	_, tt := start(p)
	for _, v := range []struct {
		key  ui.Key
		want string
	}{
		{ui.KeyDown, "host-00"}, {ui.KeyRight, "host-01"}, {ui.KeyDown, "host-03"}, {ui.KeyRight, "host-04"}, {ui.KeyDown, "host-07"}, {ui.KeyDown, "host-07"},
		{ui.KeyUp, "host-04"}, {ui.KeyUp, "host-01"}, {ui.KeyRight, "host-02"}, {ui.KeyLeft, "host-01"}, {ui.KeyUp, ""},
	} {
		tt.Key(0, v.key)
		tt.Frame()
		if v.want == "" {
			has(t, tt, "点击连接，或用方向键选择后回车")
		} else if !tt.HasText("回车连接 " + v.want + "，") {
			t.Fatalf("after %v want %s: %q", v.key, v.want, tt.Texts())
		}
	}
}

// The page has the main color the user picked, as every other window, and the default one (blue) until then:
// nothing on it is pinned to a color of its own.
func TestHomeMainColor(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 1)
	a, tt := start(p)
	for _, v := range []struct{ accent, light, dark string }{
		{"", "#1f6fd6", "#4d9fff"}, {"green", "#18794e", "#3ecf8e"}, {"violet", "#7046d4", "#a78bfa"}, {"orange", "#b4530a", "#fb923c"},
	} {
		a.Prefs.Accent = v.accent
		for dark, want := range map[bool]string{false: v.light, true: v.dark} {
			tt.SetDark(dark)
			tt.Frame()
			tt.Frame()
			if got := buttonFill(t, tt, "+ 新建主机"); !within(got, want) {
				t.Fatalf("accent %q dark=%v: %v, want %s", v.accent, dark, got, want)
			}
		}
	}
}

// With the terminal theme 跟随外观 the cursor and the selection are the main color's, and asking again gives
// the same themes, so that a caller asking every frame does not make new ones.
func TestFollowingTerminalHasTheMainColor(t *testing.T) {
	for _, v := range []struct{ accent, light, dark string }{
		{"", "#1f6fd6", "#4d9fff"}, {"cyan", "#087f83", "#5ce1c7"}, {"rose", "#c4245b", "#fb7185"},
	} {
		pref := model.Preferences{TerminalTheme: "跟随外观", Accent: v.accent}
		light, dark := appui.TerminalThemes(pref)
		if light.Cursor != ui.Hex(v.light) || dark.Cursor != ui.Hex(v.dark) {
			t.Fatalf("accent %q: cursor %v / %v, want %s / %s", v.accent, light.Cursor, dark.Cursor, v.light, v.dark)
		}
		if light.Selection == dark.Selection || light.Selection.A != 255 {
			t.Fatalf("accent %q: selection %v / %v", v.accent, light.Selection, dark.Selection)
		}
		if l, d := appui.TerminalThemes(pref); l != light || d != dark {
			t.Fatalf("accent %q: new themes on each call", v.accent)
		}
	}
	a, _ := appui.TerminalThemes(model.Preferences{TerminalTheme: "跟随外观", Accent: "blue"})
	b, _ := appui.TerminalThemes(model.Preferences{TerminalTheme: "跟随外观", Accent: "green"})
	if a.Palette != b.Palette || a.Background != b.Background || a.Cursor == b.Cursor {
		t.Fatal("the main color changed more than the cursor and the selection, or not the cursor")
	}
}

// The page lists ten hosts, those connected to first and then favorites; the search finds every other one.
func TestHomeListsTenHosts(t *testing.T) {
	p := newPlatform(t)
	hosts := homeHosts(t, p, 30)
	hosts[25].Favorite = true
	saveHost(t, p, hosts[25])
	listed := func(tt *ui.Tester) (out []string) {
		for _, s := range tt.Texts() {
			if strings.HasPrefix(s, "host-") && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return
	}
	p.SaveUIState("recent", hosts[20].ID+"\n"+hosts[3].ID)
	_, tt := start(p)
	if got := listed(tt); len(got) != 10 || !slices.Equal(got[:4], []string{"host-20", "host-03", "host-25", "host-00"}) {
		t.Fatal(got)
	}
	has(t, tt, "最近连接", "其他主机")
	var ids []string
	for _, cc := range hosts[10:25] {
		ids = append(ids, cc.ID)
	}
	p.SaveUIState("recent", strings.Join(ids, "\n"))
	_, tt = start(p)
	if got := listed(tt); len(got) != 10 || got[0] != "host-10" || got[9] != "host-19" {
		t.Fatal(got)
	}
	tt.Type("host-29")
	tt.Key(0, ui.KeyEnter)
	if len(p.connects) != 1 || p.connects[0].Name != "host-29" {
		t.Fatal(p.connects)
	}
}

// The ways in on the left open the manager at their place, also when it last showed another.
func TestHomeWaysIn(t *testing.T) {
	p := newPlatform(t)
	cc := homeHosts(t, p, 2)[1]
	cc.Favorite = true
	saveHost(t, p, cc)
	a, tt := start(p)
	opened := 0
	a.ShowManager = func() { opened++ }
	for i, v := range []struct{ name, want, not string }{
		{"密钥", "导入密钥", "host-00"}, {"收藏", "host-01", "host-00"}, {"全部主机", "host-00", "导入密钥"},
	} {
		click(t, tt, v.name)
		tt.Frame()
		mt := manager(a)
		if opened != i+1 || v.want != "导入密钥" && !mt.HasText(v.want) || mt.HasText(v.not) {
			t.Fatalf("%s: opened %d, %q", v.name, opened, mt.Texts())
		}
	}
	for _, name := range []string{"代理", "凭据", "回收站", "密钥"} { // 密钥 again: the rail only launches
		before := opened
		click(t, tt, name)
		tt.Frame()
		if opened != before+1 {
			t.Fatalf("%s did not open the manager", name)
		}
	}
	// 最近连接 is chosen already, and a click on it still clears what was typed; the keyboard stays in the field.
	tt.Type("zzz")
	tt.Frame()
	has(t, tt, noHostFound)
	click(t, tt, "最近连接")
	tt.Frame()
	tt.Frame()
	if tt.HasText(noHostFound) || !tt.HasText("host-00") {
		t.Fatal("最近连接 did not clear the search", tt.Texts())
	}
	tt.Type("yyy")
	tt.Frame()
	if !tt.HasText(noHostFound) {
		t.Fatal("typing after a click on the rail did not reach the search", tt.Texts())
	}
	click(t, tt, "本地终端")
	if p.local == 0 {
		t.Fatal("no local terminal")
	}
}

// The choice is a host, not a place in the list: hosts a sync brings do not move it to a neighbour.
func TestHomeChoiceStaysOnItsHost(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 4)
	a, tt := start(p)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	has(t, tt, "回车连接 host-01，")
	a.Data.Connections = append([]model.Connection{{ID: "new", Name: "aaa", Host: "h", User: "u", Port: 22}}, a.Data.Connections...)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	if len(p.connects) != 1 || p.connects[0].Name != "host-01" {
		t.Fatal(p.connects)
	}
}

// The second click of a double click lands on the connecting page, where 取消 may be under the pointer.
func TestHomeDoubleClickDoesNotCancel(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 3)
	_, tt := start(p)
	click(t, tt, "host-01")
	tt.Frame()
	click(t, tt, "取消连接")
	tt.Frame()
	has(t, tt, "取消连接")
	time.Sleep(600 * time.Millisecond)
	click(t, tt, "取消连接")
	tt.Frame()
	if tt.HasText("取消连接") {
		t.Fatal("a later click does not cancel")
	}
}

// Connecting puts another row in the place of the one clicked: the second click of a double click must not
// connect to it.
func TestHomeDoubleClickConnectsOnce(t *testing.T) {
	p := newPlatform(t)
	hosts := homeHosts(t, p, 5)
	_, tt := start(p)
	r, ok := tt.Find("host-02")
	if !ok {
		t.Fatal("no host-02")
	}
	tt.ClickAt(r.X+4, r.Y+4)
	p.events = append(p.events, appui.Event{Failed: hosts[2].ID, Message: "连接被拒绝"})
	tt.Frame()
	tt.Frame()
	tt.ClickAt(r.X+4, r.Y+4)
	tt.Frame()
	if len(p.connects) != 1 {
		t.Fatal("after a fast refusal", p.connects)
	}
}

// web-2 comes before web-10, as in the manager.
func TestHomeSortsNumbersByValue(t *testing.T) {
	p := newPlatform(t)
	for _, n := range []string{"web-10", "web-2", "web-1"} {
		saveHost(t, p, model.Connection{Name: n, Host: "h", User: "u"})
	}
	_, tt := start(p)
	tt.Type("web")
	tt.Frame()
	var got []string
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "web-") && !slices.Contains(got, s) {
			got = append(got, s)
		}
	}
	if !slices.Equal(got, []string{"web-1", "web-2", "web-10"}) {
		t.Fatal(got)
	}
}

// With no hosts, typing still says what Enter will do.
func TestHomeFirstRunAnswersTyping(t *testing.T) {
	_, _, tt := fixture(t)
	tt.Type("u@h")
	tt.Frame()
	has(t, tt, "回车连接 u@h:22")
	tt.Key(0, ui.KeyEscape)
	tt.Type("10.0.0.8")
	tt.Frame()
	has(t, tt, noHostFound, "要连接未保存的主机，输入 user@host")
}

// The context menu is the clicked host's, whatever the manager has selected.
func TestHomeMenuActsOnItsHost(t *testing.T) {
	p := newPlatform(t)
	homeHosts(t, p, 3)
	_, tt := start(p)
	tt.RightClick("host-02")
	tt.ChooseMenuItem("连接")
	tt.Frame()
	if len(p.connects) != 1 || p.connects[0].Name != "host-02" {
		t.Fatal(p.connects)
	}
}
