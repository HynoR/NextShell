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
)

// styleBaseline is how often code outside the design file and the kit files still writes a style by hand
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
		if strings.HasSuffix(f, "_test.go") || f == "design.go" || strings.HasPrefix(f, "kit") {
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
			t.Errorf("%s: %d 处，基线是 %d。功能代码不写样式数值：用 design.go 的档位和组件库（docs/v2/UI-SPEC.md）。所在文件：%s", name, n, want, strings.Join(where[name], " "))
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
		for _, preset := range accentPresets {
			name, kind, on, off, at := "prod-web-01", "密码", true, false, "hosts"
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(designTheme(c.Theme(), "", preset.id, false))
				th := c.Theme()
				ui.Row(c).Fill().AlignItems(ui.Stretch).Background(th.Background).Children(func() {
					sideColumn(c, 180, th.Surface).Children(func() {
						ui.Sidebar(c, &at, func() {
							ui.SidebarSection(c, "主色 "+preset.name, nil, func() {
								ui.SidebarItem(c, "hosts", appIcons["server"], "全部主机").Children(func() { ui.Badge(c, "8") })
								ui.SidebarItem(c, "star", appIcons["star"], "收藏")
								ui.SidebarItem(c, "keys", appIcons["keys"], "密钥")
							})
						}).Grow(1).FillWidth()
					})
					ui.Column(c).Grow(1).MinWidth(0).Padding(16).Gap(12).Children(func() {
						ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
							pageTitle(c, "页标题")
							dialogTitle(c, "对话框标题")
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.PrimaryButton(c, "连接")
							ui.Button(c, "编辑…")
							primaryButton(c, "保存", true)
							titleButton(c, "主机", "server")
							fieldButton(c, "搜索").Width(120).Children(func() { muted(c, "搜索") })
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ghost(c, "本地终端", "terminal")
							iconButton(c, "刷新", "refresh")
							dangerButton(c, "删除")
							dangerSecondary(c, "移除")
							tintButton(c, "停止", "停止", th.Danger)
							tintButton(c, "缺少密钥", "缺少密钥", th.Warning)
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							flatButton(c, "平按钮").Padding(4, 8).Children(func() { ui.Text(c, "flatButton") })
							plainButton(c, "无底按钮").Children(func() { ui.Text(c, "plainButton") })
							copyButton(c, "10.0.0.1").Padding(2, 4).Children(func() { muted(c, "copyButton 10.0.0.1") })
							miniButton(c, "关闭", "").Children(func() { ui.Icon(c, appIcons["close"]).FontSize(IconTiny) })
							stripButton(c, "传输", "transfer", 3, th.Accent, true)
						})
						ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
							card(c).Grow(1).Basis(0).Padding(RowPadY, CardPadX).Gap(FormGap).Children(func() {
								sectionLabel(c, "卡片 card")
								field(c, "名称", &name)
								choice(c, "认证", &kind, []string{"密码", "密钥"})
								toggle(c, "已打开", &on)
								toggle(c, "已关闭", &off)
							})
							ui.Column(c).Grow(1).Basis(0).Gap(4).Children(func() {
								rowButton(c, "行按钮").Padding(6, 8).Justify(ui.Start).Children(func() { ui.Text(c, "rowButton") })
								rowButton(c, "选中的行").Padding(6, 8).Justify(ui.Start).Background(th.SurfacePressed).Children(func() { ui.Text(c, "rowButton 选中").TextColor(accentInk(th)) })
								cardButton(c, "卡片按钮").Height(56).Padding(0, 14).Gap(10).AlignItems(ui.Center).Children(func() {
									chip(c, "server", th.Accent, 34)
									ui.Text(c, "cardButton").FontWeight(600)
								})
							})
						})
						ui.Row(c).Gap(16).AlignItems(ui.Start).Children(func() {
							floating(c, ui.Column(c), liftMenu).Padding(8).Children(func() { muted(c, "liftMenu") })
							floating(c, ui.Column(c), liftPanel).Padding(8).Children(func() { muted(c, "liftPanel") })
							floating(c, ui.Column(c), liftDialog).Padding(8).Children(func() { muted(c, "liftDialog") })
							drawer(c, ui.Column(c)).Padding(8).Children(func() { muted(c, "drawer") })
							ui.Box(c).Size(40, 32).Radius(RadiusSmall).Background(scrim(th))
							muted(c, "scrim")
						})
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							dot(c, th.Success)
							pill(c, "已连接", th.Success)
							pill(c, "警告", th.Warning)
							pill(c, "失败", th.Danger)
							cachedChip(c)
							readOnlyTag(c)
							muted(c, "次要文字")
						})
					})
				})
			}, 900, 600)
			tt.SetDark(dark)
			tt.Frame()
			tt.Frame()
			img := tt.Image()
			keep := image.NewRGBA(img.Bounds())
			draw.Draw(keep, keep.Bounds(), img, img.Bounds().Min, draw.Src)
			pics = append(pics, keep)
		}
	}
	WriteSheet(t, filepath.Join(dir, "kit-gallery.png"), ComposeSheet(pics, len(accentPresets)))
}
