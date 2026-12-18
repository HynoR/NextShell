package appui

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
)

// styleBaseline is how often feature code still writes a style by hand: every file of package appui but the
// kit_*.go ones, which hold the parts of the component library that need the app; package kit is not counted
// (docs/v2/UI-SPEC.md, section 5). The numbers only go down: writing one more fails the test, and so does
// removing one without lowering the number here.
var styleBaseline = map[string]int{
	"颜色字面量 ui.Hex / ui.RGBA": 0,
	"数字圆角 .Radius(n)":        0,
	"数字字号 .FontSize(n)":      0,
	"手拼按钮 ui.ButtonBase":     0,
	"阴影 .Shadow(":            0,
}

var stylePatterns = map[string]*regexp.Regexp{
	"颜色字面量 ui.Hex / ui.RGBA": regexp.MustCompile(`ui\.(Hex|RGBA)\(`),
	"数字圆角 .Radius(n)":        regexp.MustCompile(`\.Radius\(\s*[0-9][0-9.]*\s*\)`),
	"数字字号 .FontSize(n)":      regexp.MustCompile(`\.FontSize\(\s*[0-9][0-9.]*\s*\)`),
	"手拼按钮 ui.ButtonBase":     regexp.MustCompile(`ui\.ButtonBase\(`),
	"阴影 .Shadow(":            regexp.MustCompile(`\.Shadow\(`),
}

// TestStyleBaseline keeps feature code from growing styles of its own.
func TestStyleBaseline(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got, where := map[string]int{}, map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || strings.HasPrefix(f, "kit_") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for name, re := range stylePatterns {
			if n := len(re.FindAll(src, -1)); n > 0 {
				got[name] += n
				where[name] = append(where[name], f)
			}
		}
	}
	for name, want := range styleBaseline {
		switch n := got[name]; {
		case n > want:
			t.Errorf("%s: %d 处，基线是 %d。功能代码不写样式数值：用 kit 包的档位和组件（docs/v2/UI-SPEC.md）。所在文件：%s", name, n, want, strings.Join(where[name], " "))
		case n < want:
			t.Errorf("%s: 只剩 %d 处，请把 kit_test.go 里的基线从 %d 调低到 %d", name, n, want, n)
		}
	}
}

// ComposeSheet lays pictures out in a grid, cols across, on a grey ground.
func ComposeSheet(pics []image.Image, cols int) *image.RGBA {
	const gap = 32
	var w, h int
	for _, p := range pics {
		w, h = max(w, p.Bounds().Dx()), max(h, p.Bounds().Dy())
	}
	rows := (len(pics) + cols - 1) / cols
	sheet := image.NewRGBA(image.Rect(0, 0, gap+cols*(w+gap), gap+rows*(h+gap)))
	draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.RGBA{0x8a, 0x92, 0x9c, 0xff}), image.Point{}, draw.Src)
	for i, p := range pics {
		at := image.Pt(gap+i%cols*(w+gap), gap+i/cols*(h+gap))
		draw.Draw(sheet, p.Bounds().Sub(p.Bounds().Min).Add(at), p, p.Bounds().Min, draw.Src)
	}
	return sheet
}

// WriteSheet writes a sheet as a PNG.
func WriteSheet(t *testing.T, path string, sheet image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, sheet); err != nil {
		t.Fatal(err)
	}
}

// TestKitGallery renders the shared components with every main color, light above dark, into
// $NEXTSHELL_SHOTS/kit-gallery.png: what to compare before and after a component changes.
func TestKitGallery(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("set NEXTSHELL_SHOTS=<dir> to render the component gallery")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var pics []image.Image
	for _, dark := range []bool{false, true} {
		for _, preset := range kit.AccentPresets {
			name, kind, on, off, at, open := "prod-web-01", "密码", true, false, "hosts", true
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(kit.DesignTheme(c.Theme(), "", preset.ID, false))
				th := c.Theme()
				ui.Row(c).Fill().AlignItems(ui.Stretch).Background(th.Background).Children(func() {
					kit.SideColumn(c, 180, th.Surface).Children(func() {
						ui.Sidebar(c, &at, func() {
							ui.SidebarSection(c, "主色 "+preset.Name, nil, func() {
								ui.SidebarItem(c, "hosts", kit.Icons["server"], "全部主机").Children(func() { ui.Badge(c, "8") })
								ui.SidebarItem(c, "star", kit.Icons["star"], "收藏")
								ui.SidebarItem(c, "keys", kit.Icons["keys"], "密钥")
							})
						}).Grow(1).FillWidth()
					})
					ui.Column(c).Grow(1).MinWidth(0).Padding(16).Gap(12).Children(func() {
						ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
							kit.PageTitle(c, "页标题")
							kit.DialogTitle(c, "对话框标题")
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.PrimaryButton(c, "连接")
							ui.Button(c, "编辑…")
							kit.PrimaryButton(c, "保存", true)
							kit.TitleButton(c, "主机", "server")
							kit.FieldButton(c, "搜索").Width(120).Children(func() { kit.Muted(c, "搜索") })
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							kit.Ghost(c, "本地终端", "terminal")
							kit.IconButton(c, "刷新", "refresh")
							kit.DangerButton(c, "删除")
							kit.DangerSecondary(c, "移除")
							kit.TintButton(c, "停止", "停止", th.Danger)
							kit.TintButton(c, "缺少密钥", "缺少密钥", th.Warning)
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							kit.FlatButton(c, "平按钮").Padding(4, 8).Children(func() { ui.Text(c, "flatButton") })
							kit.PlainButton(c, "无底按钮").Children(func() { ui.Text(c, "plainButton") })
							kit.CopyButton(c, "10.0.0.1").Padding(2, 4).Children(func() { kit.Muted(c, "copyButton 10.0.0.1") })
							kit.MiniButton(c, "关闭", "").Children(func() { ui.Icon(c, kit.Icons["close"]).FontSize(kit.IconTiny) })
							kit.StripButton(c, "传输", "transfer", 3, th.Accent, true)
						})
						ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
							kit.Card(c).Grow(1).Basis(0).Padding(kit.RowPadY, kit.CardPadX).Gap(kit.FormGap).Children(func() {
								kit.SectionLabel(c, "卡片 card")
								kit.Field(c, "名称", &name)
								kit.Choice(c, "认证", &kind, []string{"密码", "密钥"})
								kit.Toggle(c, "已打开", &on)
								kit.Toggle(c, "已关闭", &off)
							})
							ui.Column(c).Grow(1).Basis(0).Gap(4).Children(func() {
								kit.RowButton(c, "行按钮").Padding(6, 8).Justify(ui.Start).Children(func() { ui.Text(c, "rowButton") })
								kit.RowButton(c, "选中的行").Padding(6, 8).Justify(ui.Start).Background(th.SurfacePressed).Children(func() { ui.Text(c, "rowButton 选中").TextColor(kit.AccentInk(th)) })
								kit.CardButton(c, "卡片按钮").Height(56).Padding(0, 14).Gap(10).AlignItems(ui.Center).Children(func() {
									kit.Chip(c, "server", th.Accent, 34)
									ui.Text(c, "cardButton").FontWeight(600)
								})
							})
						})
						ui.Row(c).Gap(16).AlignItems(ui.Start).Children(func() {
							kit.Floating(c, ui.Column(c), kit.LiftMenu).Padding(8).Children(func() { kit.Muted(c, "liftMenu") })
							kit.Floating(c, ui.Column(c), kit.LiftPanel).Padding(8).Children(func() { kit.Muted(c, "liftPanel") })
							kit.Floating(c, ui.Column(c), kit.LiftDialog).Padding(8).Children(func() { kit.Muted(c, "liftDialog") })
							kit.Drawer(c, ui.Column(c)).Padding(8).Children(func() { kit.Muted(c, "drawer") })
							ui.Box(c).Size(40, 32).Radius(kit.RadiusSmall).Background(kit.Scrim(th))
							kit.Muted(c, "scrim")
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							kit.HostBar(c, kit.HostPaint("#ef4444", ""))
							kit.MissingKey(c, false, "")
							kit.Count(c, 8, ui.Color{})
							kit.Count(c, 2, th.Danger)
							kit.StatusPill(c, "已连接", th.Success)
							kit.Dot(c, th.Success)
							kit.Pill(c, "已连接", th.Success)
							kit.Pill(c, "警告", th.Warning)
							kit.Pill(c, "失败", th.Danger)
							kit.CachedChip(c)
							kit.ReadOnlyTag(c)
							kit.Muted(c, "次要文字")
						})
					})
					galleryStructure(c, th, &open)
				})
			}, 1340, 720)
			tt.SetDark(dark)
			tt.Frame()
			tt.Frame()
			img := tt.Image()
			keep := image.NewRGBA(img.Bounds())
			draw.Draw(keep, keep.Bounds(), img, img.Bounds().Min, draw.Src)
			pics = append(pics, keep)
		}
	}
	WriteSheet(t, filepath.Join(dir, "kit-gallery.png"), ComposeSheet(pics, len(kit.AccentPresets)))
}

// galleryStructure shows the structure of a window (kit/structure.go): its title strip, toolbars, a panel's
// header, a folding section, banners, the empty, waiting and failed states, and a chosen row.
func galleryStructure(c *ui.Context, th *ui.Theme, open *bool) {
	ui.Column(c).Width(420).FillHeight().Shrink(0).Background(kit.ContentFill(th)).BorderColor(th.Border).BorderWidth(0, 0, 0, 1).Children(func() {
		kit.WindowBar(c, kit.FrameFill(th)).Children(func() { kit.Muted(c, "windowBar") })
		kit.PageToolbar(c, kit.BarFill(th)).Children(func() {
			ui.PrimaryButton(c, "+ 新建")
			kit.Muted(c, "pageToolbar")
		})
		kit.PanelHeader(c, kit.ContentFill(th)).Children(func() {
			kit.PanelTitle(c, "panelHeader")
			kit.IconButton(c, "关闭", "close")
		})
		kit.PanelToolbar(c).Children(func() {
			kit.IconButton(c, "刷新", "refresh")
			kit.IconButton(c, "上级目录", "up")
			kit.Muted(c, "panelToolbar")
		})
		kit.EdgeBanner(c, kit.ToneInfo, "edgeBanner 信息", kit.EdgeBelow, nil)
		kit.EdgeBanner(c, kit.ToneWarning, "edgeBanner 警告", kit.EdgeBelow, func() { ui.Button(c, "重新连接") })
		ui.Column(c).FillWidth().Padding(8, 12).Gap(8).Children(func() {
			kit.SectionToggle(c, "sectionToggle", open, func() { kit.Count(c, 3, th.Warning) }, nil, func() {
				kit.NoMatch(c, "noMatch：没有匹配的片段")
				row := kit.RowButton(c, "选中").Padding(6, 8).Children(func() { ui.Text(c, "selectedRow 有焦点") })
				kit.SelectedRow(th, row, true)
				row = kit.RowButton(c, "选中无焦点").Padding(6, 8).Children(func() { ui.Text(c, "selectedRow 无焦点") })
				kit.SelectedRow(th, row, false)
			})
			kit.Banner(c, kit.ToneDanger, "banner 失败", func() { ui.Button(c, "查看") })
			kit.Banner(c, kit.ToneWarning, "banner 警告", nil)
			ui.Row(c).FillWidth().Gap(8).Children(func() {
				kit.CodeBox(c).Grow(1).Basis(0).Children(func() {
					ui.Text(c, "codeBox").Font("monospace").FontSize(kit.FontSmall)
				})
				kit.CodeBoxTone(c, kit.ToneDanger).Grow(1).Basis(0).Children(func() {
					ui.Text(c, "codeBoxTone 危险").Font("monospace").FontSize(kit.FontSmall).TextColor(th.Danger)
				})
			})
		})
		ui.Row(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).Grow(1).Basis(0).FillHeight().Children(func() {
				kit.EmptyStateWith(c, "trash", "emptyState", "说明文字", func() { ui.Button(c, "操作") })
			})
			ui.Column(c).Grow(1).Basis(0).FillHeight().Children(func() {
				kit.LoadError(c, "loadError", "原因", "", func() { ui.Button(c, "重试") })
			})
		})
	})
}
