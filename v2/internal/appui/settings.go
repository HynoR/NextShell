package appui

import (
	"fmt"
	"math"
	"reflect"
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

// settingsSections follow the 1.x settings; draw builds the page.
var settingsSections = []struct {
	id, icon string
	draw     func(*App, *ui.Context)
}{
	{"窗口行为", "panel-left", (*App).windowSettings}, {"文件传输", "transfer", (*App).transferSettings},
	{"远程编辑", "edit", (*App).editSettings}, {"终端", "terminal", (*App).terminalSettings},
	{"网络工具", "diagnostics", (*App).diagnosticSettings}, {"云同步", "cloud", (*App).cloudSettings},
	{"回收站", "trash", (*App).trashSettings}, {"Agent", "agent", (*App).agentSettings}, {"关于", "info", (*App).aboutSettings},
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
		fail("远程编辑", "外部编辑器参数", "引号没有闭合")
	}
	// ponytail: anything else that Validate refuses has no field to blame, so nothing is saved until it is fixed.
	if err := p.Validate(); err != nil {
		fail("", "", err.Error())
		return saved, bad
	}
	return p, bad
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
			ui.Text(c, msg).FontSize(FontBody).TextColor(t.Danger).Grow(1).MinWidth(0)
			if v.page != "" && ui.Button(c, "查看").Label("查看 "+v.field).Clicked() {
				s.section = v.page
			}
		})
	}
}
func (s *settingsState) handle(a *App, e Event) {
	d := &a.hosts.records.data
	if e.Import != nil && !d.answered() { // a stale preview: a newer one will answer
		d.preview, d.importOpen, d.err = e.Import, true, ""
		a.openManager()
	}
	if strings.HasPrefix(e.Message, "已导入 ") {
		if !d.answered() {
			d.preview, d.importOpen = nil, false
		}
		if n := (treeNode{hostNode, e.Imported}); a.hosts.tree.has(n) && !a.hosts.editor.open {
			// Many hosts start in closed folders: show where these went.
			for up := a.hosts.tree.parent[n]; up.kind == folderNode; up = a.hosts.tree.parent[up] {
				n = up
			}
			a.hosts.page = managerHosts
			a.showNode(n)
		}
		if len(e.NeedLogin) > 0 {
			// One step to make them usable: FinalShell keeps its keys apart, and some hosts come without
			// a saved password. a.Data is reloaded by then, so the dialog finds the new hosts.
			a.later(func() { a.openBatch("已导入但缺少密码或密钥", e.NeedLogin, "") })
		}
	}
	if strings.Contains(e.Message, "动态口令") {
		s.cloud.needOTP = true
	}
	if c := e.SyncCert; c != nil || (s.cloud.reading && e.Message != "") {
		s.cloud.reading = false
	}
	// Only for the address still typed and while 使用自签名证书 is still on: a late answer must not fill a
	// hidden pin that sign-in would then send unseen.
	if c := e.SyncCert; c != nil && s.cloud.advanced && strings.TrimSpace(s.cloud.server) == c.Server {
		if c.Trusted {
			s.cloud.advanced, s.cloud.pin, s.cloud.pinRead = false, "", ""
			a.toast("该服务器的证书受系统信任，无需填写证书指纹")
		} else {
			s.cloud.pin, s.cloud.pinRead = c.Fingerprint, c.Server
		}
	}
}

// terminalPalettes are the background and foreground of the built-in terminal themes.
var terminalPalettes = map[string][2]string{
	"Default":        {"#000000", "#d8eaff"},
	"Dracula":        {"#282a36", "#f8f8f2"},
	"Solarized Dark": {"#002b36", "#93a1a1"},
	"Gruvbox Dark":   {"#282828", "#ebdbb2"},
	"Nord":           {"#2e3440", "#d8dee9"},
}

// followThemes are the terminal themes of "跟随外观" for each main color: the cursor and the selection are
// the main color's. Made once, so that a caller asking every frame gets the same themes.
var followThemes = func() map[string][2]*terminal.Theme {
	m := map[string][2]*terminal.Theme{}
	for _, p := range accentPresets {
		l, d := *terminalLight, *terminalDark
		l.Cursor, d.Cursor = ui.Hex(p.light[0]), ui.Hex(p.dark[0])
		l.Selection, d.Selection = l.Cursor.Alpha(.2).Over(l.Background), d.Cursor.Alpha(.3).Over(d.Background)
		m[p.id] = [2]*terminal.Theme{&l, &d}
	}
	return m
}()

// TerminalThemes uses official terminal palettes and preserves ANSI colors.
func TerminalThemes(v model.Preferences) (*terminal.Theme, *terminal.Theme) {
	if v.TerminalTheme == "跟随外观" {
		p := followThemes[accentFor(v.Accent).id]
		return p[0], p[1]
	}
	bg, fg := v.Background, v.Foreground
	if p, ok := terminalPalettes[v.TerminalTheme]; ok {
		bg, fg = p[0], p[1]
	}
	t := *terminalDark
	t.Background = ui.Hex(bg)
	t.Foreground = ui.Hex(fg)
	t.Cursor = t.Foreground
	t.CursorText = t.Background
	return &t, &t
}

// savePreferences saves p and puts into the settings window's draft only the fields that differ from the
// saved preferences (the window saves its draft whole, which would undo them otherwise). Other draft fields
// may hold text the user is still typing; replacing the whole draft would throw that away.
func (a *App) savePreferences(p model.Preferences) {
	old := a.Prefs
	if !a.applyPreferences(p) {
		return
	}
	draft, before, after := reflect.ValueOf(&a.settings.draft).Elem(), reflect.ValueOf(old), reflect.ValueOf(p)
	for i := range after.NumField() {
		if !reflect.DeepEqual(before.Field(i).Interface(), after.Field(i).Interface()) {
			draft.Field(i).Set(after.Field(i))
		}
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
	call(a.PreferencesChanged)
	l, d := TerminalThemes(p)
	for _, s := range a.Tabs {
		s.Terminal.SetTheme(l, d)
	}
	for _, wake := range []func(){a.wakeMain, a.wakeManager, a.wakeEditor} { // the main color and appearance apply at once
		call(wake)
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
				ui.Text(c, s.section).FontSize(FontTitle).Bold()
				a.problemsView(c)
				ui.Column(c).FillWidth().Gap(SectionGap).Children(func() { a.settingsSection(c) })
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
	a.wake()
}

func (a *App) settingsSection(c *ui.Context) {
	if a.settings.section != "Agent" {
		// A shown token is hidden again once the page is left: 显示 is for this look, not the session.
		a.settings.agent.token, a.settings.agent.showToken = "", false
	}
	for _, v := range settingsSections {
		if v.id == a.settings.section {
			v.draw(a, c)
			return
		}
	}
	a.aboutSettings(c)
}

func (a *App) windowSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	t := c.Theme()
	a.section(c, "外观", "", func(k *settingsCard) {
		modes := []string{"跟随系统", "浅色", "深色"}
		i := max(0, slices.Index(modes, v.Appearance))
		if k.segRow("主题", hint{}, &i, modes...) {
			v.Appearance = modes[i]
		}
		var ids, names, colors []string
		for _, p := range accentPresets {
			ids, names, colors = append(ids, p.id), append(names, p.name), append(colors, p.light[0])
			if t.Dark {
				colors[len(colors)-1] = p.dark[0]
			}
		}
		chosen := accentFor(v.Accent).id
		k.row("主色", hint{}, func() ui.Element { return swatchGroup(c, "主色", &chosen, ids, names, colors) })
		if chosen != accentFor(v.Accent).id {
			v.Accent = chosen
		}
		a.backgroundRows(k)
	})
	a.section(c, "关闭与退出", "", func(k *settingsCard) {
		// trayRow is a tray switch, with a pill while it waits for a restart.
		trayRow := func(label string, h hint, on *bool) {
			k.row(label, h, func() ui.Element {
				if s.trayRestart && *on {
					pill(c, "重启 NextShell 后生效", t.Warning)
				}
				return ui.Switch(c, on).Label(label)
			})
		}
		if a.TrayAvailable {
			h := help("保持后台连接，可从托盘菜单退出")
			if osName == "linux" { // some desktops show no tray icons: opening the app again is the way back
				h = help("保持后台连接。桌面环境没有托盘图标时，再次启动 NextShell 即可打开窗口")
			}
			trayRow("关闭窗口时最小化到托盘", h, &v.CloseToTray)
			trayRow("最小化到托盘", hint{}, &v.MinimizeToTray)
		}
		var closing hint
		if a.TrayAvailable && v.CloseToTray { // closing no longer closes anything: this guards quitting
			closing = help("仅在退出 NextShell 时询问")
		}
		confirm := !v.NoCloseConfirm
		if k.switchRow("关闭窗口时确认", closing, &confirm) {
			v.NoCloseConfirm = !confirm
		}
		tabConfirm := !v.NoTabConfirm
		if k.switchRow("关闭标签页时确认", help("仅对已连接的标签页询问"), &tabConfirm) {
			v.NoTabConfirm = !tabConfirm
		}
	})
	a.section(c, "启动", "折叠项未开启时，沿用上次的折叠状态", func(k *settingsCard) {
		k.switchRow("启动时恢复标签页", hint{}, &v.RestoreTabs)
		k.switchRow("左栏默认折叠", hint{}, &v.FoldLeft)
		k.switchRow("底部工作区默认折叠", hint{}, &v.FoldBench)
	})
}

// backgroundRows are the picture behind the main window and, once there is one, how opaque the panels stay over it.
func (a *App) backgroundRows(k *settingsCard) {
	c := k.c
	v := &a.settings.draft
	bmp := a.backdropBitmap()
	k.valueRow("背景图", hint{}, func() {
		if bmp != nil {
			ui.Image(c, bmp).Size(64, 40).Fit(ui.Cover).Radius(c.Theme().Radius).Shrink(0).Label("背景图预览")
		}
		if ui.Button(c, "选择图片…").Label("选择背景图").Tooltip("支持 PNG、JPEG、GIF、WebP、BMP").Clicked() {
			a.pick(FilePick{Title: "选择背景图", Images: true}, func(p []string) {
				a.inWindow(settingsWindow, func() { a.chooseBackground(p[0]) })
				call(a.wakeSettings)
			})
		}
		if bmp != nil && ghost(c, "清除", "").Label("清除背景图").Clicked() {
			a.later(func() { a.setBackground("", nil) })
		}
	})
	if bmp == nil {
		return
	}
	k.row("界面不透明度", hint{}, func() ui.Element {
		o := float64(v.BackgroundOpacity)
		slider := ui.Slider(c, &o, model.BackgroundOpacityMin, model.BackgroundOpacityMax).Step(1).Label("界面不透明度").Width(200)
		if trackClick(c, slider, &o, model.BackgroundOpacityMin, model.BackgroundOpacityMax) || slider.Changed() {
			v.BackgroundOpacity = int(math.Round(o))
		}
		ui.Text(c, fmt.Sprintf("%d%%", v.BackgroundOpacity)).Font("monospace").FontSize(FontSmall).Width(40).SingleLine()
		return slider
	})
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
	s := &a.settings
	v := &s.draft
	a.section(c, "传输位置", "", func(k *settingsCard) {
		k.pathRow("默认下载目录", help("本地文件夹"), "", &v.DownloadDir, FilePick{Directory: true})
		k.textRow("默认上传目录", s.hintFor("默认上传目录", help("主机上的路径")), &v.UploadDir, CtrlWide).
			Tooltip("SFTP 面板的「前往默认上传目录」打开这个目录")
	})
}

func (a *App) editSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	a.section(c, "编辑器", "SFTP 面板的「远程编辑」用它打开文件，保存后自动上传", func(k *settingsCard) {
		k.pathRow("外部编辑器", hint{}, "系统文本编辑器", &v.EditorCommand, FilePick{DefaultPath: programDir(false)})
		var h hint // the example is the placeholder
		if v.EditorCommand == "" {
			h = help("指定编辑器后生效")
		}
		k.textRow("外部编辑器参数", s.hintFor("外部编辑器参数", h), &v.EditorArgs, CtrlWide).Placeholder("--wait")
	})
}

func (a *App) terminalSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	a.section(c, "字体与配色", "", func(k *settingsCard) {
		k.textRow("字体", s.hintFor("字体", hint{}), &v.FontFamily, CtrlWide).Placeholder("系统等宽字体")
		k.textRow("字号", s.hintFor("字号", hint{}), &s.size, CtrlShort)
		k.textRow("行高", s.hintFor("行高", hint{}), &s.lineHeight, CtrlShort)
		k.selectRow("配色方案", hint{}, &v.TerminalTheme, []string{"跟随外观", "Default", "Dracula", "Solarized Dark", "Gruvbox Dark", "Nord", "自定义"})
		if v.TerminalTheme == "自定义" {
			k.colorRow("背景色", &v.Background)
			k.colorRow("前景色", &v.Foreground)
		}
	})
	a.sectionWith(c, "光标与滚动", "", newSessions(c, "仅对新会话生效"), func(k *settingsCard) {
		cursors := []string{"block", "bar", "underline"}
		i := max(0, slices.Index(cursors, v.Cursor))
		if k.segRow("光标样式", hint{}, &i, "方块", "竖线", "下划线") {
			v.Cursor = cursors[i]
		}
		k.switchRow("光标闪烁", hint{}, &v.CursorBlink)
		k.textRow("滚动缓冲（MiB）", s.hintFor("滚动缓冲（MiB）", hint{}), &s.scrollback, CtrlShort)
	})
	a.section(c, "交互", "", func(k *settingsCard) {
		k.switchRow("响铃与通知", hint{}, &v.Notifications)
		k.switchRow("打开链接前确认", hint{}, &v.HyperlinkConfirm)
	})
	a.sectionWith(c, "剪贴板", "", newSessions(c, "仅对新会话生效"), func(k *settingsCard) {
		k.switchRow("允许主机写入剪贴板", hint{}, &v.ClipboardWrite)
		read := 0
		if v.ClipboardReadAsk {
			read = 1
		}
		if k.segRow("主机读取剪贴板", hint{}, &read, "拒绝", "每次询问") {
			v.ClipboardReadAsk = read == 1
		}
	})
	a.section(c, "Shell 集成", "", func(k *settingsCard) {
		modes := []string{"", "manual", "off"}
		i := max(0, slices.Index(modes, v.ShellIntegration)) // "auto", as 2.0 betas saved it, is 自动 too
		h := []hint{
			help("连接时为 bash / zsh 配置，SFTP 面板跟随终端目录"),
			help("需要时在命令面板执行「让 SFTP 面板跟随终端目录」"),
			{},
		}[i]
		if k.segRow("目录跟踪", h, &i, "自动", "手动", "关闭") {
			v.ShellIntegration = modes[i]
		}
	})
	a.sshSettings(c)
}

// newSessions is the short caveat at the right end of a card's title: said beside each card it applies to,
// not under it as a sentence.
func newSessions(c *ui.Context, text string) func() {
	return func() { ui.Text(c, text).FontSize(FontSmall).TextColor(c.Theme().TextMuted).SingleLine() }
}

// sshSettings are the terminal page's connection cards.
func (a *App) sshSettings(c *ui.Context) {
	s := &a.settings
	v := &s.draft
	a.sectionWith(c, "SSH 心跳", "", newSessions(c, "仅对新会话生效"), func(k *settingsCard) {
		k.switchRow("默认发送心跳", help("主机未单独设置时使用"), &v.KeepaliveEnabled)
		k.textRow("默认间隔（秒）", s.hintFor("默认间隔（秒）", hint{}), &s.keepalive, CtrlShort)
	})
	a.section(c, "本地终端", "", func(k *settingsCard) {
		k.pathRow("本地 Shell", hint{}, "系统默认", &v.LocalShell, FilePick{DefaultPath: programDir(true), Hidden: true})
		k.switchRow("标签页跟随程序标题", hint{}, &v.TitleUpdates)
	})
	a.section(c, "连接管理器", "", func(k *settingsCard) {
		for _, v := range []struct {
			label string
			page  int
		}{{"管理密钥", managerKeys}, {"管理代理", managerProxies}, {"管理凭据", managerCredentials}} {
			if k.link(v.label) {
				a.openManagerPage(v.page)
			}
		}
		if k.link("导入导出主机") {
			a.openImport("")
		}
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

// deviceKeyField is the 安全 card: where the device key lives, and the switch that moves it. The default, the
// profile, only keeps the passwords out of plain text; the keychain keeps them from a copy of it.
func (a *App) deviceKeyField(c *ui.Context) {
	if a.UseKeychain == nil && a.KeyLocation == "" {
		return
	}
	inKeychain := a.KeyLocation == "keychain"
	a.section(c, "安全", "", func(k *settingsCard) {
		if a.UseKeychain == nil {
			k.valueRow("设备密钥", help("密码已加密，但持有配置文件即可解密"), func() {
				ui.Text(c, "存于配置文件").FontSize(FontBody)
			})
			return
		}
		h := help("开启后，只复制配置文件无法解密已保存的密码")
		if inKeychain {
			h = help("更换电脑或重置钥匙串后，须用备份恢复")
		}
		on := inKeychain
		if k.switchRow("用系统钥匙串保护", h, &on) {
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
		if inKeychain && a.BackupDeviceKey != nil && a.PickFiles != nil {
			k.valueRow("备份设备密钥", help("与配置文件分开存放"), func() {
				if ui.Button(c, "备份…").Clicked() {
					a.PickFiles(FilePick{Title: "备份设备密钥", DefaultPath: "~/NextShell 设备密钥.json", Save: true}, func(paths []string) {
						if len(paths) == 1 {
							a.report(a.BackupDeviceKey(paths[0]), "设备密钥已备份")
						}
					})
				}
			})
		}
	})
}

func (a *App) aboutSettings(c *ui.Context) {
	t := c.Theme()
	version := orDefault(a.Version, "开发版")
	// Each fact once: the version in its row, not also in a badge; the release page as a row with its
	// button, not also in the header.
	a.section(c, "", "", func(k *settingsCard) {
		k.item("about-head", func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Padding(4, 0).Children(func() {
				ui.Text(c, "NextShell 2").FontSize(FontDialog).Bold()
				muted(c, "原生 SSH 终端、文件与监控")
			})
		})
	})
	a.section(c, "应用", "", func(k *settingsCard) {
		// The values in one style: mono, muted, selectable; set at the right of a box as wide as the inputs,
		// so a shortened one still ends where the other rows' controls do.
		value := func(s string) ui.Element {
			return ui.Text(c, s).Font("monospace").FontSize(FontSmall).TextColor(t.TextMuted).SingleLine().TruncateMiddle().
				Width(CtrlWide).TextAlign(ui.End).Selectable().Tooltip(s)
		}
		k.valueRow("版本", hint{}, func() {
			value(version)
		})
		if a.ProfilePath != "" {
			k.valueRow("配置文件", hint{}, func() {
				value(a.ProfilePath)
			})
		}
		// The button says where it goes; the address is on its tooltip, not printed beside it.
		k.valueRow("发布页", hint{}, func() {
			if ui.Button(c, "打开发布页").Tooltip(releasesURL).Clicked() {
				a.report(a.P.OpenURL(releasesURL), "")
			}
		})
	})
	a.deviceKeyField(c)
	a.recentLog(c)
	a.section(c, "重置", "", func(k *settingsCard) {
		k.valueRow("全部设置", help("所有页面恢复默认设置，主机与密钥不受影响"), func() {
			if dangerSecondary(c, "恢复默认设置…").Clicked() {
				a.confirmDanger("恢复默认设置", "所有设置会恢复为默认值，主机与密钥数据不受影响。", "恢复默认", func() { a.settings.load(model.DefaultPreferences()) })
			}
		})
	})
}

// recentLog is 关于 › 最近操作, drawn only once something happened.
func (a *App) recentLog(c *ui.Context) {
	t := c.Theme()
	if len(a.logs) == 0 {
		return
	}
	trailing := func() {
		pill(c, fmt.Sprint(len(a.logs)), t.TextMuted)
		if rowEnd(ghost(c, "复制全部", "").Label("复制全部记录")).Clicked() {
			a.copyLog()
		}
	}
	a.sectionWith(c, "最近操作", "", trailing, func(k *settingsCard) {
		for i := len(a.logs) - 1; i >= 0; i-- {
			e := a.logs[i]
			k.item(fmt.Sprint("log-", i), func() {
				ui.Text(c, e.at.Format("15:04:05")).Font("monospace").FontSize(FontCaption).TextColor(t.TextMuted).Width(64).Shrink(0).SingleLine()
				ui.Text(c, e.text).FontSize(FontSmall).Selectable().Grow(1).MinWidth(0)
				if e.detail != "" {
					// A link-sized button, so the line is as tall as the others.
					b := flatButton(c, "查看原始错误").Padding(0, 4).Radius(t.Radius).Shrink(0).Children(func() {
						ui.Text(c, "详情").FontSize(FontSmall) // the body color, as the activity panel's 详情
					})
					if b.Clicked() {
						a.dialogs.detail, a.dialogs.detailIn = e.detail, a.view
					}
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
	var trailing func()
	if e == nil && len(keys) > 0 {
		trailing = func() { pill(c, fmt.Sprint(len(keys)), t.TextMuted) }
	}
	a.sectionWith(c, "已信任的主机密钥", "", trailing, func(k *settingsCard) {
		if e != nil {
			k.empty(e.Error(), t.Danger)
			return
		}
		if len(keys) == 0 {
			k.empty("首次连接并信任的主机密钥将显示在此处", t.TextMuted)
		}
		for _, hk := range keys {
			k.item("hostkey-"+hk.Address, func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, hk.Address).FontSize(FontBody).FontWeight(600).SingleLine()
					ui.Text(c, hk.Fingerprint).Font("monospace").FontSize(FontCaption).TextColor(t.TextMuted).SingleLine().Selectable().Tooltip(hk.Fingerprint)
				})
				if dangerGhost(c, "移除").Label("移除 " + hk.Address).Clicked() {
					a.confirmDanger("移除主机密钥", hk.Address+"\n移除后，下次连接该主机时会重新询问是否信任。", "移除", func() {
						a.report(a.P.ForgetHostKey(hk.Address), "已移除 "+hk.Address+" 的主机密钥")
					})
				}
			})
		}
	})
}
