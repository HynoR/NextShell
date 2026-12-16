package appui_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// The labels name the chord that works with the terminal in focus: ⌘K on macOS, Ctrl+Shift+K elsewhere
// (a plain Ctrl+letter is the shell's); find reads ⌘⇧F or Ctrl+Shift+F, never 「Ctrl+⇧F」; the palette's
// footer names Option on macOS and Alt elsewhere.
func TestShortcutLabelsPerSystem(t *testing.T) {
	for _, v := range []struct {
		goos              string
		app, find, option string
		bad               []string
	}{
		{"darwin", "⌘", "⌘⇧F", "⌥回车", []string{"Ctrl", "Alt+"}},
		{"linux", "Ctrl+Shift+", "Ctrl+Shift+F", "Alt+回车", []string{"⌘", "⌥", "Ctrl+⇧"}},
		{"windows", "Ctrl+Shift+", "Ctrl+Shift+F", "Alt+回车", []string{"⌘", "⌥", "Ctrl+⇧"}},
	} {
		t.Run(v.goos, func(t *testing.T) {
			defer appui.SetOS(v.goos)()
			p := newPlatform(t)
			saveHost(t, p, model.Connection{Name: "zeta", Host: "10.0.0.9", User: "root"})
			p.SaveCommand(model.Command{ID: p.NewID(), Name: "清理日志", Group: "默认", Text: "journalctl --vacuum-time=7d"})
			_, tt := start(p)
			// Home page: the title bar's search, and what Enter does to the host chosen.
			has(t, tt, v.app+"K")
			tt.Key(0, ui.KeyDown)
			has(t, tt, "回车连接 zeta，"+map[bool]string{true: "⌘回车", false: "Ctrl+回车"}[v.goos == "darwin"]+" 连接并打开 SFTP")
			session(t, p, tt, "A", "web", remoteHost("a"))
			has(t, tt, "查找 "+v.find)
			for label, key := range map[string]string{"收起左栏": "B", "收起工作区": "J"} {
				if info, ok := tt.Access(label); !ok || !strings.Contains(info.Description, v.app+key) {
					t.Fatalf("the tip of %s is %q, want %s%s", label, info.Description, v.app, key)
				}
			}
			tt.Key(appMod(), ui.KeyK)
			// The footer says what Enter does to the selected row: switch to a session, connect to a host,
			// send a snippet.
			has(t, tt, "回车 切换到该会话", v.app+"B")
			if tt.HasText("连接并打开 SFTP") {
				t.Fatal("a session's hint talks of SFTP")
			}
			tt.Type("zeta")
			has(t, tt, "连接并打开 SFTP")
			tt.Key(0, ui.KeyEscape)
			tt.Key(appMod(), ui.KeyK)
			tt.Type("清理日志")
			has(t, tt, "回车 发送到当前会话 · "+v.option+" 发送到全部会话")
			for _, bad := range v.bad {
				for _, s := range tt.Texts() {
					if strings.Contains(s, bad) && !strings.Contains(s, "最近使用") {
						t.Fatalf("%q in %q", bad, s)
					}
				}
			}
		})
	}
}
