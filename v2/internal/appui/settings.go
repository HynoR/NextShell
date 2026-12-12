package appui

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
)

// settingsState backs the settings window. Preferences apply as they change:
// the text fields are parsed every frame and saved once valid.
type settingsState struct {
	section                                 string
	draft                                   model.Preferences
	size, lineHeight, scrollback, keepalive string
	problems                                []settingsProblem // values that do not hold up, as the last frame found them
	trayRestart, trayTold                   bool              // the tray options wait for a restart; the toast saying so was shown
	hosts                                   map[string]bool   // chosen for export and cloud copy
	trash                                   map[string]bool   // chosen in the recycle bin

	cloud cloudState
	agent agentState
}

// settingsSections follow the 1.x settings.
var settingsSections = []struct{ id, icon string }{
	{"窗口行为", "panel-left"}, {"文件传输", "transfer"}, {"远端编辑", "edit"}, {"终端", "terminal"},
	{"网络工具", "diagnostics"}, {"云同步", "cloud"}, {"回收站", "trash"}, {"Agent", "agent"}, {"关于", "info"},
}

func (s *settingsState) load(v model.Preferences) {
	s.draft = v
	s.size = strconv.Itoa(v.FontSize)
	s.lineHeight = strconv.FormatFloat(float64(v.LineHeight), 'f', -1, 32)
	s.scrollback = strconv.Itoa(v.ScrollbackMiB)
	s.keepalive = strconv.Itoa(v.KeepaliveSeconds)
	if s.section == "" {
		s.section = "窗口行为"
	}
	if s.hosts == nil {
		s.hosts = map[string]bool{}
	}
}

// settingsProblem is a value that does not hold up: it is not saved, and says why where it is typed.
// page and field are the names the user sees; an empty field is a problem of no single one.
type settingsProblem struct{ page, field, msg string }

// parse reads the text fields into the draft. A value that does not hold up keeps what is saved (saved)
// and is reported on its own, so one mistake never holds back the other settings.
func (s *settingsState) parse(saved model.Preferences) (model.Preferences, []settingsProblem) {
	p := s.draft
	var bad []settingsProblem
	fail := func(page, field, msg string) { bad = append(bad, settingsProblem{page, field, msg}) }
	whole := func(text string, lo, hi, keep int, page, field, unit string) int {
		if n, err := strconv.Atoi(strings.TrimSpace(text)); err == nil && n >= lo && n <= hi {
			return n
		}
		fail(page, field, fmt.Sprintf("须为 %d–%d 的整数%s", lo, hi, unit))
		return keep
	}
	p.FontSize = whole(s.size, 10, 24, saved.FontSize, "终端", "字号", "")
	p.ScrollbackMiB = whole(s.scrollback, 1, 256, saved.ScrollbackMiB, "终端", "滚动缓冲（MiB）", "")
	p.KeepaliveSeconds = whole(s.keepalive, 5, 600, saved.KeepaliveSeconds, "终端", "默认间隔（秒）", "")
	if line, err := strconv.ParseFloat(strings.TrimSpace(s.lineHeight), 32); err == nil && line >= 1 && line <= 2 { // not NaN
		p.LineHeight = float32(line)
	} else {
		p.LineHeight = saved.LineHeight
		fail("终端", "行高", "须为 1–2 的数字")
	}
	if strings.ContainsAny(p.FontFamily, "\x00\r\n") {
		p.FontFamily = saved.FontFamily
		fail("终端", "字体", "不能含换行")
	}
	if strings.TrimSpace(p.UploadDir) == "" {
		p.UploadDir = saved.UploadDir
		fail("文件传输", "默认上传目录", "不能为空")
	}
	if _, err := splitArgs(p.EditorArgs); err != nil {
		p.EditorArgs = saved.EditorArgs
		fail("远端编辑", "外部编辑器参数", "引号没有闭合")
	}
	// ponytail: anything else that Validate refuses has no field to blame, so nothing is saved until it is fixed.
	if err := p.Validate(); err != nil {
		fail("", "", err.Error())
		return saved, bad
	}
	return p, bad
}

// helped is the field's help text, or what is wrong with it, shown in the danger color with its border.
func (s *settingsState) helped(f ui.Element, label, help string) ui.Element {
	for _, v := range s.problems {
		if v.field == label {
			return f.Error(v.msg)
		}
	}
	return f.Description(help)
}

// problemsView says, on every page but the one of the field, which values were not saved and why.
func (a *App) problemsView(c *ui.Context) {
	s := &a.settings
	t := c.Theme()
	for _, v := range s.problems {
		if v.page == s.section && v.field != "" {
			continue // the field shows it
		}
		msg := v.msg
		if v.field != "" {
			msg = fmt.Sprintf("「%s · %s」%s，修改未保存", v.page, v.field, v.msg)
		}
		ui.Row(c.Key("problem-"+v.page+v.field)).FillWidth().Padding(8, 12).Gap(8).AlignItems(ui.Center).Radius(t.Radius).Background(t.Danger.Alpha(.1)).Children(func() {
			ui.Text(c, msg).FontSize(13).TextColor(t.Danger).Grow(1).MinWidth(0)
			if v.page != "" && ui.Button(c, "查看").Label("查看 "+v.field).Clicked() {
				s.section = v.page
			}
		})
	}
}
func (s *settingsState) selectHosts(ids ...string) {
	s.hosts = map[string]bool{}
	for _, id := range ids {
		s.hosts[id] = true
	}
}
func (s *settingsState) handle(a *App, e Event) {
	if e.Import != nil {
		d := &a.hosts.records.data
		d.preview, d.importOpen = e.Import, true
		a.openManager()
	}
	if strings.HasPrefix(e.Message, "已导入 ") {
		a.hosts.records.data.preview, a.hosts.records.data.importOpen = nil, false
		if len(e.NeedLogin) > 0 {
			// One step to make them usable: FinalShell keeps its keys apart, and some hosts come without
			// a saved password. a.Data is reloaded by then, so the dialog finds the new hosts.
			a.later(func() { a.openBatch("刚导入、还缺密码或密钥", e.NeedLogin, "") })
		}
	}
	if strings.Contains(e.Message, "动态口令") {
		s.cloud.needOTP = true
	}
}

// TerminalThemes uses official terminal palettes and preserves ANSI colors.
func TerminalThemes(v model.Preferences) (*terminal.Theme, *terminal.Theme) {
	if v.TerminalTheme == "跟随外观" {
		return terminalLight, terminalDark
	}
	bg, fg := v.Background, v.Foreground
	switch v.TerminalTheme {
	case "Default":
		bg, fg = "#000000", "#d8eaff"
	case "Dracula":
		bg, fg = "#282a36", "#f8f8f2"
	case "Solarized Dark":
		bg, fg = "#002b36", "#93a1a1"
	case "Gruvbox Dark":
		bg, fg = "#282828", "#ebdbb2"
	case "Nord":
		bg, fg = "#2e3440", "#d8dee9"
	}
	t := *terminalDark
	t.Background = ui.Hex(bg)
	t.Foreground = ui.Hex(fg)
	t.Cursor = t.Foreground
	t.CursorText = t.Background
	return &t, &t
}

func (a *App) savePreferences(p model.Preferences) {
	if a.applyPreferences(p) {
		a.settings.draft = p
	}
}

// applyPreferences saves p and applies it at once, leaving the settings window's draft as typed.
func (a *App) applyPreferences(p model.Preferences) bool {
	if e := a.P.SavePreferences(p); e != nil {
		a.fail(e)
		return false
	}
	old := a.Prefs.BackgroundImage
	a.Prefs = p
	if old != "" && old != p.BackgroundImage { // replaced, cleared or reset: the copy of the old picture is of no use
		a.P.RemoveBackground(old)
	}
	if a.PreferencesChanged != nil {
		a.PreferencesChanged()
	}
	l, d := TerminalThemes(p)
	for _, s := range a.Tabs {
		s.Terminal.SetTheme(l, d)
	}
	for _, wake := range []func(){a.wakeMain, a.wakeManager, a.wakeEditor} { // the main color and appearance apply at once
		if wake != nil {
			wake()
		}
	}
	return true
}

// SettingsView builds the settings window.
func (a *App) SettingsView(c *ui.Context) {
	a.view = settingsWindow
	defer func() { a.view = mainWindow }()
	a.theme(c)
	a.wakeSettings = c.Services().Invalidate
	t := c.Theme()
	s := &a.settings
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		ui.Column(c).Width(180).FillHeight().Padding(8).Background(t.Surface).BorderColor(t.Border).BorderWidth(0, 1, 0, 0).Children(func() {
			ui.Sidebar(c.Key("settings-nav"), &s.section, func() {
				for _, v := range settingsSections {
					if v.id == "云同步" && !a.Cloud {
						continue
					}
					ui.SidebarItem(c, v.id, appIcons[v.icon], v.id)
				}
			}).Label("设置分类").Grow(1).FillWidth()
		})
		ui.Scroll(c.Key("settings-" + s.section)).Grow(1).FillHeight().Children(func() {
			ui.Column(c).FillWidth().MaxWidth(680).Padding(24, 28).Gap(16).Children(func() {
				ui.Text(c, s.section).FontSize(20).Bold()
				a.problemsView(c)
				ui.Form(c, func() { a.settingsSection(c) }).FillWidth().Gap(FormGap)
			})
		})
	})
	p, problems := s.parse(a.Prefs)
	if p != a.Prefs {
		a.applyPreferences(p)
	}
	if !slices.Equal(problems, s.problems) { // typed this frame: show it in the next
		s.problems = problems
		c.Services().Invalidate()
	}
	a.confirmView(c, settingsWindow)
	a.detailView(c, settingsWindow)
	a.runActions(c)
	a.flushToasts(c, settingsWindow)
	if a.wakeMain != nil {
		a.wakeMain()
	}
}

func (a *App) settingsSection(c *ui.Context) {
	switch a.settings.section {
	case "窗口行为":
		a.windowSettings(c)
	case "文件传输":
		a.transferSettings(c)
	case "远端编辑":
		a.editSettings(c)
	case "终端":
		a.terminalSettings(c)
	case "云同步":
		a.cloudSettings(c)
	case "Agent":
		a.agentSettings(c)
	case "回收站":
		a.trashSettings(c)
	case "网络工具":
		a.diagnosticSettings(c)
	default:
		a.aboutSettings(c)
	}
}

// group is a titled block of a settings page.
// The page is one form, so the labels of all groups line up.
func group(c *ui.Context, title string, fn func()) {
	if title != "" {
		ui.Text(c.Key("group-"+title), title).Bold().FontSize(13).Margin(8, 0, 0, 0)
	}
	fn()
}

// actions lays out buttons at the end of a row.
func actions(c *ui.Context, fn func()) {
	ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(fn)
}

func (a *App) windowSettings(c *ui.Context) {
	v := &a.settings.draft
	group(c, "外观", func() {
		modes := []string{"跟随系统", "浅色", "深色"}
		i := max(0, indexOf(modes, v.Appearance))
		ui.Field(c, "主题", func() {
			if ui.Segmented(c, &i, modes...).Label("主题").AlignSelf(ui.Start).Changed() {
				v.Appearance = modes[i]
			}
		}).FillWidth()
		var ids, names, colors []string
		for _, p := range accentPresets {
			ids, names, colors = append(ids, p.id), append(names, p.name), append(colors, p.light[0])
			if c.Theme().Dark {
				colors[len(colors)-1] = p.dark[0]
			}
		}
		chosen := accentFor(v.Accent).id
		swatches(c, "主色", &chosen, ids, names, colors)
		if chosen != accentFor(v.Accent).id {
			v.Accent = chosen
		}
		a.backgroundSettings(c)
	})
	group(c, "窗口", func() {
		if a.TrayAvailable {
			wait := "\n重启应用后生效"
			minimize := "最小化时隐藏至系统托盘"
			if a.settings.trayRestart && v.MinimizeToTray {
				minimize += wait
			}
			switchField(c, "最小化到托盘", &v.MinimizeToTray, minimize)
			help := "关闭主窗口时隐藏至托盘，保持后台连接；可通过托盘菜单退出"
			if osName == "linux" { // some desktops show no tray icons: opening the app again is the way back
				help += "\n若桌面环境无托盘图标，重新启动应用即可唤出窗口"
			}
			if a.settings.trayRestart && v.CloseToTray {
				help += wait
			}
			switchField(c, "关闭窗口时最小化到托盘", &v.CloseToTray, help)
		}
		confirm := !v.NoCloseConfirm
		closing := ui.Field(c, "关闭窗口时确认", func() {
			if ui.Switch(c, &confirm).Label("关闭窗口时确认").Changed() {
				v.NoCloseConfirm = !confirm
			}
		}).FillWidth()
		if a.TrayAvailable && v.CloseToTray { // closing no longer closes anything: this guards quitting
			closing.Description("开启「关闭窗口时最小化到托盘」后，此项仅在退出应用时生效")
		}
		tabConfirm := !v.NoTabConfirm
		if switchField(c, "关闭标签时确认", &tabConfirm, "关闭活动中的远程连接标签前提示确认") {
			v.NoTabConfirm = !tabConfirm
		}
		switchField(c, "启动时恢复标签", &v.RestoreTabs, "启动时自动恢复上次未关闭的会话标签")
		switchField(c, "左栏默认折叠", &v.FoldLeft, "启动时默认折叠，关闭则记住上次状态")
		switchField(c, "底部工作区默认折叠", &v.FoldBench, "启动时默认折叠，关闭则记住上次状态")
	})
	actions(c, func() {
		if ui.Button(c, "恢复默认设置…").Clicked() {
			a.confirmDanger("恢复默认设置", "所有偏好设置将恢复为默认值，主机与密钥数据不受影响。", "恢复默认", func() { a.settings.load(model.DefaultPreferences()) })
		}
	})
}

// backgroundSettings is the picture behind the main window and how opaque the panels stay over it.
func (a *App) backgroundSettings(c *ui.Context) {
	t := c.Theme()
	v := &a.settings.draft
	bmp := a.backdropBitmap()
	ui.Field(c, "背景图", func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(10).AlignItems(ui.Center).Children(func() {
			text, color := "未设置", t.TextMuted
			if bmp != nil {
				ui.Image(c, bmp).Size(72, 44).Fit(ui.Cover).Radius(6).Shrink(0).Label("背景图预览")
				text, color = "已设置", t.Text
			}
			ui.Text(c, text).Grow(1).MinWidth(0).TextColor(color).SingleLine()
			if bmp != nil && ghost(c, "清除", "").Label("清除背景图").Clicked() {
				a.later(a.clearBackground)
			}
			if ui.Button(c, "选择图片…").Label("选择背景图").Clicked() {
				a.pick(FilePick{Title: "选择背景图", Images: true}, func(p []string) {
					a.inWindow(settingsWindow, func() { a.chooseBackground(p[0]) })
					if a.wakeSettings != nil {
						a.wakeSettings()
					}
				})
			}
		})
	}).Description("支持 PNG、JPEG、GIF、WebP、BMP 格式").FillWidth()
	ui.Field(c, "界面不透明度", func() {
		ui.Row(c).Grow(1).MinWidth(0).Gap(10).AlignItems(ui.Center).Disabled(bmp == nil).Children(func() {
			o := float64(v.BackgroundOpacity)
			slider := ui.Slider(c, &o, model.BackgroundOpacityMin, model.BackgroundOpacityMax).Step(1).Label("界面不透明度").Grow(1)
			if trackClick(c, slider, &o, model.BackgroundOpacityMin, model.BackgroundOpacityMax) || slider.Changed() {
				v.BackgroundOpacity = int(math.Round(o))
			}
			ui.Text(c, fmt.Sprintf("%d%%", v.BackgroundOpacity)).Font("monospace").FontSize(12).Width(40).SingleLine()
		})
	}).Description("调节面板与终端背景的不透明度").FillWidth()
}

// trackClick moves a slider to where its track was clicked. The slider follows a press it sees in a
// build; a quick click whose press and release land between two frames (as on GTK) it never sees.
// The knob takes half its width of padding on either side, as ui.Slider lays it out.
func trackClick(c *ui.Context, s ui.Element, value *float64, lo, hi float64) bool {
	x, _, over := s.PointerPosition()
	if !s.Clicked() || !over {
		return false
	}
	pad := c.Theme().Space(5) / 2
	w := s.Bounds().W - 2*pad
	if w <= 0 {
		return false
	}
	f := float64(max(0, min(1, (x-pad)/w)))
	v := math.Round(lo + f*(hi-lo))
	if v == *value {
		return false
	}
	*value = v
	return true
}

func (a *App) transferSettings(c *ui.Context) {
	v := &a.settings.draft
	group(c, "", func() {
		a.localPath(c, "默认下载目录", "", &v.DownloadDir, FilePick{Directory: true})
		a.settings.helped(field(c, "默认上传目录", &v.UploadDir), "默认上传目录", "SFTP 面板「前往默认上传目录」的目标路径")
	})
}

func (a *App) editSettings(c *ui.Context) {
	v := &a.settings.draft
	group(c, "", func() {
		a.localPath(c, "外部编辑器", "系统文本编辑器", &v.EditorCommand, FilePick{DefaultPath: programDir(false)}).Description("用于「远程编辑」，本地保存后自动上传至服务器")
		help := "多个参数以空格分隔，如 --wait"
		if v.EditorCommand == "" {
			help = "指定外部编辑器后生效，如 --wait"
		}
		a.settings.helped(field(c, "外部编辑器参数", &v.EditorArgs), "外部编辑器参数", help)
	})
}

func (a *App) terminalSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	group(c, "字体", func() {
		s.helped(field(c, "字体", &v.FontFamily), "字体", "留空使用系统等宽字体")
		s.helped(field(c, "字号", &s.size), "字号", "10–24")
		s.helped(field(c, "行高", &s.lineHeight), "行高", "1–2")
	})
	group(c, "配色", func() {
		choice(c, "配色方案", &v.TerminalTheme, []string{"跟随外观", "Default", "Dracula", "Solarized Dark", "Gruvbox Dark", "Nord", "自定义"})
		if v.TerminalTheme == "自定义" {
			colorField(c, "背景色", &v.Background)
			colorField(c, "前景色", &v.Foreground)
		}
	})
	group(c, "光标与缓冲", func() {
		cursors := []string{"block", "bar", "underline"}
		i := max(0, indexOf(cursors, v.Cursor))
		ui.Field(c, "光标样式", func() {
			if ui.Segmented(c, &i, "方块", "竖线", "下划线").Label("光标样式").AlignSelf(ui.Start).Changed() {
				v.Cursor = cursors[i]
			}
		}).Description("新会话生效").FillWidth()
		toggle(c, "光标闪烁", &v.CursorBlink)
		s.helped(field(c, "滚动缓冲（MiB）", &s.scrollback), "滚动缓冲（MiB）", "1–256，新会话生效")
	})
	group(c, "行为", func() {
		ui.Field(c, "本地终端标签跟随程序标题", func() { ui.Switch(c, &v.TitleUpdates).Label("本地终端标签跟随程序标题") }).Description("允许本地终端根据运行程序动态更新标签标题").FillWidth()
		toggle(c, "响铃与通知", &v.Notifications)
		toggle(c, "打开链接前确认", &v.HyperlinkConfirm)
		switchField(c, "允许服务器写入剪贴板", &v.ClipboardWrite, "新会话生效")
		switchField(c, "服务器读取剪贴板时询问", &v.ClipboardReadAsk, "新会话生效")
	})
	group(c, "Shell 集成", func() {
		modes := []string{"", "manual", "off"}
		i := max(0, indexOf(modes, v.ShellIntegration)) // "auto", as 2.0 betas saved it, is 自动 too
		ui.Field(c, "目录跟踪", func() {
			if ui.Segmented(c, &i, "自动", "手动", "关闭").Label("目录跟踪").AlignSelf(ui.Start).Changed() {
				v.ShellIntegration = modes[i]
			}
		}).Description([]string{
			"连接时自动配置 bash / zsh 目录跟踪，使 SFTP 跟随终端当前目录",
			"不修改远端配置；可按需在命令面板执行「让文件面板跟随终端目录」",
			"禁用终端目录跟踪",
		}[i]).FillWidth()
	})
	a.sshSettings(c)
}

// switchField is a switch with its help text under it, as the other fields have theirs; it reports a change.
func switchField(c *ui.Context, label string, on *bool, help string) bool {
	changed := false
	ui.Field(c, label, func() { changed = ui.Switch(c, on).Label(label).Changed() }).Description(help).FillWidth()
	return changed
}

// colorField edits a #rrggbb preference with a color well.
func colorField(c *ui.Context, label string, hex *string) {
	color := ui.Hex(*hex)
	ui.Field(c, label, func() {
		if ui.ColorWell(c, &color).Label(label).Changed() {
			*hex = fmt.Sprintf("#%02x%02x%02x", color.R, color.G, color.B)
		}
	}).FillWidth()
}

// sshSettings are the terminal page's connection groups.
func (a *App) sshSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	group(c, "SSH 心跳", func() {
		toggle(c, "默认发送心跳", &v.KeepaliveEnabled)
		s.helped(field(c, "默认间隔（秒）", &s.keepalive), "默认间隔（秒）", "5–600 秒，新会话生效")
	})
	group(c, "密钥、代理与凭据", func() {
		ui.Field(c, "连接管理器", func() {
			ui.Row(c).Grow(1).Gap(8).Wrap().Children(func() {
				for _, v := range []struct {
					label string
					page  int
				}{{"管理密钥", managerKeys}, {"管理代理", managerProxies}, {"管理凭据", managerCredentials}} {
					if ui.Button(c, v.label).Clicked() {
						a.openManagerPage(v.page)
					}
				}
				if ui.Button(c, "导入导出连接").Clicked() {
					a.openImport("")
				}
			})
		}).Description("在连接管理器中集中管理密钥、代理、凭据及连接导入导出").FillWidth()
	})
	group(c, "本地终端", func() {
		a.localPath(c, "本地 Shell", "系统默认", &v.LocalShell, FilePick{DefaultPath: programDir(true), Hidden: true})
	})
	a.hostKeySettings(c)
}

// programDir is where the settings' program pickers open: where this OS keeps shells or applications.
func programDir(shell bool) string {
	switch {
	case runtime.GOOS == "windows" && shell:
		return `C:\Windows\System32` // a starting point for the panel, not a lookup
	case runtime.GOOS == "windows":
		return `C:\Program Files`
	case shell:
		return "/bin"
	case runtime.GOOS == "darwin":
		return "/Applications"
	}
	return "/usr/bin"
}

const releasesURL = "https://github.com/HynoR/NextShell/releases"

// backupDeviceKey saves the device key backup where the user picks.
func (a *App) backupDeviceKey() {
	a.PickFiles(FilePick{Title: "备份设备密钥", DefaultPath: "~/NextShell 设备密钥.json", Save: true}, func(paths []string) {
		if len(paths) == 1 {
			a.report(a.BackupDeviceKey(paths[0]), "设备密钥已备份")
		}
	})
}

// deviceKeyField is where the device key lives, and the switch that moves it. The default, the
// profile, only keeps the passwords out of plain text; the keychain keeps them from a copy of it.
func (a *App) deviceKeyField(c *ui.Context) {
	inKeychain := a.KeyLocation == "keychain"
	if a.UseKeychain == nil {
		if a.KeyLocation != "" {
			ui.Field(c, "设备密钥", func() { ui.Text(c, "配置文件内") }).Description("保存的密码用它加密，不是明文；但拷走配置文件的人也能解开").FillWidth()
		}
		return
	}
	help := "默认把设备密钥和配置放在一起：密码不是明文，但拷走配置文件就能解开。打开后密钥改存系统钥匙串，单独拷走配置文件解不开"
	if inKeychain {
		help = "设备密钥在系统钥匙串里，单独拷走配置文件解不开保存的密码。换电脑或重置钥匙串后要靠备份才能解开，备份请和配置文件分开存放"
	}
	ui.Field(c, "用系统钥匙串保护", func() {
		ui.Row(c).Grow(1).Gap(8).AlignItems(ui.Center).Children(func() {
			on := inKeychain
			if ui.Switch(c, &on).Label("用系统钥匙串保护").Changed() {
				where, e := a.UseKeychain(on)
				if e == nil {
					a.KeyLocation = where
				}
				ok := "设备密钥已移回配置文件"
				if on {
					ok = "设备密钥已移到系统钥匙串，建议备份一份"
				}
				a.report(e, ok)
			}
			ui.Spacer(c)
			if inKeychain && a.BackupDeviceKey != nil && a.PickFiles != nil && ui.Button(c, "备份…").Clicked() {
				a.backupDeviceKey()
			}
		})
	}).Description(help).FillWidth()
}

func (a *App) aboutSettings(c *ui.Context) {
	group(c, "", func() {
		ui.Text(c, "NextShell 2").FontSize(16).Bold()
		muted(c, "原生 SSH 终端、文件与监控")
	})
	group(c, "应用", func() {
		ui.Field(c, "版本", func() { ui.Text(c, orDefault(a.Version, "开发版")).Selectable() }).FillWidth()
		if a.ProfilePath != "" {
			ui.Field(c, "配置文件", func() { ui.Text(c, a.ProfilePath).Font("monospace").FontSize(12).Selectable().Grow(1).MinWidth(0) }).Description("本地配置与数据存储路径").FillWidth()
		}
		a.deviceKeyField(c)
		ui.Field(c, "发布页", func() {
			ui.Row(c).Grow(1).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, releasesURL).Font("monospace").FontSize(12).Selectable().Grow(1).MinWidth(0)
				if ui.Button(c, "打开发布页").Clicked() {
					a.report(a.P.OpenURL(releasesURL), "")
				}
			})
		}).Description("前往 GitHub Releases 查看版本更新").FillWidth()
	})
	group(c, "最近操作", func() {
		if len(a.logs) == 0 {
			muted(c, "暂无记录")
		}
		t := c.Theme()
		for i := len(a.logs) - 1; i >= 0; i-- {
			e := a.logs[i]
			ui.Row(c.Key(fmt.Sprint("log-", i))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, e.at.Format("15:04:05")).Font("monospace").FontSize(12).TextColor(t.TextMuted)
				ui.Text(c, e.text).FontSize(12).Selectable().Grow(1).MinWidth(0)
				if e.detail != "" {
					// A link-sized button, so the line is as tall as the others.
					b := ui.ButtonBase(c).Label("查看原始错误").Padding(0, 4).Radius(t.Radius).Children(func() {
						ui.Text(c, "详情").FontSize(12) // the body color, as the activity panel's 详情
					})
					if b.Hovered() {
						b.Background(t.SurfaceHover)
					}
					if b.Clicked() {
						a.dialogs.detail, a.dialogs.detailIn = e.detail, a.view
					}
				}
			})
		}
		if len(a.logs) > 0 {
			actions(c, func() {
				if ui.Button(c, "复制全部").Label("复制全部记录").Clicked() {
					a.copyLog()
				}
			})
		}
	})
}

// hostKeySettings lists the trusted server keys; forgetting one makes the
// next connection ask again.
func (a *App) hostKeySettings(c *ui.Context) {
	t := c.Theme()
	keys, e := a.P.HostKeys()
	group(c, "已信任的主机密钥", func() {
		if e != nil {
			ui.Text(c, e.Error()).TextColor(t.Danger)
		} else if len(keys) == 0 {
			muted(c, "暂无记录。首次连接并信任的主机密钥将显示在此处")
		}
		for _, k := range keys {
			ui.Row(c.Key("hostkey-"+k.Address)).FillWidth().Padding(8).Gap(8).AlignItems(ui.Center).Radius(t.Radius).Border(1, t.Border).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Children(func() {
					ui.Text(c, k.Address).Bold().SingleLine()
					ui.Text(c, k.Fingerprint).Font("monospace").FontSize(11).TextColor(t.TextMuted).SingleLine().Selectable()
				})
				if ghost(c, "移除", "").Label("移除 " + k.Address).Clicked() {
					a.confirmDanger("移除主机密钥", k.Address+"\n移除后，下次连接该主机时将重新询问是否信任。", "移除密钥", func() {
						a.report(a.P.ForgetHostKey(k.Address), "已移除 "+k.Address+" 的主机密钥")
					})
				}
			})
		}
	})
}
