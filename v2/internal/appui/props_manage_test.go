package appui_test

// Property tests for the connection manager, the host records, the login dialogs and the settings
// window: each restates a past fix as a rule over many generated inputs (seeded, so a failure repeats).

import (
	"fmt"
	"go/parser"
	"go/token"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/testutil"
)

func pmRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15)) }

// pmWord is a random word of n to m letters and digits.
func pmWord(r *rand.Rand, n, m int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n+r.IntN(m-n+1))
	for i := range b {
		b[i] = letters[r.IntN(len(letters))]
	}
	return string(b)
}

// pmAccess is the last element of role named name.
func pmAccess(tt *ui.Tester, role ui.Role, name string) (ui.AccessInfo, bool) {
	var out ui.AccessInfo
	found := false
	for _, v := range tt.AccessAll() {
		if v.Role == role && v.Name == name {
			out, found = v, true
		}
	}
	return out, found
}

func pmClickAt(tt *ui.Tester, b ui.Rect) { tt.ClickAt(b.X+b.W/2, b.Y+b.H/2) }

// pmClickField clicks the text box labeled name (the last one, as a form's below a page tab of that name).
func pmClickField(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	v, ok := pmAccess(tt, ui.RoleTextField, name)
	if !ok {
		t.Fatalf("no text box %q in %q", name, tt.Texts())
	}
	pmClickAt(tt, v.Bounds)
}

// pmTile is the manager tile of host name.
func pmTile(tt *ui.Tester, name string) (ui.AccessInfo, bool) {
	return pmAccess(tt, ui.RoleListItem, name)
}

// ---------------------------------------------------------------------------------------------------
// 7edab16, ce955d1: every server question labels its own box (trimmed of whitespace and trailing colons,
// "回答 n" when empty), a long or multi-line question never squeezes its box, and the answers come back
// in the order of the questions whatever their kinds and echo flags.

func pmQuestion(r *rand.Rand, i int) (q, label string) {
	colon := []string{"", ":", "：", ": ", "： ", "::"}[r.IntN(6)]
	var base string
	switch r.IntN(5) {
	case 0:
		return strings.Repeat(" ", r.IntN(3)) + colon, fmt.Sprint("回答 ", i+1)
	case 1:
		base = fmt.Sprintf("Code %d", i)
	case 2:
		base = fmt.Sprintf("验证码%d", i)
	case 3:
		base = fmt.Sprintf("Enter the one-time passcode number %d shown by your token", i)
	default:
		base = fmt.Sprintf("Duo two-factor login %d\n\nEnter a passcode or select one of the following options:\n\n 1. Duo Push to XXX-XXX-1234\n\nPasscode or option (1-1)", i)
	}
	return strings.Repeat(" ", r.IntN(2)) + base + colon, base
}

func TestPropServerQuestionsLabelTheirBoxesAndAnswersKeepOrder(t *testing.T) {
	r := pmRand(1)
	for iter := range 40 {
		_, p, tt := fixture(t)
		n := 1 + r.IntN(3)
		qs, labels, echo, answers := make([]string, n), make([]string, n), make([]bool, n), make([]string, n)
		stacked := false
		for i := range n {
			qs[i], labels[i] = pmQuestion(r, i)
			echo[i] = r.IntN(2) == 0
			answers[i] = pmWord(r, 1, 8)
			stacked = stacked || strings.Contains(labels[i], "\n") || utf8.RuneCountInString(labels[i]) > 24
		}
		pr, _ := prompt(p, tt, appui.Prompt{Title: "服务器验证", Host: "root@h:22", Questions: qs, Echo: echo})
		for i := range n {
			if !tt.HasText(labels[i]) {
				t.Fatalf("iter %d: question %q is not shown as %q: %q", iter, qs[i], labels[i], tt.Texts())
			}
			box, ok := pmAccess(tt, ui.RoleTextField, labels[i])
			if !ok {
				t.Fatalf("iter %d: no box labeled %q", iter, labels[i])
			}
			if stacked && box.Bounds.W < 300 {
				t.Fatalf("iter %d: box %q squeezed to %.0f beside a long question", iter, labels[i], box.Bounds.W)
			}
			pmClickAt(tt, box.Bounds)
			tt.Type(answers[i])
		}
		tt.Key(0, ui.KeyEnter) // in the last box
		if got := answer(t, pr); !slices.Equal(got, answers) {
			t.Fatalf("iter %d: questions %q answered %q, want %q", iter, qs, got, answers)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 5b5326c: a host opened from a key's 被引用 list is chosen and in view among the tiles, wherever it is in
// a long grid.

func TestPropHostOpenedFromUsedByIsInView(t *testing.T) {
	r := pmRand(2)
	for iter := range 12 {
		p := newPlatform(t)
		k, e := p.GenerateKey("ops", "ed25519")
		if e != nil {
			t.Fatal(e)
		}
		n := 12 + r.IntN(40)
		j := r.IntN(n)
		for i := range n {
			c := model.Connection{ID: fmt.Sprintf("id-%03d", i), Name: fmt.Sprintf("h-%03d", i), Host: fmt.Sprintf("10.0.0.%d", i), User: "u"}
			if i == j {
				c.Auth, c.KeyID = "key", k.ID
			}
			saveHost(t, p, c)
		}
		a, _ := start(p)
		mt := manager(a)
		name := fmt.Sprintf("h-%03d", j)
		click(t, mt, "密钥")
		click(t, mt, "ops")
		click(t, mt, name)
		mt.Frame()
		tile, ok := pmTile(mt, name)
		bar, _ := pmAccess(mt, ui.RoleButton, "导入…")
		if !ok || tile.Bounds.Y < bar.Bounds.Y+bar.Bounds.H || tile.Bounds.Y+tile.Bounds.H > 700 {
			t.Fatalf("iter %d: host %d of %d not in view: %v (found %v)", iter, j, n, tile.Bounds, ok)
		}
		if !tile.Selected {
			t.Fatalf("iter %d: host %d of %d is in view but not chosen", iter, j, n)
		}
		for _, v := range mt.AccessAll() {
			if v.Role == ui.RoleListItem && v.Selected && v.Name != name && strings.HasPrefix(v.Name, "h-") {
				t.Fatalf("iter %d: %s is chosen too", iter, v.Name)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 996d238: 已复制 shows only on the card whose address was copied, the copy reaches the clipboard, and a long
// address stays inside the card. A random walk of choosing hosts and copying their addresses.

func TestPropCopiedMarkFollowsTheCopiedAddressOnly(t *testing.T) {
	r := pmRand(3)
	for iter := range 6 {
		p := newPlatform(t)
		n := 3 + r.IntN(3)
		var names, logins []string
		for i := range n {
			host := pmWord(r, 3, 8) + ".example"
			if r.IntN(2) == 0 {
				host = "srv-" + pmWord(r, 30, 60) + ".internal.example.com"
			}
			user := "u" + pmWord(r, 1, 4)
			c := saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("n%d", i), Host: host, User: user})
			names, logins = append(names, c.Name), append(logins, user+"@"+host+":22")
		}
		a, main := start(p)
		mt := manager(a)
		chosen, copied := -1, ""
		for step := range 14 {
			if chosen < 0 || r.IntN(2) == 0 {
				chosen = r.IntN(n)
				tile, ok := pmTile(mt, names[chosen])
				if !ok {
					t.Fatal("no tile", names[chosen])
				}
				pmClickAt(mt, tile.Bounds)
			} else {
				click(t, mt, "复制地址 "+logins[chosen])
				copied = logins[chosen]
				if !mt.HasText("已复制") {
					t.Fatalf("iter %d step %d: no 已复制 right after the copy", iter, step)
				}
				if main.Clipboard() != copied {
					t.Fatalf("iter %d step %d: clipboard %q, want %q", iter, step, main.Clipboard(), copied)
				}
			}
			mt.Frame()
			if mt.HasText("已复制") && logins[chosen] != copied {
				t.Fatalf("iter %d step %d: card of %q says copied, but %q was", iter, step, logins[chosen], copied)
			}
			if b, ok := pmAccess(mt, ui.RoleButton, "复制地址 "+logins[chosen]); !ok || b.Bounds.X+b.Bounds.W > 960.5 {
				t.Fatalf("iter %d step %d: the address %q runs out of the card: %v", iter, step, logins[chosen], b.Bounds)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 140274b: after a refused password login, whatever the user types goes into the focused password box and
// Enter saves and retries, once.

// pmSecretSpy records the secrets saved with hosts (the snapshot never carries them).
type pmSecretSpy struct {
	*fakePlatform
	secrets []string
}

func (s *pmSecretSpy) SaveConnection(c model.Connection, secret *string) error {
	if secret != nil {
		s.secrets = append(s.secrets, *secret)
	}
	return s.fakePlatform.SaveConnection(c, secret)
}

func TestPropLoginRetryTakesTheTypedPasswordOnEnter(t *testing.T) {
	r := pmRand(4)
	for iter := range 20 {
		p := newPlatform(t)
		h := saveHost(t, p, model.Connection{Name: "box", Host: "10.0.0.3", User: "u" + pmWord(r, 1, 6), Auth: "password"})
		spy := &pmSecretSpy{fakePlatform: p}
		tt := ui.NewTester(appui.New(spy).View, 1280, 800)
		p.events = append(p.events, appui.Event{Failed: h.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate"})
		tt.Frame()
		tt.Frame()
		box, ok := pmAccess(tt, ui.RoleTextField, "密码")
		if !ok || !box.Focused || !box.Password {
			t.Fatalf("iter %d: the password box has no focus: %+v", iter, box)
		}
		pw := pmWord(r, 1, 20)
		tt.Type(pw)
		tt.Key(0, ui.KeyEnter)
		if tt.HasText("登录失败：box") || len(p.connects) != 1 || p.connects[0].User != h.User {
			t.Fatalf("iter %d: Enter did not save and retry once: %v", iter, p.connects)
		}
		// The keystrokes went into the password box: the save carried exactly what was typed.
		if !slices.Equal(spy.secrets, []string{pw}) {
			t.Fatalf("iter %d: typed %q, saved secrets %q", iter, pw, spy.secrets)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 71e223e: the 「+」 menu's 最近连接 holds only hosts really connected to (the persisted recent list, newest
// first, at most 6, none deleted), 收藏 the other favorites (at most 6), and 主机 the first 8 hosts only when
// both are empty. No host shows twice. Checked against a reference model over random host sets.

func TestPropPlusMenuSectionsMatchTheirModel(t *testing.T) {
	r := pmRand(5)
	for iter := range 40 {
		p := newPlatform(t)
		n := r.IntN(14)
		var hosts []model.Connection
		for i := range n {
			c := model.Connection{ID: fmt.Sprintf("id-%02d", i), Name: fmt.Sprintf("m%02d", i), Host: "10.1.0.1", User: "u", Favorite: r.IntN(3) == 0, Deleted: r.IntN(5) == 0}
			hosts = append(hosts, saveHost(t, p, c))
		}
		var recent []string
		for _, i := range r.Perm(n + 2)[:r.IntN(n+3)] { // ids of hosts, and of two that are gone
			recent = append(recent, fmt.Sprintf("id-%02d", i))
		}
		if e := p.SaveUIState("recent", strings.Join(recent, "\n")); e != nil {
			t.Fatal(e)
		}
		// The model.
		byID := map[string]model.Connection{}
		for _, c := range hosts {
			byID[c.ID] = c
		}
		var wantRecent, wantFav, wantRest []string
		seen := map[string]bool{}
		for _, id := range recent {
			if c, ok := byID[id]; ok && !c.Deleted && len(wantRecent) < 6 {
				wantRecent, seen[id] = append(wantRecent, c.Name), true
			}
		}
		for _, c := range hosts {
			if c.Favorite && !c.Deleted && !seen[c.ID] && len(wantFav) < 6 {
				wantFav = append(wantFav, c.Name)
			}
		}
		if len(wantRecent) == 0 && len(wantFav) == 0 {
			for _, c := range hosts {
				if !c.Deleted && len(wantRest) < 8 {
					wantRest = append(wantRest, c.Name)
				}
			}
		}
		want := []string{"本地终端"}
		for _, s := range []struct {
			title string
			names []string
		}{{"最近连接", wantRecent}, {"收藏", wantFav}, {"主机", wantRest}} {
			if len(s.names) > 0 {
				want = append(append(want, "-", s.title), s.names...)
			}
		}
		want = append(want, "-", "打开连接管理器…")

		_, tt := start(p)
		session(t, p, tt, "A", "tab-A", remoteHost("A"))
		click(t, tt, "新建标签页")
		if got := tt.Menu(); !slices.Equal(got, want) {
			t.Fatalf("iter %d: recent %q\nmenu %q\nwant %q", iter, recent, got, want)
		}
		tt.CloseMenu()
	}
}

// ---------------------------------------------------------------------------------------------------
// 7561111: a new host saved without a name (empty or only spaces) goes by its address; one with a name keeps it.

func TestPropNewHostWithoutNameGoesByItsAddress(t *testing.T) {
	r := pmRand(6)
	for iter := range 16 {
		p := newPlatform(t)
		a, _ := start(p)
		mt := manager(a)
		name := []string{"", " ", "   ", "web-" + pmWord(r, 1, 6), "数据库" + pmWord(r, 1, 3)}[r.IntN(5)]
		host := fmt.Sprintf("10.%d.%d.%d", r.IntN(256), r.IntN(256), 1+r.IntN(254))
		if r.IntN(2) == 0 {
			host = pmWord(r, 3, 10) + ".example.org"
		}
		click(t, mt, "+ 新建主机")
		if name != "" {
			pmClickField(t, mt, "名称")
			mt.Type(name)
		}
		pmClickField(t, mt, "地址")
		mt.Type(host)
		pmClickField(t, mt, "用户名")
		mt.Type("root")
		pmClickField(t, mt, "密码")
		mt.Type("pw")
		click(t, mt, "保存")
		want := name
		if strings.TrimSpace(name) == "" {
			want = host
		}
		snap, _ := p.Snapshot()
		if len(snap.Connections) != 1 || snap.Connections[0].Name != want || snap.Connections[0].Host != host {
			t.Fatalf("iter %d: name %q host %q saved as %+v, want name %q", iter, name, host, snap.Connections, want)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Pixels.

// pmStrongest is the pixel of r with the most contrast against bg, and that contrast.
// pmNeedsGlyphs skips a test that reads the pixels of glyphs where the system draws no text: Linux
// without Pango (as on CI) lays text out but leaves no ink, and every reading would be 1:1. It asks a
// scratch view, not the view under test, so text drawn in its own background color still fails.
func pmNeedsGlyphs(t *testing.T) {
	t.Helper()
	tt := ui.NewTester(func(c *ui.Context) { ui.Text(c, "MW 0123") }, 200, 60)
	tt.Frame()
	img := tt.Image()
	first := img.RGBAAt(0, 0)
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			if img.RGBAAt(x, y) != first {
				return
			}
		}
	}
	t.Skip("this system draws no text, so there are no glyph pixels to read")
}

func pmStrongest(tt *ui.Tester, r ui.Rect, bg ui.Color) (ui.Color, float64) {
	img := tt.Image()
	best, at := 1.0, bg
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			c := img.RGBAAt(x, y)
			col := ui.RGB(c.R, c.G, c.B)
			if v := pmContrast(col, bg); v > best {
				best, at = v, col
			}
		}
	}
	return at, best
}

// pmContrast is the WCAG 2.x contrast of two colors.
func pmContrast(a, b ui.Color) float64 {
	lum := func(c ui.Color) float64 {
		f := func(v uint8) float64 {
			x := float64(v) / 255
			if x <= 0.03928 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		return 0.2126*f(c.R) + 0.7152*f(c.G) + 0.0722*f(c.B)
	}
	x, y := lum(a), lum(b)
	if x < y {
		x, y = y, x
	}
	return (x + 0.05) / (y + 0.05)
}

func pmPixel(tt *ui.Tester, x, y float32) ui.Color {
	c := tt.Image().RGBAAt(int(x), int(y))
	return ui.RGB(c.R, c.G, c.B)
}

func pmNear(a, b ui.Color, d int) bool {
	diff := func(x, y uint8) int { return max(int(x)-int(y), int(y)-int(x)) }
	return diff(a.R, b.R) <= d && diff(a.G, b.G) <= d && diff(a.B, b.B) <= d
}

// ---------------------------------------------------------------------------------------------------
// 8eb2d78, 5506739: a monitor reading's color is a step function of its percentage with steps where its
// bar changes (70, 90): three distinct colors, each reading at 4.5:1 or better on the panel, in both themes.

func TestPropMonitorReadingColorStepsWithItsBar(t *testing.T) {
	pmNeedsGlyphs(t)
	r := pmRand(7)
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	taken := map[string]bool{"20%": true, "62%": true, "63%": true, "10%": true} // CPU, memory and swap readings
	// reading shows the disk at percent and returns the color of its reading, and its contrast.
	sample := 0
	reading := func(percent float64) (ui.Color, float64) {
		sample++
		snap := monitorSnapshot(tt.Now().Add(time.Duration(sample)*time.Second), 0) // each sample newer than the last
		snap.CPUPercent = 20
		snap.Disks[0].UsedPercent = percent
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
		tt.Frame()
		text := fmt.Sprintf("%.0f%%", percent)
		at, ok := tt.Find(text)
		if !ok {
			t.Fatalf("no reading %q in %q", text, tt.Texts())
		}
		return pmStrongest(tt, at, pmPixel(tt, at.X+1, at.Y+1))
	}
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
		levels := [3]ui.Color{}
		for i, pc := range []float64{45, 80, 96} {
			c, k := reading(pc)
			levels[i] = c
			if k < 4.5 {
				t.Errorf("dark=%v: a %.0f%% reading is %.2f:1 on the panel, want 4.5:1", dark, pc, k)
			}
		}
		if pmNear(levels[0], levels[1], 12) || pmNear(levels[1], levels[2], 12) || pmNear(levels[0], levels[2], 12) {
			t.Fatalf("dark=%v: the readings below 70%%, to 90%% and past it are not told apart: %v", dark, levels)
		}
		for range 25 {
			pc := float64(r.IntN(1001)) / 10
			if taken[fmt.Sprintf("%.0f%%", pc)] {
				continue
			}
			level, shown := 0, math.RoundToEven(pc) // colored by the number it shows
			if shown >= 90 {
				level = 2
			} else if shown >= 70 {
				level = 1
			}
			if c, _ := reading(pc); !pmNear(c, levels[level], 3) {
				t.Fatalf("dark=%v: a %.1f%% reading is %v, want the level-%d color %v", dark, pc, c, level, levels[level])
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// da0be89, 105a737: in every accent and both themes, the secondary text of a chosen file row reads on the
// accent fill, and the missing-key mark of a tile reads on its own fill.

func TestPropSelectionAndMarksReadInEveryAccentAndTheme(t *testing.T) {
	pmNeedsGlyphs(t)
	for _, accent := range []string{"blue", "cyan", "green", "violet", "orange", "rose"} {
		p := newPlatform(t)
		prefs := p.Preferences()
		prefs.Accent = accent
		if e := p.SavePreferences(prefs); e != nil {
			t.Fatal(e)
		}
		saveHost(t, p, model.Connection{Name: "legacy", Host: "l.example", User: "root", Auth: "key", NeedsKeyRebind: true, OriginalAuth: "key"})
		a, tt := start(p)
		mt := manager(a)
		session(t, p, tt, "one", "one", remoteHost("one"))
		tt.Key(ui.Cmd|ui.Shift, ui.KeyF)
		listing(p, tt, "one", "/d", sftpfs.Entry{Name: "a.txt", Path: "/d/a.txt", Size: 2048, Modified: time.Now()}, sftpfs.Entry{Name: "b.txt", Path: "/d/b.txt", Size: 4096, Modified: time.Now()})
		click(t, tt, "选择 a.txt")
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			tt.Frame()
			for _, text := range []string{"2.0K", "4.0K"} { // the chosen row's, and a plain row's
				at, ok := tt.Find(text)
				if !ok {
					t.Fatal("missing", text, tt.Texts())
				}
				if _, k := pmStrongest(tt, at, pmPixel(tt, at.X-4, at.Y+at.H/2)); k < 3 {
					t.Errorf("accent %s dark=%v: %s reads at %.2f:1 on its row", accent, dark, text, k)
				}
			}
			mt.SetDark(dark)
			mt.Frame()
			mark, ok := pmAccess(mt, ui.RoleText, "缺少密钥")
			if !ok {
				t.Fatal("no missing-key mark", mt.Texts())
			}
			b := mark.Bounds
			inner := ui.Rect{X: b.X + 5, Y: b.Y + 2, W: b.W - 10, H: b.H - 4} // clear of the pill's round ends
			if _, k := pmStrongest(mt, inner, pmPixel(mt, b.X+b.W/2, b.Y+1)); k < 4.5 {
				t.Errorf("accent %s dark=%v: the missing-key mark reads at %.2f:1 on its fill", accent, dark, k)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 837c85c: a segmented control in a form is as wide as its options, not stretched over the row, on every
// settings page, in the key and import dialogs, at any window width.

func pmSegmentedFit(t *testing.T, tt *ui.Tester, where string, minX float32) int {
	t.Helper()
	all := tt.AccessAll()
	n := 0
	for _, s := range all {
		if s.Role != ui.RoleRadioGroup || s.Bounds.X < minX {
			continue
		}
		lo, hi := float32(math.MaxFloat32), float32(0) // the span of its options
		for _, o := range all {
			b := o.Bounds
			if o.Role == ui.RoleRadio && b.X >= s.Bounds.X-0.5 && b.X+b.W <= s.Bounds.X+s.Bounds.W+0.5 && b.Y >= s.Bounds.Y-0.5 && b.Y+b.H <= s.Bounds.Y+s.Bounds.H+0.5 {
				lo, hi = min(lo, b.X), max(hi, b.X+b.W)
			}
		}
		if hi == 0 {
			t.Fatalf("%s: segmented %q has no options", where, s.Name)
		}
		if s.Bounds.W > hi-lo+16 {
			t.Errorf("%s: segmented %q is %.0f wide around %.0f of options", where, s.Name, s.Bounds.W, hi-lo)
		}
		n++
	}
	return n
}

func TestPropSegmentedControlsKeepTheirOptionsWidth(t *testing.T) {
	r := pmRand(8)
	a, p, _, st := settingsFixture(t)
	p.agent.URL = "http://127.0.0.1:7801/mcp" // the auto-approval choices show while the service runs
	seen := 0
	for range 6 {
		w := 880 + r.IntN(600)
		st.SetSize(w, 1800)
		for _, page := range []string{"窗口行为", "终端", "文件传输", "远程编辑", "网络工具", "Agent"} {
			click(t, st, page)
			seen += pmSegmentedFit(t, st, fmt.Sprintf("settings %s at %d", page, w), 180)
		}
		mt := ui.NewTester(a.ManagerView, w, 800)
		click(t, mt, "密钥")
		click(t, mt, "导入密钥…")
		seen += pmSegmentedFit(t, mt, fmt.Sprintf("key dialog at %d", w), 0) - 1 // less the manager's page tabs
		click(t, mt, "取消")
		click(t, mt, "主机")
		click(t, mt, "导入…")
		seen += pmSegmentedFit(t, mt, fmt.Sprintf("import dialog at %d", w), 0) - 1
		click(t, mt, "取消")
	}
	if seen < 6*5 {
		t.Fatal("too few segmented controls checked:", seen)
	}
}

// ---------------------------------------------------------------------------------------------------
// ad84f3b, 0131233: the missing-key notice counts every key host without a usable key in every folder,
// whichever folder is chosen, and stays one line with its button in the window at any manager width.

func TestPropMissingKeyNoticeCountsAllFoldersOnOneLine(t *testing.T) {
	r := pmRand(9)
	for iter := range 30 {
		p := newPlatform(t)
		k, _ := p.GenerateKey("ops", "ed25519")
		folders := []string{""}
		for i := range 1 + r.IntN(3) {
			f := model.Folder{ID: fmt.Sprintf("f%d", i), Name: fmt.Sprintf("组%d", i)}
			if e := p.SaveFolder(f); e != nil {
				t.Fatal(e)
			}
			folders = append(folders, f.ID)
		}
		cr := model.Credential{ID: "cr", Name: "运维", User: "ops", Auth: "key", KeyID: k.ID}
		if e := p.SaveCredential(cr, nil); e != nil {
			t.Fatal(e)
		}
		want := 0
		for i := range 1 + r.IntN(10) {
			c := model.Connection{Name: fmt.Sprintf("k%02d", i), Host: "h.example", User: "root", FolderID: folders[r.IntN(len(folders))], Deleted: r.IntN(6) == 0}
			missing := false
			switch r.IntN(4) {
			case 0:
				c.Auth = "password"
			case 1:
				c.Auth, c.KeyID = "key", k.ID
			case 2:
				c.CredentialID = cr.ID
			default:
				c.Auth, c.NeedsKeyRebind, c.OriginalAuth = "key", true, "key"
				missing = true
			}
			if missing && !c.Deleted {
				want++
			}
			saveHost(t, p, c)
		}
		a, _ := start(p)
		w := appui.ManagerMinWidth + r.IntN(500)
		mt := ui.NewTester(a.ManagerView, w, 700)
		if f := folders[r.IntN(len(folders))]; f != "" {
			click(t, mt, "组"+strings.TrimPrefix(f, "f"))
		}
		// The notice, whatever its wording after the count.
		var v ui.AccessInfo
		ok := false
		for _, e := range mt.AccessAll() {
			if n, rest, cut := strings.Cut(e.Name, " 个主机"); cut && e.Role == ui.RoleText && rest != "" && strings.Trim(n, "0123456789") == "" {
				v, ok = e, true
			}
		}
		text := fmt.Sprintf("%d 个主机", want)
		if want == 0 {
			if mt.HasText("选择密钥…") {
				t.Fatalf("iter %d: a notice with no host missing a key: %q", iter, mt.Texts())
			}
			continue
		}
		if !ok || !strings.HasPrefix(v.Name, text) {
			t.Fatalf("iter %d: want %q… in %q", iter, text, mt.Texts())
		}
		if v.Bounds.H > 20 {
			t.Fatalf("iter %d at %d: the notice wraps: %v", iter, w, v.Bounds)
		}
		// Quiet: no fill of its own, the page shows behind it as in the tiles' margin below.
		if x := float32(225); !pmNear(pmPixel(mt, x, v.Bounds.Y+v.Bounds.H/2), pmPixel(mt, x, v.Bounds.Y+v.Bounds.H+24), 2) {
			t.Fatalf("iter %d: the notice has a fill of its own", iter)
		}
		if b, ok := pmAccess(mt, ui.RoleButton, "选择密钥…"); !ok || b.Bounds.X+b.Bounds.W > float32(w-440) {
			t.Fatalf("iter %d at %d: the notice's button is cut off: %v", iter, w, b.Bounds)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// adccc63: every folder's badge counts the hosts in its subtree that are not deleted, 全部主机's counts all of
// them, and a folder's name starts 16px further in per level, the top level where 全部主机's does.

func TestPropFolderBadgesCountTheirSubtreeAndIndentByLevel(t *testing.T) {
	r := pmRand(10)
	for iter := range 20 {
		p := newPlatform(t)
		type folder struct {
			id, parent string
			depth      int
		}
		var fs []folder
		for i := range 1 + r.IntN(7) {
			f := folder{id: fmt.Sprintf("f%d", i)}
			if len(fs) > 0 && r.IntN(3) > 0 {
				if pa := fs[r.IntN(len(fs))]; pa.depth < 3 {
					f.parent, f.depth = pa.id, pa.depth+1
				}
			}
			if e := p.SaveFolder(model.Folder{ID: f.id, Name: "目录" + f.id, ParentID: f.parent}); e != nil {
				t.Fatal(e)
			}
			fs = append(fs, f)
		}
		count := map[string]int{}
		total := 0
		for i := range r.IntN(14) {
			in := ""
			if r.IntN(4) > 0 {
				in = fs[r.IntN(len(fs))].id
			}
			deleted := r.IntN(5) == 0
			saveHost(t, p, model.Connection{Name: fmt.Sprintf("x%02d", i), Host: "h", User: "u", FolderID: in, Deleted: deleted})
			if deleted {
				continue
			}
			total++
			for at := in; at != ""; { // the folder and each one above it
				count[at]++
				for _, f := range fs {
					if f.id == at {
						at = f.parent
						break
					}
				}
			}
		}
		a, _ := start(p)
		mt := manager(a)
		pairs := []string{"全部主机", fmt.Sprint(total)}
		for _, f := range fs {
			pairs = append(pairs, "目录"+f.id, fmt.Sprint(count[f.id]))
		}
		folderCounts(t, mt, pairs...)
		all, _ := mt.Find("全部主机")
		for _, f := range fs {
			at, ok := mt.Find("目录" + f.id)
			if !ok || abs32(at.X-all.X-float32(16*f.depth)) > 0.5 {
				t.Fatalf("iter %d: folder at depth %d starts at %.1f, 全部主机 at %.1f", iter, f.depth, at.X, all.X)
			}
		}
	}
}

func abs32(x float32) float32 { return max(x, -x) }

// ---------------------------------------------------------------------------------------------------
// e473dc2: the tiles are as far apart between rows as between columns, at any width and host count.

func TestPropTileRowGapEqualsColumnGap(t *testing.T) {
	r := pmRand(11)
	for iter := range 10 {
		p := newPlatform(t)
		n := 6 + r.IntN(10)
		for i := range n {
			saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%02d", i), Name: fmt.Sprintf("t%02d", i), Host: "h", User: "u"})
		}
		a, _ := start(p)
		w := 1200 + r.IntN(700)
		mt := ui.NewTester(a.ManagerView, w, 1000)
		var tiles []ui.Rect
		for i := range n {
			if v, ok := pmTile(mt, fmt.Sprintf("t%02d", i)); ok {
				tiles = append(tiles, v.Bounds)
			}
		}
		colGap, rowGap := float32(-1), float32(-1)
		for i := 1; i < len(tiles); i++ {
			prev, cur := tiles[i-1], tiles[i]
			if cur.Y == prev.Y {
				colGap = cur.X - (prev.X + prev.W)
			} else if rowGap < 0 {
				rowGap = cur.Y - (prev.Y + prev.H)
			}
		}
		if colGap < 0 || rowGap < 0 {
			t.Fatalf("iter %d at %d: need two rows of two tiles: %v", iter, w, tiles)
		}
		if abs32(colGap-rowGap) > 0.5 {
			t.Fatalf("iter %d at %d: rows %.1f apart, columns %.1f", iter, w, rowGap, colGap)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// d3d048d: 新建 / 生成… opens 新建密钥 over the form that asked (the manager's host form, or the main window's
// login retry) and in no other window; an imported key keeps the name typed for it, and is chosen in that form.

func TestPropKeyDialogShowsOverTheAskingFormAndKeepsTheTypedName(t *testing.T) {
	r := pmRand(13)
	donor := newPlatform(t)
	for iter := range 10 {
		k, e := donor.GenerateKey("x", "ed25519")
		if e != nil {
			t.Fatal(e)
		}
		file := filepath.Join(t.TempDir(), "id_"+pmWord(r, 3, 6))
		if e := os.WriteFile(file, []byte(k.Private), 0o600); e != nil {
			t.Fatal(e)
		}
		p := newPlatform(t)
		h := saveHost(t, p, model.Connection{Name: "box", Host: "10.0.0.3", User: "u"})
		a, tt := start(p)
		a.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{file}) }
		mt := manager(a)
		name := []string{"生产跳板机" + pmWord(r, 1, 3), "  key-" + pmWord(r, 1, 5) + "  ", "k " + pmWord(r, 1, 4)}[r.IntN(3)]
		fromRetry := r.IntN(2) == 0
		asker, other := mt, tt
		if fromRetry {
			asker, other = tt, mt
			p.events = append(p.events, appui.Event{Failed: h.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate"})
			tt.Frame()
		} else {
			tile, _ := pmTile(mt, "box")
			pmClickAt(mt, tile.Bounds)
			click(t, mt, "编辑…")
		}
		choose(t, asker, "认证方式", "密钥")
		click(t, asker, "新建 / 生成…")
		other.Frame()
		asker.Frame()
		if !asker.HasText("新建密钥") || other.HasText("新建密钥") {
			t.Fatalf("iter %d (retry=%v): 新建密钥 shows in the asking window %v, in the other %v", iter, fromRetry, asker.HasText("新建密钥"), other.HasText("新建密钥"))
		}
		click(t, asker, "导入")
		pmClickField(t, asker, "名称")
		asker.Type(name)
		click(t, asker, "选择…")
		click(t, asker, "导入密钥")
		snap, _ := p.Snapshot()
		if len(snap.Keys) != 1 || snap.Keys[0].Name != strings.TrimSpace(name) {
			t.Fatalf("iter %d: typed %q, saved %+v", iter, name, snap.Keys)
		}
		if fromRetry {
			click(t, asker, "保存并重试")
		} else {
			click(t, asker, "保存")
		}
		if c := stored(t, p, "box"); c.Auth != "key" || c.KeyID != snap.Keys[0].ID {
			t.Fatalf("iter %d (retry=%v): the new key is not chosen in the form: %+v", iter, fromRetry, c)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 4c074b6: a click anywhere on the opacity slider's track moves it there, even when press and release land in
// one frame: the value is monotone in the click's position, from the minimum at the left end to the maximum
// at the right, and the label shows it.

func TestPropOpacitySliderFollowsClicksMonotonically(t *testing.T) {
	r := pmRand(14)
	a, p, tt := fixture(t)
	p.SetDataDir(t.TempDir())
	st := ui.NewTester(a.SettingsView, 880, 1800)
	a.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{testutil.Picture(t)}) }
	click(t, st, "选择背景图")
	tt.Frame()
	st.Frame()
	info, ok := st.AccessByRole(ui.RoleSlider, "界面不透明度")
	if !ok || info.Disabled {
		t.Fatal("no opacity slider", info)
	}
	b := info.Bounds
	type click struct {
		x float32
		v int
	}
	var clicks []click
	xs := []float32{b.X + 1, b.X + b.W - 1}
	for range 30 {
		xs = append(xs, b.X+float32(r.Float64())*b.W)
	}
	r.Shuffle(len(xs), func(i, j int) { xs[i], xs[j] = xs[j], xs[i] })
	for _, x := range xs {
		st.ClickAt(x, b.Y+b.H/2)
		st.Frame()
		now, _ := st.AccessByRole(ui.RoleSlider, "界面不透明度")
		v := int(math.Round(float64(now.Now)))
		if !st.HasText(fmt.Sprintf("%d%%", v)) {
			t.Fatalf("slider at %d, label %q", v, st.Texts())
		}
		clicks = append(clicks, click{x, v})
		switch {
		case x <= b.X+2 && v != model.BackgroundOpacityMin:
			t.Fatalf("a click at the left end gives %d", v)
		case x >= b.X+b.W-2 && v != model.BackgroundOpacityMax:
			t.Fatalf("a click at the right end gives %d", v)
		}
	}
	for _, c := range clicks {
		for _, d := range clicks {
			if c.x < d.x && c.v > d.v {
				t.Fatalf("a click at %.1f gives %d, one further right at %.1f gives %d", c.x, c.v, d.x, d.v)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 2f29330: a model of the tray options: each switch that is on shows "重启 NextShell 后生效" while the host
// says the options wait for a restart, none otherwise, and the toast saying so shows once per run.

func TestPropTrayRestartNoteFollowsItsModel(t *testing.T) {
	r := pmRand(15)
	for iter := range 6 {
		p := newPlatform(t)
		a, tt := start(p)
		a.TrayAvailable = true
		st := ui.NewTester(a.SettingsView, 880, 1800)
		prefs := p.Preferences()
		on := map[string]bool{"关闭窗口时最小化到托盘": prefs.CloseToTray, "最小化到托盘": prefs.MinimizeToTray}
		pending, told := false, false
		for step := range 16 {
			var did string
			switch r.IntN(4) {
			case 0:
				a.TrayPending(true)
				pending, told, did = true, true, "pending"
			case 1:
				a.TrayPending(false)
				pending, did = false, "not pending"
			case 2:
				flip(t, st, "关闭窗口时最小化到托盘")
				on["关闭窗口时最小化到托盘"], did = !on["关闭窗口时最小化到托盘"], "flip close"
			default:
				flip(t, st, "最小化到托盘")
				on["最小化到托盘"], did = !on["最小化到托盘"], "flip minimize"
			}
			st.Frame()
			tt.Frame()
			want := 0
			for _, v := range on {
				if pending && v {
					want++
				}
			}
			toasts := 0
			if told {
				toasts = 1
			}
			if got := countText(st, "重启 NextShell 后生效"); got != want {
				t.Fatalf("iter %d step %d (%s): %d notes, want %d (pending %v, on %v)", iter, step, did, got, want, pending, on)
			}
			if got := countText(tt, "托盘选项在重启 NextShell 后生效"); got != toasts {
				t.Fatalf("iter %d step %d (%s): the toast shown %d times, want %d", iter, step, did, got, toasts)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 716a327: the recycle bin names who each host connects as: its credential's user when it has one, its own
// otherwise.

func TestPropRecycleBinShowsWhoEachHostConnectsAs(t *testing.T) {
	r := pmRand(16)
	for iter := range 10 {
		p := newPlatform(t)
		var creds []model.Credential
		for i := range 2 {
			cr := model.Credential{ID: fmt.Sprintf("cr%d", i), Name: fmt.Sprintf("凭据%d", i), User: "c" + pmWord(r, 2, 6), Auth: "password"}
			if e := p.SaveCredential(cr, nil); e != nil {
				t.Fatal(e)
			}
			creds = append(creds, cr)
		}
		var want []string
		for i := range 1 + r.IntN(5) {
			c := model.Connection{Name: fmt.Sprintf("gone-%d", i), Host: fmt.Sprintf("10.7.%d.%d", iter, i), Deleted: true}
			user := "h" + pmWord(r, 2, 6)
			if r.IntN(2) == 0 {
				cr := creds[r.IntN(2)]
				c.CredentialID, user = cr.ID, cr.User
			} else {
				c.User = user
			}
			saveHost(t, p, c)
			want = append(want, user+"@"+c.Host+":22")
		}
		a := appui.New(p)
		st := ui.NewTester(a.SettingsView, 880, 1800)
		click(t, st, "回收站")
		has(t, st, want...)
	}
}

// ---------------------------------------------------------------------------------------------------
// 4c5edb9: every note of the import preview is worded in Chinese: a skipped link names the link, an unreadable
// .json names the file, anything else in another language reads 部分内容无法导入 with the original as its
// tooltip; the original never shows as text unless it was Chinese already.

func TestPropImportPreviewNotesAreChinese(t *testing.T) {
	r := pmRand(17)
	hasHan := func(s string) bool {
		for _, c := range s {
			if c >= 0x4e00 && c <= 0x9fff {
				return true
			}
		}
		return false
	}
	for iter := range 20 {
		a, p, tt := fixture(t)
		mt := manager(a)
		var warnings, wantShown, wantLinks, unknown []string
		wantPlain := false
		for range 1 + r.IntN(5) {
			w, shown := "", ""
			switch r.IntN(5) {
			case 0:
				name := pmWord(r, 2, 10)
				w = "skipped symlink " + name
				wantLinks = append(wantLinks, "「"+name+"」") // named in a Chinese note, whatever its wording
				warnings = append(warnings, w)
				continue
			case 1:
				name := pmWord(r, 2, 8) + []string{".json", ".JSON", ".Json"}[r.IntN(3)]
				w, shown = name+": "+[]string{"invalid character 'x' looking for beginning of value", "unexpected EOF", "permission denied"}[r.IntN(3)], "「"+name+"」无法读取，已跳过"
				unknown = append(unknown, w)
			case 2: // worded for the user by the app, whatever its words; the platform's own detail goes
				w = "此文件含明文密码；确认后将使用 v2 设备密钥重新加密保存" + pmWord(r, 1, 5)
				wantPlain = true
				warnings = append(warnings, w)
				continue
			case 3:
				w = "第" + pmWord(r, 1, 3) + "项已存在"
				shown = w
			default:
				w = strings.Join([]string{pmWord(r, 2, 7), pmWord(r, 2, 7), pmWord(r, 1, 7)}, " ")
				shown = "部分内容无法导入"
				unknown = append(unknown, w)
			}
			warnings, wantShown = append(warnings, w), append(wantShown, shown)
		}
		p.events = append(p.events, appui.Event{Import: &appui.ImportPreview{Count: 1, Names: []string{"a"}, Token: "t", Warnings: warnings}})
		tt.Frame()
		mt.Frame()
		has(t, mt, wantShown...)
		for _, link := range wantLinks {
			if !slices.ContainsFunc(mt.Texts(), func(s string) bool { return strings.Contains(s, link) && hasHan(strings.ReplaceAll(s, link, "")) }) {
				t.Fatalf("iter %d: no Chinese note names the link %s: %q", iter, link, mt.Texts())
			}
		}
		if wantPlain && !slices.ContainsFunc(mt.Texts(), func(s string) bool {
			return strings.Contains(s, "明文密码") && !strings.Contains(s, "v2 设备密钥")
		}) {
			t.Fatalf("iter %d: no note of the plaintext passwords in the app's words: %q", iter, mt.Texts())
		}
		var tips []string
		for _, w := range warnings {
			if (!hasHan(w) || strings.Contains(w, "v2 设备密钥")) && mt.HasText(w) {
				t.Fatalf("iter %d: the original %q shows in the preview", iter, w)
			}
		}
		for _, v := range mt.AccessAll() {
			if v.Role == ui.RoleText && v.Description != "" && hasHan(v.Name) && slices.Contains(warnings, v.Description) {
				tips = append(tips, v.Description)
			}
		}
		slices.Sort(tips)
		slices.Sort(unknown)
		if !slices.Equal(tips, unknown) {
			t.Fatalf("iter %d: tooltips %q, want the originals %q", iter, tips, unknown)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 1931a71: at any manager width the host may give it (from ManagerMinWidth up), with the host form open or
// not, every tile is whole (190 wide or more) and clear of the side column.

func TestPropManagerTilesStayWholeFromTheMinimumWidth(t *testing.T) {
	r := pmRand(18)
	for iter := range 12 {
		p := newPlatform(t)
		n := 1 + r.IntN(6)
		for i := range n {
			saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("w%d", i), Host: "h", User: "u"})
		}
		a, _ := start(p)
		w := appui.ManagerMinWidth + r.IntN(300)
		mt := ui.NewTester(a.ManagerView, w, 420+r.IntN(400))
		if r.IntN(2) == 0 {
			click(t, mt, "+ 新建主机")
		}
		seen := 0
		for i := range n {
			v, ok := pmTile(mt, fmt.Sprintf("w%d", i))
			if !ok {
				continue
			}
			seen++
			if v.Bounds.W < 190 || v.Bounds.X+v.Bounds.W > float32(w-440)+0.5 {
				t.Fatalf("iter %d at %d: tile %v is cut or under the side column", iter, w, v.Bounds)
			}
		}
		if seen == 0 {
			t.Fatalf("iter %d at %d: no tile shows", iter, w)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// e2e016b: a model of the host form: an action that would drop the form (取消, Esc, another tile, closing the
// manager) asks 「放弃未保存的修改？」 exactly when the form differs from what it opened with (typing a name
// back to the original is no change); 继续编辑 keeps the edits, 放弃 drops them, and nothing reaches the
// store without 保存 (⌘S).

func TestPropHostFormAsksBeforeDroppingEditsExactlyWhenChanged(t *testing.T) {
	r := pmRand(19)
	for iter := range 4 {
		p := newPlatform(t)
		names := []string{"dirty-a", "dirty-b", "dirty-c"}
		for i, n := range names {
			saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%d", i), Name: n, Host: "10.0.0.1", User: "u"})
		}
		a, _ := start(p)
		hidden := 0
		a.HideManager = func() { hidden++ }
		mt := manager(a)
		open, editing, orig, cur := false, -1, "", ""
		nameBox := func() string {
			v, _ := pmAccess(mt, ui.RoleTextField, "名称")
			return v.Value
		}
		for step := range 24 {
			op := r.IntN(7)
			if !open && op != 0 {
				op = 0
			}
			asks := false
			var drop func()
			switch op {
			case 0: // edit a host
				if open {
					continue
				}
				editing = r.IntN(len(names))
				tile, _ := pmTile(mt, names[editing])
				pmClickAt(mt, tile.Bounds)
				click(t, mt, "编辑…")
				open, orig, cur = true, names[editing], names[editing]
				mt.Frame()
			case 1: // type a name: the original, a changed one, another
				next := []string{orig, orig + "x", "改名-" + pmWord(r, 1, 3)}[r.IntN(3)]
				pmClickField(t, mt, "名称")
				mt.Key(ui.Cmd, ui.KeyA)
				mt.Type(next)
				cur = next
			case 2:
				click(t, mt, "取消")
				asks, drop = true, func() { open = false }
			case 3:
				pmClickField(t, mt, "名称")
				mt.Key(0, ui.KeyEscape)
				asks, drop = true, func() { open = false }
			case 4:
				j := (editing + 1 + r.IntN(len(names)-1)) % len(names)
				tile, _ := pmTile(mt, names[j])
				pmClickAt(mt, tile.Bounds)
				asks, drop = true, func() { open = false }
			case 5:
				before := hidden
				closed := a.ManagerMayClose()
				mt.Frame()
				if closed != (cur == orig) {
					t.Fatalf("iter %d step %d: ManagerMayClose %v with name %q opened as %q", iter, step, closed, cur, orig)
				}
				asks, drop = true, func() {
					open = false
					if !closed && hidden != before+1 {
						t.Fatalf("iter %d step %d: dropped edits did not close the manager", iter, step)
					}
				}
			case 6:
				pmClickField(t, mt, "名称")
				mt.Key(ui.Cmd, ui.KeyS)
				names[editing], open = cur, false
			}
			mt.Frame()
			dirty := cur != orig
			if asked := mt.HasText("放弃未保存的修改？"); asked != (asks && dirty) {
				t.Fatalf("iter %d step %d op %d: asked %v, the form changed %v (%q → %q)", iter, step, op, asked, dirty, orig, cur)
			}
			if asks && dirty {
				if r.IntN(2) == 0 {
					click(t, mt, "继续编辑")
				} else {
					click(t, mt, "放弃")
					drop()
				}
			} else if asks {
				drop()
			}
			mt.Frame()
			if shown := mt.HasText("编辑主机"); shown != open {
				t.Fatalf("iter %d step %d op %d: form shown %v, want %v", iter, step, op, shown, open)
			}
			if open && nameBox() != cur {
				t.Fatalf("iter %d step %d: the name box holds %q, want %q", iter, step, nameBox(), cur)
			}
			if !open {
				orig, cur = "", ""
			}
			snap, _ := p.Snapshot()
			var got []string
			for _, c := range snap.Connections {
				got = append(got, c.Name)
			}
			if !slices.Equal(got, names) {
				t.Fatalf("iter %d step %d: stored %q, want %q", iter, step, got, names)
			}
		}
	}
}

// e2e016b: 撤销 after 移入回收站 brings back every host it trashed, one or many, and touches no other.

func TestPropTrashUndoRestoresEveryHostTrashed(t *testing.T) {
	r := pmRand(20)
	for iter := range 12 {
		p := newPlatform(t)
		n := 3 + r.IntN(5)
		for i := range n {
			saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("tr%d", i), Host: "h", User: "u", Deleted: i == 0})
		}
		a, _ := start(p)
		mt := manager(a)
		picked := r.Perm(n - 1)[:1+r.IntN(n-1)] // never the host already in the bin
		for i, j := range picked {
			tile, _ := pmTile(mt, fmt.Sprintf("tr%d", j+1))
			b := tile.Bounds
			if i == 0 {
				pmClickAt(mt, b)
			} else {
				mt.ClickAtWith(ui.Cmd, b.X+b.W/2, b.Y+b.H/2)
			}
		}
		if len(picked) == 1 {
			click(t, mt, "更多操作")
			if e := mt.ChooseMenuItem("移入回收站"); e != nil {
				t.Fatal(e, mt.Menu())
			}
		} else {
			click(t, mt, "移入回收站")
		}
		deleted := func() []bool {
			snap, _ := p.Snapshot()
			out := make([]bool, n)
			for _, c := range snap.Connections {
				var i int
				fmt.Sscanf(c.ID, "id-%d", &i)
				out[i] = c.Deleted
			}
			return out
		}
		got := deleted()
		for i := range n {
			want := i == 0 || slices.Contains(picked, i-1)
			if got[i] != want {
				t.Fatalf("iter %d: trashed %v of %v, want %v", iter, got, picked, want)
			}
		}
		click(t, mt, "撤销")
		got = deleted()
		for i := range n {
			if got[i] != (i == 0) {
				t.Fatalf("iter %d: after 撤销 %v (picked %v)", iter, got, picked)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// be03178: batch binding leaves each host's proxy alone unless a proxy is chosen, applies the method chosen,
// and never touches a host outside the batch.

func TestPropBatchBindingKeepsProxiesAndOtherHosts(t *testing.T) {
	r := pmRand(21)
	for iter := range 12 {
		p := newPlatform(t)
		proxies := []string{"", "px1", "px2"}
		for _, id := range proxies[1:] {
			if e := p.SaveProxy(model.Proxy{ID: id, Name: "代理" + id, Kind: "socks5", Host: "127.0.0.1", Port: 1080}, nil); e != nil {
				t.Fatal(e)
			}
		}
		n := 3 + r.IntN(5)
		before := map[string]model.Connection{}
		for i := range n {
			c := saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("b%d", i), Host: "h", User: "u", Auth: []string{"password", "agent"}[r.IntN(2)], ProxyID: proxies[r.IntN(3)]})
			before[c.ID] = c
		}
		a, _ := start(p)
		mt := manager(a)
		picked := r.Perm(n)[:2+r.IntN(n-1)]
		for i, j := range picked {
			tile, _ := pmTile(mt, fmt.Sprintf("b%d", j))
			b := tile.Bounds
			if i == 0 {
				pmClickAt(mt, b)
			} else {
				mt.ClickAtWith(ui.Cmd, b.X+b.W/2, b.Y+b.H/2)
			}
		}
		click(t, mt, "绑定认证…")
		auth := []string{"", "password", "agent"}[r.IntN(3)]
		if label := map[string]string{"password": "密码", "agent": "SSH Agent"}[auth]; label != "" {
			o, ok := pmAccess(mt, ui.RoleRadio, label)
			if !ok {
				t.Fatal("no method", label, mt.Texts())
			}
			pmClickAt(mt, o.Bounds)
		}
		proxy := "keep"
		if r.IntN(2) == 0 {
			proxy = proxies[r.IntN(3)]
			choose(t, mt, "代理", map[string]string{"": "不使用代理", "px1": "代理px1", "px2": "代理px2"}[proxy])
		}
		click(t, mt, fmt.Sprintf("应用到 %d 个主机", len(picked)))
		snap, _ := p.Snapshot()
		for _, c := range snap.Connections {
			was := before[c.ID]
			var i int
			fmt.Sscanf(c.ID, "id-%d", &i)
			if !slices.Contains(picked, i) {
				if c.Auth != was.Auth || c.ProxyID != was.ProxyID || c.User != was.User || c.KeyID != was.KeyID || c.CredentialID != was.CredentialID {
					t.Fatalf("iter %d: %s outside the batch changed: %+v → %+v", iter, c.Name, was, c)
				}
				continue
			}
			wantProxy, wantAuth := was.ProxyID, was.Auth
			if proxy != "keep" {
				wantProxy = proxy
			}
			if auth != "" {
				wantAuth = auth
			}
			if c.ProxyID != wantProxy || c.Auth != wantAuth {
				t.Fatalf("iter %d: %s proxy %q auth %q, want %q %q (was %q %q, chose %q %q)", iter, c.Name, c.ProxyID, c.Auth, wantProxy, wantAuth, was.ProxyID, was.Auth, proxy, auth)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// bd14b50: no file of the presentation package imports os (the architecture rule the fix restored); checked
// over every source file, so a new file cannot slip it back in.

func TestPropPresentationPackageNeverImportsOS(t *testing.T) {
	files, e := filepath.Glob("*.go")
	if e != nil || len(files) < 10 {
		t.Fatal(files, e)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, e := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if e != nil {
			t.Fatal(e)
		}
		for _, im := range src.Imports {
			if p := strings.Trim(im.Path.Value, `"`); p == "os" || p == "os/exec" || p == "os/signal" {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 06c206f: a model of where toasts show: a result tagged for the editor, after a save asked for in the editor
// window, shows in that window while it is open and in the main window once it closed; every other result
// shows in the main window. Never in two.

func TestPropToastsShowInTheWindowTheirModelSays(t *testing.T) {
	r := pmRand(22)
	for iter := range 4 {
		p := newPlatform(t)
		a := appui.New(p)
		tt := ui.NewTester(a.View, 1280, 800)
		a.ShowEditor, a.HideEditor = func() {}, func() {}
		ed := ui.NewTester(a.EditorView, 900, 640)
		st := ui.NewTester(a.SettingsView, 880, 1800)
		session(t, p, tt, "one", "one", remoteHost("one"))
		p.events = append(p.events, appui.Event{Editor: &appui.EditorResult{Session: "one", Document: remoteedit.Document{Path: "/etc/a.conf", Text: "a=1\n"}}})
		tt.Frame()
		click(t, tt, "在新窗口打开")
		tt.Frame()
		ed.Frame()
		if !ed.HasText("a.conf") {
			t.Fatal("the editor window shows no document", ed.Texts())
		}
		click(t, ed, "保存") // asked in the window: its results belong there
		windowed := true
		for step := range 14 {
			if windowed && step > 3 && r.IntN(6) == 0 {
				if !a.EditorMayClose() {
					t.Fatal("a clean editor refused to close")
				}
				windowed = false
				continue
			}
			forEditor := r.IntN(2) == 0
			msg := fmt.Sprintf("结果%d-%d", iter, step)
			p.events = append(p.events, appui.Event{Message: msg, ForEditor: forEditor})
			ed.Frame()
			st.Frame()
			tt.Frame()
			ed.Frame()
			st.Frame()
			inEditor := forEditor && windowed
			if tt.HasText(msg) == inEditor || ed.HasText(msg) != inEditor || st.HasText(msg) {
				t.Fatalf("iter %d step %d: %q (editor %v, windowed %v) shown in main=%v editor=%v settings=%v", iter, step, msg, forEditor, windowed, tt.HasText(msg), ed.HasText(msg), st.HasText(msg))
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 9c273f0 (settings window): a model of 使用自签名证书: sign-in sends the pin the user can see (the server's
// fingerprint read for the address typed, while the switch is on) and nothing otherwise; a late answer after
// the switch went off, or for another address, never pins.

func TestPropSyncSignInSendsOnlyTheVisiblePin(t *testing.T) {
	r := pmRand(23)
	fingerprint := func() string {
		parts := make([]string, 32)
		for i := range parts {
			parts[i] = fmt.Sprintf("%02X", r.IntN(256))
		}
		return strings.Join(parts, ":")
	}
	for iter := range 6 {
		a, p, tt, st := settingsFixture(t)
		a.Cloud = true
		st.Frame()
		click(t, st, "云同步")
		server := fmt.Sprintf("https://panel%d.example:8443", iter)
		click(t, st, "服务器地址")
		st.Type(server)
		click(t, st, "用户名")
		st.Type("admin")
		advanced, pin, sent := false, "", 0
		for step := range 24 {
			var did string
			switch r.IntN(6) {
			case 0:
				clickLast(t, st, "使用自签名证书")
				st.Frame()
				advanced, did = !advanced, "toggle"
				if !advanced {
					pin = ""
				}
			case 1:
				did = "read"
				if advanced && st.HasText("读取证书指纹") {
					click(t, st, "读取证书指纹")
				}
			case 2, 3:
				fp, srv, trusted := fingerprint(), server, r.IntN(6) == 0
				if r.IntN(4) == 0 {
					srv = "https://elsewhere.example:8443"
				}
				p.events = append(p.events, appui.Event{SyncCert: &appui.SyncCert{Server: srv, Fingerprint: fp, Trusted: trusted}})
				tt.Frame()
				st.Frame()
				did = fmt.Sprintf("answer for %s trusted=%v", srv, trusted)
				if advanced && srv == server {
					if trusted {
						advanced, pin = false, ""
					} else {
						pin = fp
					}
				}
			default:
				click(t, st, "密码")
				st.Type("pw")
				click(t, st, "登录")
				sent++
				want := ""
				if advanced {
					want = pin
				}
				if len(p.pins) != sent || p.pins[sent-1] != want {
					t.Fatalf("iter %d step %d: sign-in %d sent pins %q, want %q last (switch on %v)", iter, step, sent, p.pins, want, advanced)
				}
				did = "sign in"
			}
			if on, _ := pmAccess(st, ui.RoleSwitch, "使用自签名证书"); on.Checked != advanced {
				t.Fatalf("iter %d step %d (%s): switch shows %v, want %v", iter, step, did, on.Checked, advanced)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariant: the recent list (最近连接, the 「+」 menu, the tray) is most recent first, holds each
// host once and at most 20, and is what the profile keeps. A random walk of connections against an MRU model.

func TestPropRecentHostsAreAnMRUList(t *testing.T) {
	r := pmRand(24)
	p := newPlatform(t)
	var ids []string
	for i := range 30 {
		c := saveHost(t, p, model.Connection{ID: fmt.Sprintf("id-%02d", i), Name: fmt.Sprintf("r%02d", i), Host: "h", User: "u", Deleted: i%7 == 3})
		ids = append(ids, c.ID)
	}
	a, tt := start(p)
	var mru []string
	for step := range 120 {
		i := r.IntN(len(ids))
		before := len(p.connects)
		a.TrayConnect(ids[i])
		tt.Frame()
		if i%7 == 3 { // in the recycle bin: not connected, not recorded
			if len(p.connects) != before {
				t.Fatalf("step %d: a deleted host connected", step)
			}
		} else {
			mru = append([]string{ids[i]}, slices.DeleteFunc(mru, func(s string) bool { return s == ids[i] })...)
			mru = mru[:min(len(mru), 20)]
		}
		if got := p.UIState("recent"); got != strings.Join(mru, "\n") {
			t.Fatalf("step %d: recent %q, want %q", step, got, mru)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariant: opening a saved host's form and leaving it is no edit, whatever the host holds (odd
// tags, keepalive modes, encodings, colors, notes…): 取消 asks nothing; and saving the untouched form stores
// the host as it was.

func TestPropUntouchedHostFormIsNoEdit(t *testing.T) {
	r := pmRand(25)
	checked := 0
	defer func() {
		if checked < 12 {
			t.Errorf("only %d generated hosts were kept by the store", checked)
		}
	}()
	for iter := range 24 {
		p := newPlatform(t)
		k, _ := p.GenerateKey("ops", "ed25519")
		if e := p.SaveProxy(model.Proxy{ID: "px", Name: "跳板", Kind: "socks5", Host: "127.0.0.1", Port: 1080}, nil); e != nil {
			t.Fatal(e)
		}
		if e := p.SaveFolder(model.Folder{ID: "f", Name: "生产"}); e != nil {
			t.Fatal(e)
		}
		c := model.Connection{
			ID: "id-x", Name: "odd-" + pmWord(r, 1, 6), Host: pmWord(r, 2, 8) + ".example", Port: 1 + r.IntN(65535), User: "u" + pmWord(r, 0, 4),
			Auth:          []string{"password", "agent", "keyboard", "key"}[r.IntN(4)],
			Encoding:      []string{"utf-8", "gbk", "big5", "shift_jis", "gb18030", "", "UTF8"}[r.IntN(7)],
			Backspace:     []string{"", "ascii-delete"}[r.IntN(2)],
			DeleteMode:    []string{"", "ascii-delete", "ascii-backspace"}[r.IntN(3)],
			Monitor:       r.IntN(2) == 0,
			Favorite:      r.IntN(2) == 0,
			UseKnownHosts: r.IntN(2) == 0,
			Color:         []string{"", "#ef4444", "#3b82f6", "#123456"}[r.IntN(4)],
			Notes:         []string{"", "line one\nline two", "  padded  "}[r.IntN(3)],
			Fingerprint:   []string{"", "SHA256:abc"}[r.IntN(2)],
			ProxyID:       []string{"", "px"}[r.IntN(2)],
			FolderID:      []string{"", "f"}[r.IntN(2)],
		}
		if c.Auth == "key" {
			c.KeyID = k.ID
		}
		if r.IntN(2) == 0 {
			c.Tags = []string{"web", "db"}[:1+r.IntN(2)]
		}
		switch r.IntN(5) {
		case 4: // an interval with no switch, as a record written by another client may hold
			n := 1 + r.IntN(3600)
			c.KeepaliveIntervalSec = &n
		case 1:
			n, on := 1+r.IntN(3600), true
			c.KeepaliveEnabled, c.KeepaliveIntervalSec, c.Keepalive = &on, &n, n
		case 2:
			off, zero := false, 0
			c.KeepaliveEnabled, c.KeepaliveIntervalSec = &off, &zero
		case 3:
			c.Keepalive = 1 + r.IntN(3600) // as 1.x saved it
		}
		if e := p.SaveConnection(c, nil); e != nil {
			continue // not a host the store keeps
		}
		checked++
		saved := stored(t, p, c.Name)
		a, _ := start(p)
		mt := manager(a)
		tile, _ := pmTile(mt, c.Name)
		pmClickAt(mt, tile.Bounds)
		click(t, mt, "编辑…")
		mt.Frame()
		mt.Frame()
		click(t, mt, "取消")
		if mt.HasText("放弃未保存的修改？") || mt.HasText("编辑主机") {
			t.Fatalf("iter %d: the untouched form of %+v counts as edited", iter, saved)
		}
		click(t, mt, "编辑…")
		mt.Frame()
		pmClickField(t, mt, "名称")
		mt.Key(ui.Cmd, ui.KeyS)
		// The host as it behaves: keepalive by its effect (a 1.x interval may be written out explicitly).
		view := func(c model.Connection) string {
			inherit, every := c.KeepaliveEnabled == nil && c.Keepalive == 0, c.EffectiveKeepalive()
			c.Meta, c.KeepaliveEnabled, c.KeepaliveIntervalSec, c.Keepalive = model.Meta{}, nil, nil, 0
			return fmt.Sprintf("%+v inherit=%v every=%d", c, inherit, every)
		}
		if after := stored(t, p, c.Name); view(after) != view(saved) {
			t.Fatalf("iter %d: saving the untouched form changed the host:\n%s\n%s", iter, view(saved), view(after))
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariant: what the settings window shows is what is saved: after any sequence of switches flipped
// across the pages, a fresh start on the same profile shows every switch as the open window does.

func TestPropSettingsSwitchesShowWhatIsSaved(t *testing.T) {
	r := pmRand(26)
	pages := []string{"窗口行为", "文件传输", "远程编辑", "终端", "网络工具"}
	switches := func(st *ui.Tester) map[string]bool {
		out := map[string]bool{}
		for _, page := range pages {
			click(t, st, page)
			for _, v := range st.AccessAll() {
				if v.Role == ui.RoleSwitch && !v.Disabled {
					out[page+"/"+v.Name] = v.Checked
				}
			}
		}
		return out
	}
	for iter := range 4 {
		p := newPlatform(t)
		a, tt := start(p)
		st := ui.NewTester(a.SettingsView, 880, 1800)
		names := slices.Sorted(func(yield func(string) bool) {
			for k := range switches(st) {
				if !yield(k) {
					return
				}
			}
		})
		for range 12 {
			at := names[r.IntN(len(names))]
			page, name, _ := strings.Cut(at, "/")
			click(t, st, page)
			flip(t, st, name)
			st.Frame()
			for range 3 { // a question some switches ask: backing out keeps both sides as they were
				if _, ok := pmAccess(st, ui.RoleAlertDialog, ""); !ok && !st.HasText("取消") {
					break
				}
				st.Key(0, ui.KeyEscape)
			}
			tt.Frame()
		}
		shown := switches(st)
		b := appui.New(p)
		again := switches(ui.NewTester(b.SettingsView, 880, 1800))
		for k, v := range shown {
			if again[k] != v {
				t.Fatalf("iter %d: %s shows %v, after a restart %v", iter, k, v, again[k])
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 9c273f0 (settings window): a value still being typed lives in the draft until it holds up: whatever else is
// changed and saved meanwhile, on any page, the half-typed text stays as typed and keeps its problem banner.

func TestPropHalfTypedSettingSurvivesOtherSaves(t *testing.T) {
	r := pmRand(27)
	for iter := range 4 {
		a, p, _, st := settingsFixture(t)
		p.agent.URL = "http://127.0.0.1:7801/mcp"
		click(t, st, "远程编辑")
		click(t, st, "外部编辑器参数")
		typed := ` --title "` + pmWord(r, 1, 6)
		st.Type(typed)
		has(t, st, "引号没有闭合")
		var targets [][2]string // page, switch
		for _, page := range []string{"窗口行为", "文件传输", "终端", "网络工具"} {
			click(t, st, page)
			for _, v := range st.AccessAll() {
				if v.Role == ui.RoleSwitch && !v.Disabled {
					targets = append(targets, [2]string{page, v.Name})
				}
			}
		}
		for step := range 10 {
			if r.IntN(3) == 0 {
				click(t, st, "Agent")
				click(t, st, []string{"前台", "后台"}[r.IntN(2)])
			} else {
				at := targets[r.IntN(len(targets))]
				click(t, st, at[0])
				flip(t, st, at[1])
				if st.HasText("取消") {
					st.Key(0, ui.KeyEscape)
				}
			}
			for range 2 {
				st.Frame()
			}
			if !st.HasText("引号没有闭合") {
				t.Fatalf("iter %d step %d: the problem banner went", iter, step)
			}
			click(t, st, "远程编辑")
			if v, _ := pmAccess(st, ui.RoleTextField, "外部编辑器参数"); v.Value != typed {
				t.Fatalf("iter %d step %d: the half-typed %q became %q", iter, step, typed, v.Value)
			}
			if a.Prefs.EditorArgs == typed {
				t.Fatalf("iter %d step %d: the half-typed value was saved", iter, step)
			}
		}
	}
}

// 9c273f0 (settings window): a platform wake (a sync or agent change with no event) reaches the settings window
// through the main window's next frame, and the settings window asks for no frame otherwise. A model over
// random interleavings of wakes and the two windows' frames.

func TestPropPlatformWakesReachTheSettingsWindow(t *testing.T) {
	r := pmRand(28)
	_, p, tt, st := settingsFixture(t)
	click(t, st, "Agent")
	tt.Frame()
	st.Frame()
	woken, owed := false, false
	for step := range 200 {
		switch r.IntN(3) {
		case 0:
			p.Invalidate()
			woken = true
		case 1:
			tt.Frame()
			if woken {
				woken, owed = false, true
			}
		default:
			st.Frame()
			owed = false
		}
		if st.FramePending() != owed {
			t.Fatalf("step %d: settings window wants a frame %v, want %v", step, st.FramePending(), owed)
		}
	}
}

// 9c273f0 (settings window): with the MCP service off there is nothing to stop or approve, whatever state the
// gateway was left in: no 紧急停止 row, and no auto-approval choice takes; with it on, the stop row is there.

func TestPropAgentPageOffersStopAndApprovalOnlyWhileServing(t *testing.T) {
	r := pmRand(29)
	for iter := range 12 {
		_, p, _, st := settingsFixture(t)
		on := r.IntN(2) == 0
		p.agent = appui.AgentOverview{Halted: r.IntN(2) == 0}
		if on {
			p.agent.URL = "http://127.0.0.1:7801/mcp"
		}
		click(t, st, "Agent")
		stop := st.HasText("紧急停止") || st.HasText("恢复 Agent") || st.HasText("立即停止")
		if stop != on {
			t.Fatalf("iter %d: serving %v (halted %v), stop row shown %v", iter, on, p.agent.Halted, stop)
		}
		if !on {
			for _, choice := range []string{"15 分钟", "1 小时", "直到退出", "始终"} {
				if o, ok := pmAccess(st, ui.RoleRadio, choice); ok {
					pmClickAt(st, o.Bounds)
					st.Frame()
				}
			}
			if len(p.autoSet) != 0 || st.HasText("始终自动批准？") {
				t.Fatalf("iter %d: auto-approval set with the service off: %v", iter, p.autoSet)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariant: a monitor reading's color is a function of the number it shows: two readings that read
// the same are colored the same. Driven through the CPU reading, whose percentage is fractional in real use
// (a /proc/stat delta), as memory's is; a disk's comes from df as a whole number and cannot hit this.

func TestPropMonitorReadingsThatReadAlikeAreColoredAlike(t *testing.T) {
	_, p, tt := fixture(t)
	session(t, p, tt, "one", "one", remoteHost("one"))
	sample := 0
	// color returns the colors of the CPU reading's text and of its bar's fill at percent.
	color := func(percent float64) (text, bar ui.Color) {
		sample++
		snap := monitorSnapshot(tt.Now().Add(time.Duration(sample)*time.Second), 0)
		snap.CPUPercent = percent // the disk stays at its whole 74%
		p.events = append(p.events, appui.Event{Monitor: &appui.MonitorResult{Session: "one", Snapshot: snap}})
		tt.Frame()
		at, ok := tt.Find(fmt.Sprintf("%.0f%%", percent))
		if !ok {
			t.Fatalf("no reading for %.2f in %q", percent, tt.Texts())
		}
		text, _ = pmStrongest(tt, at, pmPixel(tt, at.X+1, at.Y+1))
		m, ok := tt.AccessByRole(ui.RoleMeter, "CPU")
		if !ok {
			t.Fatalf("no CPU meter in %q", tt.Texts())
		}
		return text, pmPixel(tt, m.Bounds.X+4, m.Bounds.Y+m.Bounds.H/2)
	}
	r := pmRand(11)
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
		for _, threshold := range []float64{70, 90} {
			// Every reading that shows the threshold, from the tie below it (round half to even) up, and a
			// few random ones in that band.
			readings := []float64{threshold - 0.5, threshold - 0.4, threshold - 0.1, threshold, threshold + 0.1, threshold + 0.4, threshold + 0.5}
			for range 6 {
				readings = append(readings, threshold-0.5+r.Float64())
			}
			wantText, wantBar := color(threshold)
			for _, pc := range readings {
				if fmt.Sprintf("%.0f", pc) != fmt.Sprintf("%.0f", threshold) {
					continue
				}
				if a, b := color(pc); !pmNear(a, wantText, 3) || !pmNear(b, wantBar, 3) {
					t.Fatalf("dark=%v: %.2f%% and %.0f%% both read %.0f%%, colored %v/%v (text/bar) and %v/%v", dark, pc, threshold, threshold, a, b, wantText, wantBar)
				}
			}
		}
	}
}
