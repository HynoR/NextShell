package appui_test

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// queuePlatform answers its requests as the gateway does: a decided one leaves the list.
type queuePlatform struct {
	*servicesPlatform
	approved []string
}

func (p *queuePlatform) AgentRespond(id string, approve bool) {
	if approve {
		p.approved = append(p.approved, id)
	}
	p.drop(id)
}
func (p *queuePlatform) drop(id string) {
	var left []agent.Pending
	for _, q := range p.agent.Pending {
		if q.ID != id {
			left = append(left, q)
		}
	}
	p.agent.Pending = left
}

// script is a command of n lines.
func script(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("install -m 0644 build/conf.d/site-%02d.conf /srv/app/conf.d/ && echo ok", i+1)
	}
	return strings.Join(lines, "\n")
}

// pendingViews are the two places that draw the cards: the settings page and the activity column.
func pendingViews(t *testing.T, commands ...string) map[string]func() (*queuePlatform, *ui.Tester) {
	build := func(open func(*appui.App, *queuePlatform) *ui.Tester) func() (*queuePlatform, *ui.Tester) {
		return func() (*queuePlatform, *ui.Tester) {
			p := &queuePlatform{servicesPlatform: &servicesPlatform{fakePlatform: newPlatform(t)}}
			p.agent.URL = "http://127.0.0.1:7801/mcp"
			a := appui.New(p)
			tt := open(a, p)
			a.Clock = tt.Now
			for i, cmd := range commands {
				p.agent.Pending = append(p.agent.Pending, agent.Pending{ID: fmt.Sprint("r", i), Client: "claude", Tool: "exec", TargetName: "prod-web-01", Summary: cmd, ExpiresAt: tt.Now().Add(2 * time.Minute)})
			}
			tt.Frame()
			return p, tt
		}
	}
	return map[string]func() (*queuePlatform, *ui.Tester){
		"settings": build(func(a *appui.App, p *queuePlatform) *ui.Tester {
			tt := ui.NewTester(a.SettingsView, 880, 900)
			click(t, tt, "Agent")
			return tt
		}),
		"activity": build(func(a *appui.App, p *queuePlatform) *ui.Tester {
			tt := ui.NewTester(a.View, 1280, 900)
			session(t, p.fakePlatform, tt, "s1", "prod-web-01", model.Connection{Name: "prod-web-01", Host: "10.0.0.1", User: "root"})
			click(t, tt, "Agent 活动")
			return tt
		}),
	}
}

func center(t *testing.T, tt *ui.Tester, text string) (x, y float32) {
	t.Helper()
	r, ok := tt.Find(text)
	if !ok {
		t.Fatalf("missing %q in %q", text, tt.Texts())
	}
	return r.X + r.W/2, r.Y + r.H/2
}

func TestDoubleClickOnApproveDoesNotReachTheNextCard(t *testing.T) {
	for name, open := range pendingViews(t, "uptime", "df -h", "free -m") {
		t.Run(name, func(t *testing.T) {
			p, tt := open()
			x, y := center(t, tt, "批准")
			tt.ClickAt(x, y)
			if len(p.approved) != 0 {
				t.Fatal("a card approved as it appeared")
			}
			tt.Advance(700 * time.Millisecond)
			tt.ClickAt(x, y)
			tt.Frame()
			if nx, ny := center(t, tt, "批准"); nx != x || ny != y {
				t.Fatal("the next card is not where the first was: the test proves nothing", x, y, nx, ny)
			}
			tt.ClickAt(x, y)
			if got := fmt.Sprint(p.approved); got != "[r0]" {
				t.Fatal("the second click approved the next request", got)
			}
			// The frame that lets it be approved comes by itself; the repaint of the countdown holds nothing back.
			tt.Advance(700 * time.Millisecond)
			tt.Advance(300 * time.Millisecond)
			tt.ClickAt(x, y)
			if got := fmt.Sprint(p.approved); got != "[r0 r1]" {
				t.Fatal("not approvable after the hold", got)
			}
		})
	}
}

// At the end of a scrolled page the last card's leaving brings the one above it down to the pointer.
func TestDoubleClickOnTheLastCardDoesNotReachTheOneAbove(t *testing.T) {
	for name, open := range pendingViews(t, strings.Split(strings.Repeat("uptime,", 9)+"uptime", ",")...) {
		t.Run(name, func(t *testing.T) {
			p, tt := open()
			x, y := center(t, tt, "批准")
			for range 20 {
				tt.Scroll(x, y, 0, 300)
			}
			tt.Advance(700 * time.Millisecond)
			last := func() (x, y float32) {
				for _, i := range tt.AccessAll() {
					if i.Role == ui.RoleButton && i.Name == "批准" {
						x, y = i.Bounds.X+i.Bounds.W/2, i.Bounds.Y+i.Bounds.H/2
					}
				}
				return x, y
			}
			x, y = last()
			tt.ClickAt(x, y)
			tt.ClickAt(x, y)
			if got := fmt.Sprint(p.approved); got != "[r9]" {
				t.Fatal("approved", got)
			}
			tt.Advance(700 * time.Millisecond)
			tt.ClickAt(x, y)
			if got := fmt.Sprint(p.approved); got != "[r9 r8]" {
				t.Fatal("the card above is not where the last was: the test proves nothing", got)
			}
		})
	}
}

func TestEnterOnApproveDoesNotReachTheNextCard(t *testing.T) {
	for name, open := range pendingViews(t, "uptime", "df -h") {
		t.Run(name, func(t *testing.T) {
			p, tt := open()
			tt.Advance(700 * time.Millisecond)
			focusApprove(t, tt)
			tt.Key(0, ui.KeyEnter)
			tt.Key(0, ui.KeyEnter)
			tt.Key(0, ui.KeySpace)
			if got := fmt.Sprint(p.approved); got != "[r1]" {
				t.Fatal("approved", got)
			}
			// A request that expires moves the focused card up: Enter waits as well.
			p.agent.Pending = append(p.agent.Pending, agent.Pending{ID: "r2", Client: "claude", Tool: "exec", Summary: "id", ExpiresAt: tt.Now().Add(time.Minute)})
			tt.Advance(700 * time.Millisecond)
			focusApprove(t, tt)
			p.drop("r0")
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			if got := fmt.Sprint(p.approved); got != "[r1]" {
				t.Fatal("approved as it moved", got)
			}
		})
	}
}

// focusApprove gives the keyboard to the last 批准, as Shift+Tab reaches it.
func focusApprove(t *testing.T, tt *ui.Tester) {
	t.Helper()
	tt.Key(ui.Shift, ui.KeyTab)
	for i := 0; i < 80 && !tt.Focused("批准"); i++ {
		tt.Key(ui.Shift, ui.KeyTab)
	}
	if !tt.Focused("批准") {
		t.Fatal("the keyboard does not reach 批准")
	}
}

// A long command scrolls in its card: the buttons stay in reach, the whole text can be read and copied, and
// the wheel goes on to the page at its end.
func TestLongCommandScrollsInsideItsCard(t *testing.T) {
	long := script(30)
	for name, open := range pendingViews(t, long, "uptime") {
		t.Run(name, func(t *testing.T) {
			_, tt := open()
			text, ok := tt.Find(long)
			if !ok {
				t.Fatal("the command was shortened")
			}
			_, deny := center(t, tt, "拒绝")
			if text.H > 200 || deny-text.Y > 200 {
				t.Fatal("the buttons are pushed away", text, deny)
			}
			// The first lines as drawn: Find gives the box of what shows, which does not move.
			drawn := func() string {
				img := tt.Image()
				return string(img.Pix[img.PixOffset(0, int(text.Y)):img.PixOffset(0, int(text.Y)+60)])
			}
			x, y := text.X+40, text.Y+40
			tt.Move(x, y)
			top := drawn()
			tt.Scroll(x, y, 0, 60)
			if drawn() == top {
				t.Fatal("the wheel does not scroll the command")
			}
			if _, d := center(t, tt, "拒绝"); d != deny {
				t.Fatal("the card moved with the command")
			}
			tt.ClickAt(x, y)
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(ui.Cmd, ui.KeyC)
			if tt.Clipboard() != long {
				t.Fatalf("copied %q", tt.Clipboard())
			}
			tt.SetSize(1280, 420) // little room: the page itself scrolls
			for range 40 {
				tt.Scroll(x, y, 0, 200)
			}
			if r, _ := tt.Find("拒绝"); r.Y+r.H/2 >= deny {
				t.Fatal("the page does not scroll on at the end of the command", r.Y, deny)
			}
		})
	}
}

// The words of a client that wants to be long do not push the buttons away either.
func TestLongReasonAndTargetAreClipped(t *testing.T) {
	for name, open := range pendingViews(t, "uptime") {
		t.Run(name, func(t *testing.T) {
			p, tt := open()
			_, before := center(t, tt, "拒绝")
			q := &p.agent.Pending[0]
			q.Client, q.TargetName, q.Reason = strings.Repeat("claude ", 200), strings.Repeat("prod ", 400), strings.Repeat("why\n", 75)
			q.Tier, q.Why = "risky", strings.Repeat("sudo; ", 300)
			tt.Frame()
			if _, after := center(t, tt, "拒绝"); after-before > 300 {
				t.Fatal("the buttons are pushed away", before, after)
			}
		})
	}
}

// The cards with a long and a short command, for looking at: NEXTSHELL_SHOTS names the folder.
func TestPendingCardShots(t *testing.T) {
	dir := os.Getenv("NEXTSHELL_SHOTS")
	if dir == "" {
		t.Skip("NEXTSHELL_SHOTS is not set")
	}
	os.MkdirAll(dir, 0o755)
	for name, open := range pendingViews(t, script(30), "systemctl restart nginx") {
		for theme, dark := range map[string]bool{"light": false, "dark": true} {
			p, tt := open()
			for i, reason := range []string{"更新站点配置", "让新配置生效"} {
				p.agent.Pending[i].Reason = reason
			}
			p.agent.Pending[1].Tier, p.agent.Pending[1].Why = "risky", "changes services or packages"
			tt.SetDark(dark)
			for _, state := range []string{"held", "ready"} {
				tt.Frame()
				f, e := os.Create(filepath.Join(dir, "pending-"+name+"-"+theme+"-"+state+".png"))
				if e != nil {
					t.Fatal(e)
				}
				png.Encode(f, tt.Image())
				f.Close()
				tt.Advance(time.Second)
			}
		}
	}
}
