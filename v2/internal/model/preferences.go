package model

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"
)

// Preferences are local UI/runtime policy, never cloud resource/key material.
type Preferences struct {
	HyperlinkConfirm bool    `json:"hyperlinkConfirm"`
	Appearance       string  `json:"appearance"`
	Accent           string  `json:"accent"` // the main color preset; "" is the default
	FontFamily       string  `json:"fontFamily"`
	FontSize         int     `json:"fontSize"`
	LineHeight       float32 `json:"lineHeight"`
	TerminalTheme    string  `json:"terminalTheme"`
	Background       string  `json:"background"`
	Foreground       string  `json:"foreground"`
	Cursor           string  `json:"cursor"`
	CursorBlink      bool    `json:"cursorBlink"`
	ScrollbackMiB    int     `json:"scrollbackMiB"`
	ClipboardWrite   bool    `json:"clipboardWrite"`
	ClipboardReadAsk bool    `json:"clipboardReadAsk"`
	CopyOnSelect     bool    `json:"copyOnSelect"`    // what the pointer selects in a terminal is copied at once
	RightClickPaste  bool    `json:"rightClickPaste"` // a right click in a terminal pastes, with no menu
	TitleUpdates     bool    `json:"titleUpdates"`
	Notifications    bool    `json:"notifications"`
	LocalShell       string  `json:"localShell"`
	UploadDir        string  `json:"uploadDir"`
	DownloadDir      string  `json:"downloadDir"`
	EditorCommand    string  `json:"editorCommand"`
	EditorArgs       string  `json:"editorArgs"`    // the external editor's arguments, space separated, quotes keep spaces together
	EditorWindows    bool    `json:"editorWindows"` // each file the built-in editor opens gets a window of its own
	KeepaliveEnabled bool    `json:"keepaliveEnabled"`
	KeepaliveSeconds int     `json:"keepaliveSeconds"`
	NexttracePath    string  `json:"nexttracePath"`
	NoCloseConfirm   bool    `json:"noCloseConfirm"`   // zero value: confirm closing with open tabs
	NoTabConfirm     bool    `json:"noTabConfirm"`     // zero value: confirm closing a connected tab
	RestoreTabs      bool    `json:"restoreTabs"`      // reopen last run's hosts and local shells
	MonitorUsage     bool    `json:"monitorUsage"`     // zero value: memory, swap and disks show in percent
	ShellIntegration string  `json:"shellIntegration"` // "" or "auto" automatic (the default), "manual" or "off"
	// AgentExec is how an agent's exec runs: "" in the session's tab, where the user can watch (the
	// default), or "background" on a separate channel the tab never shows. The user's choice, not the agent's.
	AgentExec string `json:"agentExec"`

	// BackgroundImage is the file name of the picture behind the main window, a copy kept in the app's data
	// folder; "" shows no picture and the window looks as it always has. BackgroundOpacity is how opaque the
	// panels stay over it, in percent.
	BackgroundImage   string `json:"backgroundImage"`
	BackgroundOpacity int    `json:"backgroundOpacity"`
	// MinimizeToTray hides the window when it is minimized, CloseToTray when it is closed; the tray icon
	// brings it back. Both are ignored where there is no tray.
	MinimizeToTray bool `json:"minimizeToTray"`
	CloseToTray    bool `json:"closeToTray"`
}

// Limits of BackgroundOpacity, as the 1.x slider had them.
const (
	BackgroundOpacityMin     = 30
	BackgroundOpacityMax     = 80
	BackgroundOpacityDefault = 60
)

// ShellAuto is whether directory tracking sets itself up on connect: the default. Before 2.0 "" meant manual;
// a choice of manual is now kept as "manual".
func (p Preferences) ShellAuto() bool {
	return p.ShellIntegration == "" || p.ShellIntegration == "auto"
}

// AgentExecBackground is AgentExec's one other value; "" is the foreground.
const AgentExecBackground = "background"

// HostKey is a trusted server key fingerprint.
type HostKey struct{ Address, Fingerprint string }

func DefaultPreferences() Preferences {
	return Preferences{HyperlinkConfirm: true, Appearance: "跟随系统", FontSize: 14, LineHeight: 1.2, TerminalTheme: "跟随外观", Background: "#0b1220", Foreground: "#d8e3f0", Cursor: "block", CursorBlink: true, ScrollbackMiB: 10, TitleUpdates: true, Notifications: true, UploadDir: "~", DownloadDir: "~/Downloads", KeepaliveEnabled: true, KeepaliveSeconds: 15, BackgroundOpacity: BackgroundOpacityDefault}
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (p Preferences) Validate() error {
	if p.Appearance != "跟随系统" && p.Appearance != "浅色" && p.Appearance != "深色" {
		return fmt.Errorf("无效外观")
	}
	if p.FontSize < 10 || p.FontSize > 24 || math.IsNaN(float64(p.LineHeight)) || p.LineHeight < 1 || p.LineHeight > 2 {
		return fmt.Errorf("字号须为 10–24，行高须为 1–2")
	}
	switch p.TerminalTheme {
	case "跟随外观", "Default", "Dracula", "Solarized Dark", "Gruvbox Dark", "Nord", "自定义":
	default:
		return fmt.Errorf("无效终端配色")
	}
	if !hexColor.MatchString(p.Background) || !hexColor.MatchString(p.Foreground) {
		return fmt.Errorf("颜色格式须为 #RRGGBB")
	}
	if p.Cursor != "block" && p.Cursor != "bar" && p.Cursor != "underline" {
		return fmt.Errorf("无效光标")
	}
	if p.ScrollbackMiB < 1 || p.ScrollbackMiB > 256 {
		return fmt.Errorf("滚动缓冲须为 1–256 MiB")
	}
	if p.KeepaliveSeconds < 5 || p.KeepaliveSeconds > 600 {
		return fmt.Errorf("心跳间隔须为 5–600 秒")
	}
	for _, s := range []string{p.LocalShell, p.EditorCommand, p.EditorArgs, p.NexttracePath, p.UploadDir, p.DownloadDir, p.FontFamily} {
		if strings.ContainsAny(s, "\x00\r\n") {
			return fmt.Errorf("路径和字体不得含控制字符")
		}
	}
	if p.AgentExec != "" && p.AgentExec != AgentExecBackground {
		return fmt.Errorf("Agent 执行方式无效")
	}
	if p.ShellIntegration != "" && p.ShellIntegration != "auto" && p.ShellIntegration != "manual" && p.ShellIntegration != "off" {
		return fmt.Errorf("无效 Shell 集成模式")
	}
	if p.UploadDir == "" || p.DownloadDir == "" {
		return fmt.Errorf("默认目录不得为空")
	}
	if p.BackgroundOpacity < BackgroundOpacityMin || p.BackgroundOpacity > BackgroundOpacityMax {
		return fmt.Errorf("界面不透明度须为 %d–%d", BackgroundOpacityMin, BackgroundOpacityMax)
	}
	// The picture is a file name inside the data folder, never a path: a preference cannot point elsewhere.
	if n := p.BackgroundImage; n != "" && (n != filepath.Base(n) || n == "." || n == ".." || strings.ContainsAny(n, "/\\:\x00") || notAWindowsName(n)) {
		return fmt.Errorf("无效的背景图")
	}
	return nil
}
