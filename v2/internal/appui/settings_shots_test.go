package appui_test

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
)

// Pictures of every settings page, for reviewing the layout by eye: NEXTSHELL_SHOTS names the folder.
// Signed in to sync, with an agent request waiting, so those pages show their full state. Each page is drawn
// in the light theme as <section>.png and in the dark one as <section>-深色.png.
func TestSettingsScreenshots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("NEXTSHELL_SHOTS is not set")
	}
	os.MkdirAll(dir, 0o755)
	for _, dark := range []bool{false, true} {
		shoot(t, dir, dark)
	}
}

func shoot(t *testing.T, dir string, dark bool) {
	for _, signedIn := range []bool{false, true} {
		a, p, _, _ := settingsFixture(t)
		demo(t, p.fakePlatform)
		if signedIn {
			p.sync = appui.SyncOverview{SignedIn: true, Server: "https://panel.example.com", User: "alice", Role: "admin", State: "idle", LastSync: "09:41:12",
				Spaces: []storage.SyncSpace{{ID: "p", Name: "私人", Personal: true, Writable: true}, {ID: "s", Name: "运维", Writable: false}}}
		}
		for _, section := range []string{"通用", "终端", "文件", "云同步", "Agent", "关于"} {
			if signedIn && section != "云同步" {
				continue
			}
			st := ui.NewTester(a.SettingsView, 880, 1400)
			st.SetDark(dark) // the appearance follows the system
			st.Frame()
			click(t, st, section)
			st.Frame()
			name := section
			if signedIn {
				name += "-已登录"
			}
			if dark {
				name += "-深色"
			}
			f, e := os.Create(filepath.Join(dir, name+".png"))
			if e != nil {
				t.Fatal(e)
			}
			png.Encode(f, st.Image())
			f.Close()
		}
	}
}

// shotsKeys is the platform of the filled pictures: trusted host keys besides the services.
type shotsKeys struct {
	*servicesPlatform
	keys []model.HostKey
}

func (p *shotsKeys) HostKeys() ([]model.HostKey, error) { return p.keys, nil }

// The pages with lists, filled: trusted keys, an agent request, its history and
// auto-approval, a font size out of range, a sync error and conflict, the keychain switch and the recent operations.
// They are written as <section>-有内容.png (and -深色 in the dark theme).
func TestSettingsScreenshotsFilled(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("NEXTSHELL_SHOTS is not set")
	}
	os.MkdirAll(dir, 0o755)
	for _, dark := range []bool{false, true} {
		base := newPlatform(t)
		p := &shotsKeys{servicesPlatform: &servicesPlatform{fakePlatform: base}, keys: []model.HostKey{
			{Address: "10.0.0.1:22", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"},
			{Address: "db.example.com:2222", Fingerprint: "SHA256:Qm8vZ3x1c2VyLXByb2QtZGItbWFzdGVyLWtleS1maW5nZXJwcmludA"},
		}}
		demo(t, base)
		now := time.Now()
		p.agent = appui.AgentOverview{URL: "http://127.0.0.1:52341/mcp",
			Pending: []agent.Pending{{ID: "x", Client: "claude", Tool: "exec", TargetName: "prod-web-01", Summary: "systemctl restart nginx", Tier: "risky", Why: "重启服务", ExpiresAt: now.Add(time.Minute)}},
			Activity: []agent.Activity{
				{Tool: "session_read", State: "completed", At: "09:39:50", Target: "prod-web-01"},
				{Tool: "exec", State: "completed", At: "09:40:02", Target: "prod-web-01", Summary: "journalctl -u nginx --since '10 min ago' | grep -E 'error|warn' | tail -n 50"},
				{Tool: "file_transfer", State: "failed", At: "09:41:10", Target: "db-master", Summary: "上传 dump.sql → /srv/dump.sql（覆盖）"},
				{Tool: "exec", State: "pending", At: "09:41:30", Target: "prod-web-01", Summary: "systemctl restart nginx"}}}
		p.auto = agent.AutoApproval{On: true, Expires: now.Add(15 * time.Minute)}
		p.sync = appui.SyncOverview{SignedIn: true, Server: "https://panel.example.com", User: "bob", Role: "member", State: "error", Error: "连接服务器超时", ConflictCopies: 2,
			Spaces: []storage.SyncSpace{{ID: "p", Name: "私人", Personal: true, Writable: true}, {ID: "s", Name: "运维", Writable: true}}}
		prefs := p.Preferences()
		prefs.EditorCommand, prefs.EditorArgs = "/Applications/Visual Studio Code.app", "--wait"
		if e := p.SavePreferences(prefs); e != nil {
			t.Fatal(e)
		}
		a := appui.New(p)
		a.KeyLocation = "keychain"
		a.UseKeychain = func(on bool) (string, error) { return "keychain", nil }
		a.BackupDeviceKey = func(string) error { return nil }
		a.PickFiles = func(appui.FilePick, func([]string)) {}
		a.Version, a.ProfilePath = "2.0.0-rc3", "/Users/alice/Library/Application Support/NextShell-v2/nextshell.db"
		st := ui.NewTester(a.SettingsView, 880, 2000) // tall enough for the whole terminal page
		st.SetDark(dark)
		st.Frame()
		click(t, st, "终端")
		click(t, st, "字号") // a value that does not hold up, as its row shows it
		st.Key(ui.Cmd, ui.KeyA)
		st.Type("99")
		click(t, st, "Agent")
		click(t, st, "复制路径") // something for 最近操作
		save := func(name string) {
			if dark {
				name += "-深色"
			}
			f, e := os.Create(filepath.Join(dir, name+".png"))
			if e != nil {
				t.Fatal(e)
			}
			png.Encode(f, st.Image())
			f.Close()
		}
		for _, section := range []string{"终端", "文件", "Agent", "云同步", "关于"} {
			click(t, st, section)
			st.Frame()
			save(section + "-有内容")
		}
		for name, r := range map[string]appui.UpdateResult{"最新": {}, "新版本": {Version: "2.0.0-rc11"}, "失败": {Err: "GitHub 限制了访问次数，请稍后再试"}} {
			p.events = append(p.events, appui.Event{Update: &r})
			ui.NewTester(a.View, 1280, 800).Frame() // the main window takes the events
			st.SetSize(680, 440)                    // the smallest the window goes
			st.Frame()
			save("关于-检查更新-" + name)
		}
		st.SetSize(880, 2000)
		// Signed out, with the certificate check open.
		p.sync = appui.SyncOverview{}
		click(t, st, "云同步")
		flip(t, st, "使用自签名证书")
		st.Advance(10 * time.Second) // the switch's slide, and the toast of 复制路径 goes
		click(t, st, "云同步")          // the sidebar has the focus again, so its selection is drawn as it is
		st.Frame()
		save("云同步-证书指纹")
	}
}

// The external editor's 选择… with editors found: its menu open, as 文件-编辑器菜单.png (and -深色).
func TestSettingsEditorMenuShot(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("NEXTSHELL_SHOTS is not set")
	}
	os.MkdirAll(dir, 0o755)
	for _, dark := range []bool{false, true} {
		a, p, _ := fixture(t)
		p.editors = []appui.Editor{{Name: "VS Code", Path: `C:\Program Files\Microsoft VS Code\Code.exe`}, {Name: "Sublime Text", Path: `C:\Program Files\Sublime Text\sublime_text.exe`}, {Name: "Notepad++", Path: `C:\Program Files\Notepad++\notepad++.exe`}}
		st := ui.NewTester(a.SettingsView, 880, 640)
		st.SetDark(dark)
		click(t, st, "文件")
		click(t, st, "选择外部编辑器")
		st.Frame()
		name := "文件-编辑器菜单"
		if dark {
			name += "-深色"
		}
		f, e := os.Create(filepath.Join(dir, name+".png"))
		if e != nil {
			t.Fatal(e)
		}
		png.Encode(f, st.Image())
		f.Close()
	}
}
