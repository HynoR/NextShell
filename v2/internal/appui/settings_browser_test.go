package appui_test

import (
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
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
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

const panel = "https://panel.example.com"

// cloudPage is the settings window on 云同步, signed out, with the panel's address typed.
func cloudPage(t *testing.T) (*appui.App, *servicesPlatform, *ui.Tester, *ui.Tester) {
	t.Helper()
	a, p, tt, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "服务器地址")
	st.Type(panel)
	return a, p, tt, st
}

func button(t *testing.T, st *ui.Tester, label string) bool {
	t.Helper()
	_, ok := st.AccessByRole(ui.RoleButton, label)
	return ok
}

// The browser is the first way; while it waits the page offers to open it again, to give up, and to paste the code.
func TestBrowserSignInWaitsAndTakesAPastedCode(t *testing.T) {
	_, p, _, st := cloudPage(t)
	if st.HasText("用户名") {
		t.Fatal("password fields beside the browser way", st.Texts())
	}
	click(t, st, "用浏览器登录")
	if !slices.Equal(p.browserSignIns, []string{panel + " "}) {
		t.Fatal(p.browserSignIns)
	}
	st.Frame()
	has(t, st, "等待浏览器里登录…", "允许后会自动回到这里", "没有自动登录时，在这里粘贴登录码", "登录码")
	if st.HasText("使用自签名证书") {
		t.Fatal("the certificate can be changed under a sign-in in progress")
	}
	if click(t, st, "重新打开"); p.browserReopened != 1 {
		t.Fatal("not opened again")
	}
	click(t, st, "登录码")
	st.Type("half a code")
	st.Frame()
	has(t, st, "登录码不完整，请重新复制")
	if len(p.tickets) != 0 {
		t.Fatal("a part of a code was sent")
	}
	st.Key(ui.Cmd, ui.KeyA)
	st.Type("  " + strings.Repeat("A", 43) + " ")
	st.Frame()
	if len(p.tickets) != 1 {
		t.Fatal("a whole code was not sent, or more than once", len(p.tickets))
	}
	has(t, st, "正在登录…")
	// It was no good: the page is back at the start and says why.
	p.sync.Browser = appui.BrowserSignIn{Server: panel, Error: "登录码不对、已用过或已过期，请重新登录"}
	st.Frame()
	has(t, st, "登录码不对、已用过或已过期，请重新登录")
	click(t, st, "用浏览器登录")
	st.Frame()
	if len(p.browserSignIns) != 2 || len(p.tickets) != 1 || !st.HasText("没有自动登录时") {
		t.Fatal("not started again, or with the old code still there", st.Texts())
	}
}

func TestBrowserSignInEndsWithCancelAnotherAddressOrTheWindow(t *testing.T) {
	a, p, tt, st := cloudPage(t)
	click(t, st, "用浏览器登录")
	st.Frame()
	click(t, st, "取消")
	if p.browserCancels != 1 || !button(t, st, "用浏览器登录") {
		t.Fatal("not cancelled", p.browserCancels)
	}
	click(t, st, "用浏览器登录")
	click(t, st, "服务器地址")
	st.Type("x")
	st.Frame()
	if p.browserCancels != 2 || st.HasText("等待浏览器里登录…") {
		t.Fatal("still waiting for the address typed before", p.browserCancels)
	}
	click(t, st, "用浏览器登录")
	click(t, st, "终端") // another page of the settings is no reason to stop
	st.Frame()
	if p.browserCancels != 2 {
		t.Fatal("another page cancelled it")
	}
	a.SettingsClosed()
	tt.Frame()
	if p.browserCancels != 3 {
		t.Fatal("still waiting without its window")
	}
	has(t, tt, "设置窗口已关闭，浏览器登录已取消")
	a.SettingsClosed() // nothing waits now
	if p.browserCancels != 3 {
		t.Fatal("cancelled nothing")
	}
}

// A panel that does not know the browser gets the password form by itself; one that takes nothing else says so.
func TestSignInFallsToTheWayTheServerTakes(t *testing.T) {
	_, p, _, st := cloudPage(t)
	p.sync.Browser = appui.BrowserSignIn{Server: panel, Only: syncapi.LoginPassword}
	st.Frame()
	has(t, st, "这个服务器不支持浏览器登录", "用户名", "密码")
	click(t, st, "改用浏览器登录") // the panel may have been updated since
	st.Frame()
	if !button(t, st, "用浏览器登录") || st.HasText("用户名") {
		t.Fatal("no way back to the browser", st.Texts())
	}
	click(t, st, "改用密码登录")
	for label, text := range map[string]string{"用户名": "alice", "密码": "pw"} {
		click(t, st, label)
		st.Type(text)
	}
	click(t, st, "登录")
	if len(p.signIns) != 1 {
		t.Fatal(p.signIns)
	}
	p.sync.Browser = appui.BrowserSignIn{Server: panel, Only: syncapi.LoginBrowser, Error: "这个服务器只允许用浏览器登录"}
	st.Frame()
	has(t, st, "这个服务器只允许用浏览器登录")
	if !button(t, st, "用浏览器登录") || button(t, st, "改用密码登录") || st.HasText("用户名") {
		t.Fatal("a password is still asked for", st.Texts())
	}
}

// The whole way, on the real platform: a server without the browser way, a wrong password, then 动态口令. The
// form stays where the user is working until the address changes.
func TestPasswordFormStaysAfterARefusal(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleMember)
	ref.Login = []string{syncapi.LoginPassword}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth/device") {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "alice-pw") && !strings.Contains(string(b), `"otp"`) {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":"otp_required"}`)
				return
			}
			r.Body = io.NopCloser(strings.NewReader(strings.Replace(string(b), `,"otp":"123456"`, "", 1)))
		}
		ref.ServeHTTP(w, r)
	}))
	defer srv.Close()
	p := newPlatform(t)
	a, tt := start(p)
	st := ui.NewTester(a.SettingsView, 880, 900)
	st.Frame()
	click(t, st, "云同步")
	click(t, st, "服务器地址")
	st.Type(srv.URL)
	until := func(where *ui.Tester, text string) {
		t.Helper()
		for range 1500 {
			tt.Frame()
			st.Frame()
			if where.HasText(text) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no %q in %q", text, where.Texts())
	}
	signIn := func(fields ...string) {
		t.Helper()
		for i := 0; i < len(fields); i += 2 {
			click(t, st, fields[i])
			st.Type(fields[i+1])
		}
		click(t, st, "登录")
		st.Frame()
		has(t, st, "用户名", "这个服务器不支持浏览器登录")
	}
	click(t, st, "用浏览器登录")
	until(st, "用户名")
	signIn("用户名", "alice", "密码", "wrong")
	until(tt, "用户名或密码错误")
	has(t, st, "用户名", "这个服务器不支持浏览器登录")
	signIn("密码", "alice-pw")
	until(st, "动态口令")
	has(t, st, "用户名")
	// Another address starts afresh, also when the first one is typed again.
	click(t, st, "服务器地址")
	st.Type("1")
	st.Frame()
	if st.HasText("用户名") || !button(t, st, "用浏览器登录") {
		t.Fatal("the form of the address before", st.Texts())
	}
	st.Key(0, ui.KeyBackspace)
	st.Frame()
	if st.HasText("用户名") {
		t.Fatal("not afresh")
	}
	click(t, st, "用浏览器登录")
	until(st, "用户名")
	signIn("密码", "alice-pw", "动态口令", "123456")
	until(st, "alice @ "+srv.URL)
}

// The pin in the fields goes with the sign-in, and the page says that the browser does not know it.
func TestBrowserSignInWithAPinWarnsAboutTheBrowser(t *testing.T) {
	_, p, tt, st := cloudPage(t)
	flip(t, st, "使用自签名证书")
	p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: panel, Fingerprint: selfSignedFP}})
	tt.Frame()
	st.Frame()
	has(t, st, "浏览器会另外提示证书警告")
	click(t, st, "用浏览器登录")
	if !slices.Equal(p.browserSignIns, []string{panel + " " + selfSignedFP}) {
		t.Fatal(p.browserSignIns)
	}
	st.Frame()
	has(t, st, "浏览器提示证书警告时，先核对指纹再继续")
}

// Pictures of the ways to sign in, light and dark: NEXTSHELL_SHOTS names the folder.
func TestBrowserSignInScreenshots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("NEXTSHELL_SHOTS is not set")
	}
	os.MkdirAll(dir, 0o755)
	for _, dark := range []bool{false, true} {
		a, p, tt, _ := settingsFixture(t)
		st := ui.NewTester(a.SettingsView, 880, 480)
		st.SetDark(dark)
		st.Frame()
		click(t, st, "云同步")
		click(t, st, "服务器地址")
		st.Type(panel)
		save := func(name string) {
			st.Frame()
			if dark {
				name += "-深色"
			}
			f, e := os.Create(filepath.Join(dir, name+".png"))
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			png.Encode(f, st.Image())
		}
		click(t, st, "云同步")
		save("登录-初始")
		p.sync.Browser = appui.BrowserSignIn{Server: panel, State: appui.BrowserChecking}
		save("登录-连接中")
		p.sync.Browser = appui.BrowserSignIn{Server: panel, State: appui.BrowserWaiting}
		save("登录-等待")
		p.sync.Browser = appui.BrowserSignIn{Server: panel, Error: "登录码不对、已用过或已过期，请重新登录"}
		save("登录-失败")
		p.sync.Browser = appui.BrowserSignIn{Server: panel, Only: syncapi.LoginPassword}
		save("登录-密码")
		p.sync.Browser = appui.BrowserSignIn{}
		st.Frame()
		flip(t, st, "使用自签名证书")
		p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: panel, Fingerprint: selfSignedFP}})
		tt.Frame()
		click(t, st, "云同步")
		st.Advance(1e9) // the switch's slide
		save("登录-自签名")
		p.sync.Browser = appui.BrowserSignIn{Server: panel, State: appui.BrowserWaiting}
		save("登录-自签名-等待")
	}
}

// A sign-in that ran out is renewed in place, at the account's own address and pin.
func TestSignInAgainInPlace(t *testing.T) {
	_, p, _, st := settingsFixture(t)
	st.Frame()
	click(t, st, "云同步")
	p.sync = appui.SyncOverview{SignedIn: true, Server: panel, Pin: "ab12", User: "alice", Role: "member", State: "signed_out"}
	st.Frame()
	if button(t, st, "立即同步") {
		t.Fatal("offers to sync without a sign-in")
	}
	click(t, st, "重新登录")
	if !slices.Equal(p.browserSignIns, []string{panel + " ab12"}) {
		t.Fatal(p.browserSignIns)
	}
	st.Frame()
	has(t, st, "等待浏览器里登录…", "登录码")
	if button(t, st, "重新登录") {
		t.Fatal("offers a second sign-in while one waits")
	}
	p.sync.Browser = appui.BrowserSignIn{Server: panel, Error: "你在网页上拒绝了这次登录"}
	st.Frame()
	has(t, st, "你在网页上拒绝了这次登录")
	p.sync.Browser = appui.BrowserSignIn{Server: panel, Only: syncapi.LoginPassword}
	st.Frame()
	click(t, st, "密码")
	st.Type("pw")
	click(t, st, "重新登录")
	if !slices.Equal(p.signIns, []string{panel + " alice pw"}) || !slices.Equal(p.pins, []string{"ab12"}) {
		t.Fatal(p.signIns, p.pins)
	}
}

// 查看 finds the conflict copies among the hosts; the others are named where no search would find them.
func TestConflictBannerLeadsToTheCopies(t *testing.T) {
	a, p, tt, st := settingsFixture(t)
	saveHost(t, p.fakePlatform, model.Connection{ID: "h1", Name: "web", Host: "e", User: "u"})
	saveHost(t, p.fakePlatform, model.Connection{ID: "h2", Name: "db（冲突副本 12-14 19:20）", Host: "f", User: "u"})
	p.events = append(p.events, appui.Event{Synced: true})
	tt.Frame()
	opened := 0
	a.ShowManager = func() { opened++ }
	key := storage.ConflictCopy{Kind: "key", Name: "k（冲突副本 12-14 19:20）"}
	p.sync = appui.SyncOverview{SignedIn: true, Server: panel, User: "alice", State: "idle", ConflictCopies: 1, ConflictOthers: []storage.ConflictCopy{key}}
	st.Frame()
	click(t, st, "云同步")
	has(t, st, "密钥「"+key.Name+"」")
	if button(t, st, "查看") {
		t.Fatal("leads to a host search that finds nothing")
	}
	p.sync.ConflictCopies = 2
	st.Frame()
	click(t, st, "查看")
	mt := ui.NewTester(a.ManagerView, 1100, 700)
	mt.Frame()
	has(t, mt, "db（冲突副本 12-14 19:20）")
	if opened != 1 || mt.HasText("web") {
		t.Fatal("the manager does not show the copies alone", opened, mt.Texts())
	}
}
