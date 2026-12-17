package appui

// Property tests for the shell of the app: tabs, editor tabs, tab strip, activity column, title bar,
// command bar, palette, notices and welcome page. Each test names the fix commit(s) whose bug it would
// have caught; the generators are seeded so a failure repeats.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	mrand "math/rand"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/transfer"
)

// shellP is a Platform that records what the shell asks of it. Anything a test does not expect the app to
// call panics through the nil embedded interface, which shows the test reached further than it meant to.
type shellP struct {
	Platform
	snap      Snapshot
	prefs     model.Preferences
	exited    map[string]bool
	events    []Event
	jobs      []transfer.Job
	edits     []remoteedit.Live
	reconnect []string
	connects  []model.Connection
	copied    []string
	saves     []string // document paths, in the order saved
	resolved  []string // live edit ids overwritten
	closed    []string
}

func (p *shellP) Snapshot() (Snapshot, error)               { return p.snap, nil }
func (p *shellP) Preferences() model.Preferences            { return p.prefs }
func (p *shellP) SavePreferences(v model.Preferences) error { p.prefs = v; return nil }
func (p *shellP) UIState(string) string                     { return "" }
func (p *shellP) SaveUIState(string, string) error          { return nil }
func (p *shellP) Exited(id string) bool                     { return p.exited[id] }
func (p *shellP) Reconnect(s *Session)                      { p.reconnect = append(p.reconnect, s.ID) }
func (p *shellP) Connect(c model.Connection)                { p.connects = append(p.connects, c) }
func (p *shellP) CopyText(s string)                         { p.copied = append(p.copied, s) }
func (p *shellP) Poll() []Event                             { e := p.events; p.events = nil; return e }
func (p *shellP) Transfers() []transfer.Job                 { return p.jobs }
func (p *shellP) LiveEdits() []remoteedit.Live              { return p.edits }
func (p *shellP) AgentOverview() AgentOverview              { return AgentOverview{} }
func (p *shellP) TerminalTitle(string) string               { return "" }
func (p *shellP) CloseSession(id string)                    { p.closed = append(p.closed, id) }
func (p *shellP) ResolveLiveEdit(id string, overwrite bool) { p.resolved = append(p.resolved, id) }
func (p *shellP) SaveRemote(_ string, d remoteedit.Document, _ string) {
	p.saves = append(p.saves, d.Path)
}

func newShellApp(p *shellP) *App {
	if p.exited == nil {
		p.exited = map[string]bool{}
	}
	return New(p)
}

// shellRand is the fixed-seed source every generator here uses.
func shellRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0x5eed)) }

// shellQuick is a testing/quick config with a fixed seed, so a failure repeats.
func shellQuick(n int) *quick.Config {
	return &quick.Config{MaxCount: n, Rand: mrand.New(mrand.NewSource(1))}
}

// shellTexts renders build once in a fresh tester and returns what it shows.
func shellTexts(w, h int, build func(c *ui.Context)) []string {
	tt := ui.NewTester(build, w, h)
	tt.Frame()
	return tt.Texts()
}

// shellNumbers are the texts that are a bare number: a section's count (labels repeat other texts).
func shellNumbers(texts []string) (out []string) {
	for _, s := range texts {
		if _, e := strconv.Atoi(s); e == nil {
			out = append(out, s)
		}
	}
	return out
}

func shellToasts(a *App) (out []string) {
	for _, w := range a.toasts {
		for _, t := range w {
			out = append(out, t.Title)
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------------
// 49d9e3f: a refused save does not name its file, so the conflict banner may open only on the document
// that was refused. Property: over any sequence of edits, single saves (one at a time), 全部保存 of the
// editor window, acknowledgements and refusals, whenever a refusal opens the banner it is on the refused
// document, and the banner never opens while two saves were in flight.
// Implicit invariant checked alongside: document keys stay unique, and every key the editor state points
// at (shown, savingKey, the one each editor window shows) is "" or a document that exists.

// bannersSince are the documents with a conflict banner that before does not have.
func bannersSince(before []string, s *editorState) (out []string) {
	for _, d := range s.documents {
		if d.conflict && !slices.Contains(before, d.Key) {
			out = append(out, d.Key)
		}
	}
	return out
}

type shellEditorModel struct {
	t        *testing.T
	a        *App
	p        *shellP
	inflight []string // keys of the saves sent and not yet answered, oldest first
}

func newShellEditorModel(t *testing.T, r *rand.Rand) *shellEditorModel {
	p := &shellP{}
	a := newShellApp(p)
	m := &shellEditorModel{t: t, a: a, p: p}
	hosts := 1 + r.IntN(3)
	for h := range hosts {
		id := fmt.Sprintf("s%d", h)
		a.Tabs = append(a.Tabs, &Session{ID: id, Title: id, Connection: model.Connection{ID: "h" + strconv.Itoa(h), Name: id, Host: id + ".example", Port: 22, User: "u"}})
	}
	docs := 2 + r.IntN(5)
	for i := range docs {
		s := a.Tabs[r.IntN(len(a.Tabs))].ID
		a.receiveDocument(opened(s, fmt.Sprintf("/etc/f%d.conf", i), "v0"))
	}
	for _, d := range a.editor.documents {
		if r.IntN(3) > 0 { // most in the editor window, which 全部保存 serves
			d.Window = EditorWindow
		}
	}
	return m
}

func (m *shellEditorModel) check(step string) {
	m.t.Helper()
	s := &m.a.editor
	seen := map[string]bool{}
	for _, d := range s.documents {
		if seen[d.Key] {
			m.t.Fatalf("%s: document key %q twice", step, d.Key)
		}
		seen[d.Key] = true
	}
	for _, k := range s.pointers() {
		if *k != "" && !seen[*k] {
			m.t.Fatalf("%s: the state points at %q, which is no open document", step, *k)
		}
	}
}

func (m *shellEditorModel) step(r *rand.Rand, singleWhileBusy bool) string {
	a, s := m.a, &m.a.editor
	if len(s.documents) == 0 {
		return "none"
	}
	d := s.documents[r.IntN(len(s.documents))]
	switch r.IntN(6) {
	case 0, 1: // type
		d.Code.Insert("x")
		d.sync()
		return "edit " + d.Key
	case 2: // a single save (Cmd+S on one document)
		if !singleWhileBusy && len(m.inflight) > 0 {
			return "skip"
		}
		if !d.dirty() {
			return "skip"
		}
		n := len(m.p.saves)
		a.saveDocument(d)
		if len(m.p.saves) > n {
			m.inflight = append(m.inflight, d.Key)
		}
		return "save " + d.Key
	case 3: // 全部保存 in the editor window
		if !singleWhileBusy && len(m.inflight) > 0 {
			return "skip"
		}
		before := map[string]bool{}
		for _, x := range s.documents {
			before[x.Key] = x.dirty() && x.Window == EditorWindow
		}
		n := len(m.p.saves)
		a.saveWindow(EditorWindow)
		m.runLater()
		for _, path := range m.p.saves[n:] {
			for k, dirty := range before {
				if dirty && strings.HasSuffix(k, "\x00"+path) {
					m.inflight = append(m.inflight, k)
				}
			}
		}
		return "save all"
	case 4: // the server acknowledges the oldest save in flight
		if len(m.inflight) == 0 {
			return "skip"
		}
		k := m.inflight[0]
		m.inflight = m.inflight[1:]
		doc := s.document(k)
		if doc == nil {
			return "skip"
		}
		ack := opened(doc.Session, doc.Document.Path, doc.Text)
		ack.Saved = true
		a.receiveDocument(ack)
		return "ack " + k
	default: // the server refuses one save in flight: the remote file changed since it was opened
		if len(m.inflight) == 0 {
			return "skip"
		}
		i := r.IntN(len(m.inflight))
		k := m.inflight[i]
		busy := 0 // documents with a save in flight: two saves of one document still name it
		for j, x := range m.inflight {
			if slices.Index(m.inflight, x) == j {
				busy++
			}
		}
		m.inflight = slices.Delete(m.inflight, i, i+1)
		before := bannersSince(nil, s)
		m.p.events = append(m.p.events, Event{ForEditor: true, Message: "save: remote file changed since open"})
		a.poll()
		for _, on := range bannersSince(before, s) {
			if on != k {
				m.t.Fatalf("refusal of %q opened the banner on %q (%d saves in flight)", k, on, busy)
			}
			if busy > 1 {
				m.t.Fatalf("banner opened on %q while %d saves were in flight", k, busy)
			}
		}
		return "refuse " + k
	}
}

func (m *shellEditorModel) runLater() {
	for len(m.a.actions) > 0 {
		fns := m.a.actions
		m.a.actions = nil
		for _, fn := range fns {
			fn()
		}
	}
	// a document closed by its acknowledged save is no longer in flight in the model
	m.inflight = slices.DeleteFunc(m.inflight, func(k string) bool { return m.a.editor.document(k) == nil })
}

func TestPropShellConflictBannerOnlyOnTheRefusedSave(t *testing.T) {
	for seed := range uint64(300) {
		r := shellRand(seed)
		m := newShellEditorModel(t, r)
		var trace []string
		for range 40 {
			trace = append(trace, m.step(r, false))
			m.runLater()
			m.check(strings.Join(trace, "; "))
		}
	}
}

// The same with single saves sent while others are in flight (Cmd+S on one file, then on another, before the
// first is answered), the case the counterexample below found.
func TestPropShellConflictBannerWithSingleSavesInFlight(t *testing.T) {
	for seed := range uint64(300) {
		r := shellRand(1000 + seed)
		m := newShellEditorModel(t, r)
		var trace []string
		for range 60 {
			trace = append(trace, m.step(r, true))
			m.runLater()
			m.check(strings.Join(trace, "; "))
		}
	}
}

// Counterexample (fixed): two single saves in a row left savingKey on the second; a refusal of the first opened
// the banner on the second. Property: with saves of /a and /b in flight a refusal opens no banner; once one of
// them is acknowledged, a refusal is about the other and opens the banner on it, whichever order they went.
func TestPropShellConflictBannerTwoSingleSaves(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		for ack := -1; ack < 2; ack++ { // which save is acknowledged before the refusal; -1: neither
			p := &shellP{}
			a := newShellApp(p)
			a.Tabs = []*Session{{ID: "s", Connection: model.Connection{ID: "h", Host: "h", Port: 22}}}
			a.receiveDocument(opened("s", "/a", "1"))
			a.receiveDocument(opened("s", "/b", "1"))
			docs := a.editor.documents
			for _, i := range order {
				docs[i].Code.Insert("x")
				docs[i].sync()
				a.saveDocument(docs[i])
			}
			var want []string
			if ack >= 0 {
				r := opened("s", docs[ack].Document.Path, docs[ack].Text)
				r.Saved = true
				a.receiveDocument(r)
				want = []string{docs[1-ack].Key}
			}
			p.events = []Event{{ForEditor: true, Message: "remote file changed since open"}}
			a.poll()
			if got := bannersSince(nil, &a.editor); !slices.Equal(got, want) {
				t.Fatalf("saves in order %v, ack %d: banner on %q, want %q", order, ack, got, want)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 5744fcd: the live-edit badge counts the files unless some need a look; then it counts those, in red.
// Property: for any list of live edits, the strip button's label is 「实时编辑」, 「实时编辑 N 个文件」 or
// 「实时编辑 N 个文件，K 个需要处理」 with K = conflicts + errors, and the section header's number is K when
// K > 0, else N.

func shellLiveEdits(r *rand.Rand) []remoteedit.Live {
	states := []remoteedit.LiveState{remoteedit.Watching, remoteedit.Syncing, remoteedit.Synced, remoteedit.Conflict, remoteedit.Failed}
	var out []remoteedit.Live
	for i := range r.IntN(7) {
		l := remoteedit.Live{ID: fmt.Sprintf("e%d", i), Session: "s", Path: fmt.Sprintf("/srv/app/f%d.txt", i), State: states[r.IntN(len(states))]}
		if l.State == remoteedit.Failed {
			l.Err = "permission denied"
		}
		out = append(out, l)
	}
	return out
}

func TestPropShellLiveEditBadgeCountsTroubleElseTotal(t *testing.T) {
	r := shellRand(7)
	for range 120 {
		edits := shellLiveEdits(r)
		bad := 0
		for _, l := range edits {
			if l.State == remoteedit.Conflict || l.State == remoteedit.Failed {
				bad++
			}
		}
		if got := liveEditTrouble(edits); got != bad {
			t.Fatalf("liveEditTrouble = %d, want %d", got, bad)
		}
		p := &shellP{edits: edits}
		a := newShellApp(p)
		a.layout.rightOpen = false
		tt := ui.NewTester(a.activityColumn, 300, 600)
		tt.Frame()
		want := "实时编辑"
		switch {
		case bad > 0:
			want = fmt.Sprintf("实时编辑 %d 个文件，%d 个需要处理", len(edits), bad)
		case len(edits) > 0:
			want = fmt.Sprintf("实时编辑 %d 个文件", len(edits))
		}
		if _, ok := tt.Access(want); !ok {
			t.Fatalf("%d edits, %d bad: no strip button %q", len(edits), bad, want)
		}
		// The section header, folded: its title and its number are all it shows.
		a.activityOpen.edits = false
		texts := shellTexts(300, 200, func(c *ui.Context) { a.liveEditSection(c, edits) })
		n := len(edits)
		if bad > 0 {
			n = bad
		}
		var want2 []string
		if n > 0 {
			want2 = []string{strconv.Itoa(n)}
		}
		if got := shellNumbers(texts); !slices.Equal(got, want2) {
			t.Fatalf("%d edits, %d bad: header numbers %q in %q, want %q", len(edits), bad, got, texts, want2)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 1fd2c4e: 复制地址 copies user@host:port as the tab connects. Property: for any tab, saved or not, with
// or without a credential, the copied text is the login of the host it connects as: the saved host when
// it is still saved, else the session's own connection, with the credential's user either way.

func TestPropShellCopyAddressResolvesTheUser(t *testing.T) {
	r := shellRand(11)
	for i := range 60 {
		cred := model.Credential{ID: "cr", Name: "ops", User: "cred-user", Auth: "password"}
		conn := model.Connection{ID: "h1", Name: "web", Host: fmt.Sprintf("10.0.0.%d", i), Port: 22 + r.IntN(3), User: []string{"", "own"}[r.IntN(2)], Auth: "password"}
		if r.IntN(2) == 0 {
			conn.CredentialID = cred.ID
		}
		saved := r.IntN(3)                // 0: not saved, 1: saved, 2: saved but deleted
		session := conn                   // the tab's copy, as it connected
		if r.IntN(2) == 0 && saved == 1 { // edited since: the saved host's address wins
			conn.Host = "edited.example"
		}
		p := &shellP{}
		p.snap.Credentials = []model.Credential{cred}
		if saved > 0 {
			c := conn
			c.Deleted = saved == 2
			p.snap.Connections = []model.Connection{c}
		}
		a := newShellApp(p)
		s := &Session{ID: "s1", Title: "web", Connection: session}
		a.Tabs = []*Session{s}
		tt := ui.NewTester(func(c *ui.Context) { a.tabMenu(ui.Text(c, "tab-web"), s) }, 400, 300)
		tt.Frame()
		if e := tt.RightClick("tab-web"); e != nil {
			t.Fatal(e)
		}
		if e := tt.ChooseMenuItem("复制地址"); e != nil {
			t.Fatal(e, tt.Menu())
		}
		if len(p.copied) != 1 {
			t.Fatalf("copied %q", p.copied)
		}
		from := session
		if saved == 1 {
			from = conn
		}
		user := from.User
		if from.CredentialID != "" {
			user = cred.User
		}
		want := user + "@" + from.Address()
		if p.copied[0] != want {
			t.Fatalf("saved=%d credential=%v: copied %q, want %q", saved, from.CredentialID != "", p.copied[0], want)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 53a3b17: the command bar's hint was cut in a 1000 px window. Property: on macOS, with the left column open
// and the activity column folded (the narrowest the centre gets at the 1000 px minimum), for any tab title of
// up to 12 characters (prod-web-01), the idle placeholder is no wider than the input that shows it.

// shellHintFits renders the command bar of a tab titled title, in the centre of a 1000 px window, and returns
// the hint's width and the input's.
func shellHintFits(t *testing.T, goos, title string) (hint string, need, have float32) {
	t.Helper()
	const centre = 1000 - leftWidth - stripWidth
	old := osName
	osName = goos
	defer func() { osName = old }()
	p := &shellP{}
	a := newShellApp(p)
	s := &Session{ID: "s1", Title: title, Connection: model.Connection{ID: "h", Name: title, Host: "h", Port: 22}}
	a.Tabs, a.Active = []*Session{s}, 0
	tt := ui.NewTester(func(c *ui.Context) { a.commandBar(c, s) }, centre, 60)
	tt.Frame()
	info, ok := tt.Access("命令输入")
	if !ok {
		t.Fatal("no command input", tt.Texts())
	}
	hint = info.Placeholder
	mt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Children(func() { ui.Text(c, hint).Font("monospace").FontSize(12).SingleLine() })
	}, 4000, 40)
	mt.Frame()
	box, ok := mt.Find(hint)
	if !ok {
		t.Fatal("cannot measure", hint)
	}
	return hint, box.W, info.Bounds.W
}

func TestPropShellCommandBarHintFitsTheSmallestWindow(t *testing.T) {
	r := shellRand(13)
	letters := "abcdefghijklmnopqrstuvwxyz0123456789-."
	for range 40 {
		b := make([]byte, 1+r.IntN(12))
		for i := range b {
			b[i] = letters[r.IntN(len(letters))]
		}
		if hint, need, have := shellHintFits(t, "darwin", string(b)); need > have {
			t.Fatalf("title %q: hint %q is %.0f wide, the input %.0f", b, hint, need, have)
		}
	}
}

// Outside macOS the chords are longer (Alt+回车, Ctrl+Shift+L). Property: on every system, at 1000 px with the
// left column open, for any tab title of up to 12 characters the idle hint fits its input; it still says how to
// send and how to go back to the terminal; and where the bar is wide enough it is the whole hint.
// Counterexample (fixed): on linux with title prod-web-01 the hint was 517 px wide in a 471 px input.
func TestPropShellCommandBarHintFitsOnEverySystem(t *testing.T) {
	r := shellRand(14)
	letters := "abcdefghijklmnopqrstuvwxyz0123456789-."
	for _, goos := range []string{"linux", "windows", "darwin"} {
		titles := []string{"web", "prod", "prod-web-01"}
		for range 20 {
			b := make([]byte, 1+r.IntN(12))
			for i := range b {
				b[i] = letters[r.IntN(len(letters))]
			}
			titles = append(titles, string(b))
		}
		for _, title := range titles {
			hint, need, have := shellHintFits(t, goos, title)
			if need > have {
				t.Fatalf("%s, title %q: hint %q is %.0f wide, the input %.0f", goos, title, hint, need, have)
			}
			if !strings.HasPrefix(hint, "回车 发送 · ") || !strings.HasSuffix(hint, " 切回终端") {
				t.Fatalf("%s, title %q: hint %q lost what it says", goos, title, hint)
			}
		}
		old := osName
		osName = goos
		a := newShellApp(&shellP{})
		s := &Session{ID: "s1", Title: "web", Connection: model.Connection{ID: "h", Name: "web", Host: "h", Port: 22}}
		a.Tabs = []*Session{s}
		tt := ui.NewTester(func(c *ui.Context) { a.commandBar(c, s) }, 1600, 60)
		tt.Frame()
		info, _ := tt.Access("命令输入")
		full := "回车 发送 · " + altShortcutLabel("回车") + " 发到全部 · ↑/↓ 历史 · 双击 Ctrl 或 " + appShortcutLabel("L") + " 切回终端"
		osName = old
		if info.Placeholder != full {
			t.Fatalf("%s, a wide bar: hint %q, want %q", goos, info.Placeholder, full)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// bda06a8 + f35808d: the transfer queue. Properties, for any list of jobs:
//   - a failed card says 失败 once: no grey 「失败 …」 detail line under a failure that has its reason (the
//     red reason is the line); the grey state line shows for every other card;
//   - the header's number is the failures when there are any, else the whole queue;
//   - a card's title splits at the first arrow of its label: the first line holds no arrow, and the two lines
//     put back together are the label.

func shellJob(r *rand.Rand, i int) transfer.Job {
	states := []string{"queued", "running", "done", "failed", "cancelled"}
	files := []string{"a.zip", "db.sql", "很长的文件名-" + strings.Repeat("x", r.IntN(30)) + ".tar"}
	f := files[r.IntN(len(files))]
	labels := []string{
		"上传 " + f + " → web:/srv/www",
		"下载 " + f + " ← db:/var/backups",
		"复制 " + f + " ← a:/x → b:/y",
		"删除 web:/tmp/" + f,
		"上传 " + f,
	}
	j := transfer.Job{ID: fmt.Sprintf("j%d", i), Label: labels[r.IntN(len(labels))], State: states[r.IntN(len(states))], Attempt: 1 + r.IntN(3)}
	if r.IntN(2) == 0 {
		j.Bytes, j.Total = int64(r.IntN(5000)), int64(5000)
	}
	if j.State == "failed" && r.IntN(4) > 0 {
		j.Error = []string{"permission denied", "connection reset by peer", "no space left on device"}[r.IntN(3)]
	}
	return j
}

func TestPropShellTransferCardsSayFailedOnce(t *testing.T) {
	r := shellRand(17)
	for range 150 {
		var jobs []transfer.Job
		for i := range r.IntN(6) {
			jobs = append(jobs, shellJob(r, i))
		}
		p := &shellP{jobs: jobs}
		a := newShellApp(p)
		texts := shellTexts(300, 2000, a.transferSection)
		grey, failed, wantGrey := 0, 0, 0
		for _, j := range jobs {
			if j.State == "failed" {
				failed++
				if j.Error == "" {
					wantGrey++
				}
			}
		}
		for _, s := range texts {
			if s == "失败" || strings.HasPrefix(s, "失败 · ") {
				grey++
			}
		}
		if grey != wantGrey {
			t.Fatalf("%d grey 失败 lines, want %d (failures without a reason): %q", grey, wantGrey, texts)
		}
		// The header: title, then its number.
		n := len(jobs)
		if failed > 0 {
			n = failed
		}
		var wantN []string
		if n > 0 {
			wantN = []string{strconv.Itoa(n)}
		}
		if got := shellNumbers(texts); !slices.Equal(got, wantN) {
			t.Fatalf("header count %q, want %q in %q", got, wantN, texts)
		}
	}
}

func TestPropShellTransferTitleSplitsAtTheFirstArrow(t *testing.T) {
	parts := []string{"上传", "复制", "f.txt", "a:/x", "b:/y", " → ", " ← ", " ", "→", "服务器"}
	r := shellRand(19)
	for range 400 {
		var b strings.Builder
		for range 1 + r.IntN(7) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		label := b.String()
		texts := shellTexts(600, 100, func(c *ui.Context) {
			ui.Row(c).FillWidth().Children(func() { transferTitle(c, label) })
		})
		if len(texts) == 3 && texts[0] == label { // the column's accessible name, then its two lines
			texts = texts[1:]
		}
		if len(texts) == 0 {
			t.Fatalf("%q: nothing shown", label)
		}
		if len(texts) == 1 {
			if texts[0] != label || strings.Contains(label, " → ") || strings.Contains(label, " ← ") {
				t.Fatalf("%q shown as %q", label, texts)
			}
			continue
		}
		what, route := texts[0], texts[1]
		if strings.Contains(what, " → ") || strings.Contains(what, " ← ") {
			t.Fatalf("%q: first line %q still holds an arrow", label, what)
		}
		if what+" "+route != label {
			t.Fatalf("%q split as %q + %q", label, what, route)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 5d2cf77, cb85a8b, d4891f5: an action that cannot be undone asks first, in red. Property over every call
// site in the package: a confirmation whose texts say something is lost (无法恢复, 丢失, 中断, 结束, 覆盖,
// 放弃, 删除) is built with confirmDanger*, never the plain confirm/confirmWith or a confirmation literal
// without danger.

func TestPropShellIrreversibleConfirmsAreDanger(t *testing.T) {
	marks := []string{"无法恢复", "丢失", "中断", "结束", "覆盖", "放弃", "删除"}
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(fset, name, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		literals := func(n ast.Node) (out []string) {
			ast.Inspect(n, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					if s, e := strconv.Unquote(l.Value); e == nil {
						out = append(out, s)
					}
				}
				if _, ok := n.(*ast.FuncLit); ok { // what run does is not what the dialog says
					return false
				}
				return true
			})
			return
		}
		lossy := func(texts []string) string {
			for _, s := range texts {
				for _, m := range marks {
					if strings.Contains(s, m) {
						return m
					}
				}
			}
			return ""
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "confirm", "confirmWith":
					checked++
					var texts []string
					for _, arg := range n.Args {
						texts = append(texts, literals(arg)...)
					}
					if m := lossy(texts); m != "" {
						t.Errorf("%s: a plain %s says %q: %q", fset.Position(n.Pos()), sel.Sel.Name, m, texts)
					}
				case "confirmDanger", "confirmDangerWith", "confirmDangerCode":
					checked++
				}
			case *ast.CompositeLit:
				if id, ok := n.Type.(*ast.Ident); !ok || id.Name != "confirmation" {
					return true
				}
				danger := false
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "danger" {
							v, isIdent := kv.Value.(*ast.Ident)
							danger = !isIdent || v.Name != "false" // danger: false is no danger
						}
					}
				}
				if m := lossy(literals(n)); m != "" && !danger {
					t.Errorf("%s: a confirmation says %q without danger", fset.Position(n.Pos()), m)
				}
			}
			return true
		})
	}
	if checked < 10 {
		t.Fatalf("only %d confirmations found: the scan is broken", checked)
	}
}

// The confirmation itself: whatever it asks, Enter backs out (the focus is on 取消) and only the action's
// button runs it. A danger one paints the action red, which the tester cannot see: the call-site scan
// above covers that half. shellConfirmEnter presses Enter on the pending question and reports whether the
// dialog closed.
func shellConfirmEnter(t *testing.T, a *App, action string) (closed bool) {
	t.Helper()
	tt := ui.NewTester(func(c *ui.Context) { a.confirmView(c, mainWindow) }, 800, 600)
	tt.Frame()
	if !tt.HasText(action) {
		t.Fatalf("no %q in the confirmation %q", action, tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	return a.dialogs.pending == nil
}

// ---------------------------------------------------------------------------------------------------
// cb85a8b: 覆盖远程文件 loses what someone else wrote, so it asks first. Property: for any list of live
// edits and any conflict card clicked, the click alone overwrites nothing; Enter on the question backs out;
// clicking 覆盖 overwrites exactly that edit, once.

func TestPropShellOverwriteRemoteAsksFirst(t *testing.T) {
	r := shellRand(23)
	for range 60 {
		edits := shellLiveEdits(r)
		var conflicts []remoteedit.Live
		for _, l := range edits {
			if l.State == remoteedit.Conflict {
				conflicts = append(conflicts, l)
			}
		}
		if len(conflicts) == 0 {
			continue
		}
		pick := r.IntN(len(conflicts))
		p := &shellP{edits: edits}
		a := newShellApp(p)
		tt := ui.NewTester(func(c *ui.Context) { a.liveEditSection(c, edits) }, 320, 2000)
		tt.Frame()
		var buttons []ui.AccessInfo
		for _, v := range tt.AccessAll() {
			if v.Name == "覆盖远程文件" {
				buttons = append(buttons, v)
			}
		}
		if len(buttons) != len(conflicts) {
			t.Fatalf("%d overwrite buttons for %d conflicts", len(buttons), len(conflicts))
		}
		b := buttons[pick].Bounds
		tt.ClickAt(b.X+b.W/2, b.Y+b.H/2)
		for len(a.actions) > 0 {
			fns := a.actions
			a.actions = nil
			for _, fn := range fns {
				fn()
			}
		}
		if len(p.resolved) != 0 {
			t.Fatalf("overwrote %q without asking", p.resolved)
		}
		if a.dialogs.pending == nil || !a.dialogs.pending.danger {
			t.Fatal("no danger question before overwriting")
		}
		q := a.dialogs.pending
		if !shellConfirmEnter(t, a, "覆盖") || len(p.resolved) != 0 {
			t.Fatal("Enter overwrote the server's file, or did not back out")
		}
		q.run()
		if !slices.Equal(p.resolved, []string{conflicts[pick].ID}) {
			t.Fatalf("overwrote %q, want [%s]", p.resolved, conflicts[pick].ID)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// d4891f5: reconnecting a live session ends what runs in it. Property: for any session (local or SSH, live
// or ended), preference (ask or not) and whether the tab closes while the question is open, requestReconnect
// (directly, from the tab's menu or from the palette) reconnects at once exactly when the session ended or it
// is an SSH tab with 不再询问; otherwise it asks
// (danger, Enter backs out), and the answer reconnects only a tab that is still open, once.

func TestPropShellReconnectAsksBeforeEndingALiveSession(t *testing.T) {
	f := func(local, exited, noConfirm, closeFirst bool, via uint8) bool {
		p := &shellP{}
		a := newShellApp(p)
		a.Prefs.NoTabConfirm = noConfirm
		s := &Session{ID: "s1", Title: "web", Local: local}
		if !local {
			s.Connection = model.Connection{ID: "h1", Name: "web", Host: "web", Port: 22}
		}
		p.exited["s1"] = exited
		a.Tabs, a.Active = []*Session{s}, 0
		switch via % 3 { // the ways the user asks: directly, the tab's menu, the palette
		case 0:
			a.requestReconnect(s)
		case 1:
			tt := ui.NewTester(func(c *ui.Context) { a.tabMenu(ui.Text(c, "tab-web"), s) }, 400, 400)
			tt.Frame()
			if tt.RightClick("tab-web") != nil || tt.ChooseMenuItem("重新连接") != nil {
				return false
			}
			fns := a.actions
			a.actions = nil
			for _, fn := range fns {
				fn()
			}
		default:
			i := slices.IndexFunc(a.paletteItems(), func(it paletteItem) bool { return it.title == "重新连接" })
			if i < 0 {
				return false
			}
			a.paletteItems()[i].run(0)
		}
		now := exited || !local && noConfirm
		if now {
			return len(p.reconnect) == 1 && a.dialogs.pending == nil
		}
		if len(p.reconnect) != 0 || a.dialogs.pending == nil || !a.dialogs.pending.danger {
			return false
		}
		q := a.dialogs.pending
		if !shellConfirmEnter(t, a, q.action) || len(p.reconnect) != 0 {
			return false
		}
		if closeFirst {
			a.Tabs = nil
		}
		q.run()
		return len(p.reconnect) == btoi(!closeFirst)
	}
	for bits := range 16 { // every combination, each way of asking
		for via := range uint8(3) {
			local, exited, noConfirm, closeFirst := bits&1 != 0, bits&2 != 0, bits&4 != 0, bits&8 != 0
			if !f(local, exited, noConfirm, closeFirst, via) {
				t.Fatalf("local=%v exited=%v noConfirm=%v closeFirst=%v via=%d", local, exited, noConfirm, closeFirst, via)
			}
		}
	}
}

// d4891f5: the close dialog with unsaved files had the focus on the button that throws them away. Property:
// for any set of tabs asked about, with or without unsaved files and live sessions, Enter in the close
// dialog throws nothing away when files are unsaved, and closes when none are.

func TestPropShellCloseDialogEnterKeepsUnsavedFiles(t *testing.T) {
	r := shellRand(29)
	for range 40 {
		p := &shellP{}
		a := newShellApp(p)
		var ids []string
		for i := range 1 + r.IntN(3) {
			id := fmt.Sprintf("s%d", i)
			a.Tabs = append(a.Tabs, &Session{ID: id, Title: id, Connection: model.Connection{ID: "h" + id, Host: id, Port: 22}})
			ids = append(ids, id)
		}
		ask := &closeAsk{ids: ids, live: r.IntN(len(ids) + 1)}
		for i := range r.IntN(3) {
			a.receiveDocument(opened(ids[r.IntN(len(ids))], fmt.Sprintf("/f%d", i), "x"))
		}
		for _, d := range a.editor.documents {
			d.Code.Insert("y")
			d.sync()
			ask.dirty = append(ask.dirty, d)
		}
		a.tabs.ask = ask
		tt := ui.NewTester(a.closeDialog, 800, 600)
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		queued := len(a.actions) > 0
		if len(ask.dirty) > 0 && queued {
			t.Fatalf("Enter queued the close of %d tabs with %d unsaved files", len(ids), len(ask.dirty))
		}
		if len(ask.dirty) > 0 && a.tabs.ask != nil { // Enter is 取消: it backs out, it does not sit there
			t.Fatalf("Enter left the close dialog open with %d unsaved files: 取消 has no focus", len(ask.dirty))
		}
		if len(ask.dirty) == 0 && !queued {
			t.Fatalf("Enter did not close %d tabs without unsaved files", len(ids))
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// d0f48dc: shortcut hints name the chord that works on each system. Properties:
//   - chord is written in one system's alphabet: ⌘⇧⌥ on macOS (no Ctrl, Shift, Alt or +), Ctrl+Shift+Alt+
//     elsewhere (no ⌘⇧⌥), modifiers in one order, ending with the key;
//   - the app's letter shortcuts carry Shift outside macOS (a plain Ctrl+letter is the shell's);
//   - no source file of the package writes a chord glyph or Ctrl+/Alt+ itself: chord's table is the one place.

func TestPropShellChordIsWrittenForOneSystem(t *testing.T) {
	f := func(bits uint8, key string, sys uint8) bool {
		goos := []string{"darwin", "linux", "windows"}[int(sys)%3]
		var mods ui.Modifiers
		for i, m := range []ui.Modifiers{ui.Cmd, ui.Shift, ui.Alt} {
			if bits&(1<<i) != 0 {
				mods |= m
			}
		}
		key = strings.Map(func(r rune) rune {
			if strings.ContainsRune("⌘⇧⌥+", r) {
				return -1
			}
			return r
		}, key)
		got := chord(goos, mods, key)
		if !strings.HasSuffix(got, key) {
			return false
		}
		prefix := strings.TrimSuffix(got, key)
		want := ""
		for i, m := range []struct{ mac, win string }{{"⌘", "Ctrl+"}, {"⇧", "Shift+"}, {"⌥", "Alt+"}} {
			if bits&(1<<i) != 0 {
				if goos == "darwin" {
					want += m.mac
				} else {
					want += m.win
				}
			}
		}
		return prefix == want
	}
	if e := quick.Check(f, shellQuick(500)); e != nil {
		t.Fatal(e)
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		old := osName
		osName = goos
		for _, k := range []string{"K", "B", "J", "T", "O", "L"} {
			got := appShortcutLabel(k)
			if goos == "darwin" && got != "⌘"+k || goos != "darwin" && got != "Ctrl+Shift+"+k {
				t.Errorf("%s: app shortcut %s reads %q", goos, k, got)
			}
		}
		if got := altShortcutLabel("回车"); goos == "darwin" && got != "⌥回车" || goos != "darwin" && got != "Alt+回车" {
			t.Errorf("%s: %q", goos, got)
		}
		osName = old
	}
}

func TestPropShellNoHandWrittenChords(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(fset, name, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "chord" {
				return false // the one table
			}
			l, ok := n.(*ast.BasicLit)
			if !ok || l.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(l.Value)
			for _, bad := range []string{"⌘", "⌥", "⇧", "Ctrl+", "Alt+", "Cmd+", "Shift+"} {
				if strings.Contains(s, bad) {
					t.Errorf("%s: %q writes a chord by hand", fset.Position(l.Pos()), s)
				}
			}
			return true
		})
	}
}

// ---------------------------------------------------------------------------------------------------
// 481ab40: a connection being made always shows. Property: for any saved host being connected to and any
// tabs of it (each live or ended), exactly one thing says 连接中: a 连接中 chip (pendingTabs) when no tab of
// it has ended, else the ended tab itself (sessionStatus); never both, never neither. And a connect to an
// unsaved user@host, from the welcome page or the palette, toasts 正在连接.

func TestPropShellConnectingAlwaysShows(t *testing.T) {
	r := shellRand(31)
	for range 200 {
		p := &shellP{}
		hosts := 1 + r.IntN(3)
		for h := range hosts {
			p.snap.Connections = append(p.snap.Connections, model.Connection{ID: fmt.Sprintf("h%d", h), Name: fmt.Sprintf("host%d", h), Host: "x", Port: 22, User: "u"})
		}
		a := newShellApp(p)
		for i := range r.IntN(5) {
			h := r.IntN(hosts)
			id := fmt.Sprintf("s%d", i)
			a.Tabs = append(a.Tabs, &Session{ID: id, Title: id, Connection: p.snap.Connections[h]})
			p.exited[id] = r.IntN(2) == 0
		}
		for _, cc := range p.snap.Connections {
			if r.IntN(2) == 0 {
				a.hosts.connecting[cc.ID] = true
			}
		}
		pending := map[string]bool{}
		for _, cc := range a.pendingTabs() {
			pending[cc.ID] = true
		}
		var tabSays map[string]bool
		ui.NewTester(func(c *ui.Context) {
			tabSays = map[string]bool{}
			for _, s := range a.Tabs {
				if label, _ := a.sessionStatus(c, s); label == "连接中" {
					tabSays[s.Connection.ID] = true
				}
			}
		}, 100, 100).Frame()
		for _, cc := range p.snap.Connections {
			connecting := a.hosts.connecting[cc.ID]
			if !connecting && (pending[cc.ID] || tabSays[cc.ID]) {
				t.Fatalf("%s shows 连接中 while not connecting", cc.ID)
			}
			if connecting && pending[cc.ID] == tabSays[cc.ID] {
				t.Fatalf("%s connecting: chip=%v tab=%v (tabs %v, exited %v)", cc.ID, pending[cc.ID], tabSays[cc.ID], len(a.Tabs), p.exited)
			}
		}
	}
	// Unsaved hosts: any user@host[:port] quick-connected toasts that it is on its way.
	f := func(user, host uint16, port uint8, viaPalette bool) bool {
		text := fmt.Sprintf("u%d@host%d.example", user, host)
		if port%2 == 0 {
			text += ":" + strconv.Itoa(1+int(port))
		}
		p := &shellP{}
		a := newShellApp(p)
		if viaPalette {
			a.palette.query = text
			items := a.paletteItems()
			if len(items) == 0 || items[0].group != "连接" {
				return false
			}
			items[0].run(0)
		} else {
			a.homeEnter(text, 0)
		}
		return len(p.connects) == 1 && slices.ContainsFunc(shellToasts(a), func(s string) bool { return strings.HasPrefix(s, "正在连接 ") })
	}
	if e := quick.Check(f, shellQuick(100)); e != nil {
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------------------------------------------
// ffa8b24: finished transfers toast, once. Model-based: jobs go through their real lifecycle (queued,
// running, done/failed/cancelled, retried as a new attempt, dismissed) between frames that may skip any
// number of steps; the reference model is the set of (job, attempt, end) seen. Property: every attempt that
// ends done or failed and is seen at least once ended is reported exactly once, in the frame it is first
// seen ended; cancelled or unfinished ones never are.

func TestPropShellTransferWatchReportsEachEndOnce(t *testing.T) {
	type key struct {
		id      string
		attempt int
		state   string
	}
	for seed := range uint64(200) {
		r := shellRand(seed)
		var w transferWatch
		jobs := map[string]*transfer.Job{}
		var order []string
		reported := map[key]int{}
		seenEnded := map[key]bool{}
		next := 0
		for frame := range 60 {
			// steps between two frames
			for range r.IntN(4) {
				switch op := r.IntN(5); {
				case op == 0 || len(order) == 0:
					id := fmt.Sprintf("j%d", next)
					next++
					jobs[id] = &transfer.Job{ID: id, Label: "上传 " + id + " → h:/x", State: "queued", Attempt: 1}
					order = append(order, id)
				case op == 4: // dismiss an ended job
					id := order[r.IntN(len(order))]
					if s := jobs[id].State; s != "queued" && s != "running" {
						delete(jobs, id)
						order = slices.DeleteFunc(order, func(x string) bool { return x == id })
					}
				default:
					j := jobs[order[r.IntN(len(order))]]
					switch j.State {
					case "queued":
						j.State = []string{"running", "cancelled"}[r.IntN(2)]
					case "running":
						j.State = []string{"done", "failed", "failed", "cancelled"}[r.IntN(4)]
					case "failed", "cancelled":
						j.State, j.Attempt = "queued", j.Attempt+1
					}
				}
			}
			var list []transfer.Job
			for _, id := range order {
				list = append(list, *jobs[id])
			}
			done, failed := w.finished(list)
			got := map[key]bool{}
			for _, j := range done {
				if j.State != "done" {
					t.Fatalf("seed %d frame %d: %s reported done in state %s", seed, frame, j.ID, j.State)
				}
				got[key{j.ID, j.Attempt, "done"}] = true
			}
			for _, j := range failed {
				if j.State != "failed" {
					t.Fatalf("seed %d frame %d: %s reported failed in state %s", seed, frame, j.ID, j.State)
				}
				got[key{j.ID, j.Attempt, "failed"}] = true
			}
			for _, j := range list {
				k := key{j.ID, j.Attempt, j.State}
				if j.State != "done" && j.State != "failed" {
					continue
				}
				first := !seenEnded[k]
				seenEnded[k] = true
				if first != got[k] {
					t.Fatalf("seed %d frame %d: %v first seen ended=%v, reported=%v", seed, frame, k, first, got[k])
				}
			}
			for k := range got {
				reported[k]++
				if reported[k] > 1 {
					t.Fatalf("seed %d: %v reported %d times", seed, k, reported[k])
				}
			}
		}
	}
}

// ffa8b24: toasts last long enough to read. Properties of toastTimeout over any text and floor ≤ 10 s:
// at least the floor and 80 ms a rune, at most 10 s, never shorter for a longer text, and counted in runes, not bytes.
func TestPropShellToastTimeoutBounds(t *testing.T) {
	f := func(s, more string, floorMs uint16) bool {
		floor := time.Duration(floorMs%10000) * time.Millisecond
		d := toastTimeout(s, floor)
		if d < floor || d > 10*time.Second || d < min(10*time.Second, time.Duration(utf8.RuneCountInString(s))*80*time.Millisecond) {
			return false
		}
		if toastTimeout(s+more, floor) < d {
			return false
		}
		ascii := strings.Repeat("a", utf8.RuneCountInString(s))
		return toastTimeout(ascii, floor) == d
	}
	if e := quick.Check(f, shellQuick(1000)); e != nil {
		t.Fatal(e)
	}
}

// ffa8b24: a failed connect names its host. Property: for any host and reason, the title ends with the whole
// reason, names the host (clipped to 24 runes) when there is one, and is the reason alone otherwise.
func TestPropShellConnectTitleNamesTheHost(t *testing.T) {
	f := func(host, reason string) bool {
		got := connectTitle(host, reason)
		if host == "" {
			return got == reason
		}
		return strings.HasSuffix(got, " 失败："+reason) && strings.HasPrefix(got, "连接 "+clip(host, 24)+" 失败：")
	}
	if e := quick.Check(f, shellQuick(1000)); e != nil {
		t.Fatal(e)
	}
}

// ffa8b24: a declined password prompt is no failure. Property: for any connect failure event of a saved host
// (any reason text, with or without 「已取消」 somewhere in it), connecting is cleared, and the host is marked
// failed and a toast naming it shows exactly when the message is not a cancellation; a cancellation toasts
// nothing at all.
func TestPropShellDeclinedPasswordIsNoFailure(t *testing.T) {
	pieces := []string{"", "密码输入", "dial tcp: i/o timeout", "ssh: unable to authenticate", "connection refused", "：", " ", "已取", "取消"}
	f := func(pre, post uint8, cancelled bool, junk string) bool {
		head, tail := pieces[int(pre)%len(pieces)], pieces[int(post)%len(pieces)]
		msg := head + junk + tail
		if cancelled {
			msg = head + "已取消" + tail
		}
		if strings.TrimSpace(msg) == "" {
			msg = "x"
		}
		p := &shellP{}
		p.snap.Connections = []model.Connection{{ID: "h1", Name: "prod-web", Host: "x", Port: 22, User: "u"}}
		a := newShellApp(p)
		a.hosts.connecting["h1"] = true
		p.events = []Event{{Failed: "h1", Host: "prod-web", Message: msg}}
		a.poll()
		declined := strings.Contains(msg, "已取消")
		toasts := shellToasts(a)
		named := slices.ContainsFunc(toasts, func(s string) bool { return strings.HasPrefix(s, "连接 prod-web 失败：") })
		if a.hosts.connecting["h1"] || a.hosts.failed["h1"] == declined || named == declined || declined && len(toasts) > 0 {
			t.Logf("%q: connecting=%v failed=%v toasts=%q", msg, a.hosts.connecting["h1"], a.hosts.failed["h1"], toasts)
			return false
		}
		return true
	}
	if e := quick.Check(f, shellQuick(300)); e != nil {
		t.Fatal(e)
	}
}

// ffa8b24: the palette lists the open tabs before the hosts, and a tab matches its host's name and address.
// Properties, for any tabs, hosts and query: no 主机 row comes before a 会话 row; whenever a host row
// matches, every tab of that host is listed too; no host is listed twice (implicit invariant).
func TestPropShellPaletteTabsBeforeHosts(t *testing.T) {
	r := shellRand(41)
	names := []string{"web", "db", "cache", "日志", "web-2"}
	for range 200 {
		p := &shellP{}
		for i := range 1 + r.IntN(5) {
			p.snap.Connections = append(p.snap.Connections, model.Connection{ID: fmt.Sprintf("h%d", i), Name: names[r.IntN(len(names))], Host: fmt.Sprintf("10.0.%d.%d", r.IntN(3), i), Port: 22, User: "root", Favorite: r.IntN(3) == 0, Deleted: r.IntN(8) == 0})
		}
		a := newShellApp(p)
		for i := range r.IntN(4) {
			cc := a.Data.Connections[r.IntN(len(a.Data.Connections))]
			a.Tabs = append(a.Tabs, &Session{ID: fmt.Sprintf("s%d", i), Title: fmt.Sprintf("tab%d", i), Connection: cc})
		}
		a.hosts.recent = nil
		for _, cc := range a.Data.Connections {
			if r.IntN(2) == 0 {
				a.hosts.recent = append(a.hosts.recent, cc.ID)
			}
		}
		a.palette.query = []string{"", "web", "10.0.1", "db", "日", "zzz"}[r.IntN(6)]
		items := a.paletteItems()
		lastSession, firstHost := -1, len(items)
		hostRows := map[string]int{}
		for i, it := range items {
			switch it.group {
			case paletteSessions:
				lastSession = i
			case paletteHosts:
				firstHost = min(firstHost, i)
				hostRows[it.title+"\x00"+it.detail]++
			}
		}
		if lastSession > firstHost {
			t.Fatalf("query %q: a host row (%d) before a tab row (%d)", a.palette.query, firstHost, lastSession)
		}
		for k, n := range hostRows {
			if n > 1 {
				t.Fatalf("host row %q listed %d times", k, n)
			}
		}
		q := strings.TrimSpace(a.palette.query)
		for _, s := range a.Tabs {
			if q != "" && !fuzzy(s.Connection.Name+" "+s.Connection.Host, q) {
				continue
			}
			if !slices.ContainsFunc(items, func(it paletteItem) bool { return it.group == paletteSessions && it.title == a.tabTitle(s) }) {
				t.Fatalf("query %q matches the host of tab %s, which is not listed", q, s.ID)
			}
		}
	}
}

// ffa8b24: quick connect without 「@」. Property: for any saved hosts and text, Enter on the home page connects
// the one host with exactly that name, else the one with exactly that address, else the only one whose name or
// address holds the text. Several of the best kind connect nothing: the first is tinted for a second Enter.
// None opens the palette on the text.
func TestPropShellQuickConnectMatchesOneHost(t *testing.T) {
	r := shellRand(43)
	names := []string{"web", "Web", "web-01", "db", "数据库", "cache"}
	fold := func(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }
	for range 600 {
		p := &shellP{}
		for i := range r.IntN(5) {
			p.snap.Connections = append(p.snap.Connections, model.Connection{ID: fmt.Sprintf("h%d", i), Name: names[r.IntN(len(names))], Host: fmt.Sprintf("10.1.%d.%d", r.IntN(2), []int{1, 1, 10, 11, 2}[i]), Port: 22, User: "u", Deleted: r.IntN(6) == 0})
		}
		a := newShellApp(p)
		text := []string{"web", "WEB", "db", "10.1.1", "10.1.0.1", "数据", "nothing", " web "}[r.IntN(8)]
		q := strings.TrimSpace(text)
		var best []model.Connection
		for _, is := range []func(model.Connection) bool{
			func(cc model.Connection) bool { return strings.EqualFold(cc.Name, q) },
			func(cc model.Connection) bool { return strings.EqualFold(cc.Host, q) },
			func(cc model.Connection) bool { return fold(cc.Name, q) || fold(cc.Host, q) },
		} {
			for _, cc := range a.Data.Connections {
				if len(best) < 9 && !cc.Deleted && is(cc) {
					best = append(best, cc)
				}
			}
			if len(best) > 0 {
				break
			}
		}
		one := func(when string) {
			t.Helper()
			if len(p.connects) != 1 || !slices.ContainsFunc(best, func(cc model.Connection) bool { return cc.ID == p.connects[0].ID }) {
				t.Fatalf("%q %s: connected %v, want one of %v", text, when, p.connects, best)
			}
		}
		a.homeEnter(text, 0)
		switch {
		case len(best) == 1:
			one("at once")
		case len(best) > 1:
			if len(p.connects) != 0 || a.palette.open || a.welcome.pick == "" {
				t.Fatalf("%q with %d matches: connected %v, palette %v, tint %q", text, len(best), p.connects, a.palette.open, a.welcome.pick)
			}
			a.homeEnter(text, 0)
			one("on the second Enter")
		default:
			if len(p.connects) != 0 || !a.palette.open || a.palette.query != q {
				t.Fatalf("%q, no match: connected %v, palette %v %q", text, p.connects, a.palette.open, a.palette.query)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// f35808d: 最近连接 names only hosts connected to, on the home page as in the + menu (3cad940). Property, for
// any saved hosts, folders and recent list: both say it iff some host left was connected to, and of only such
// hosts; no heading is over nothing; the page lists no host twice or deleted, the last ten connected to and
// every other favorite, and the first ten hosts while there are neither.
func TestPropShellRecentHeadingsSayWhatIsUnder(t *testing.T) {
	r := shellRand(47)
	for range 300 {
		p := &shellP{}
		folders := r.IntN(4)
		for i := range folders {
			f := model.Folder{ID: fmt.Sprintf("f%d", i), Name: fmt.Sprintf("folder-%d", i)}
			if i > 0 && r.IntN(2) == 0 {
				f.ParentID = fmt.Sprintf("f%d", r.IntN(i))
			}
			p.snap.Folders = append(p.snap.Folders, f)
		}
		for i := range 1 + r.IntN(24) {
			cc := model.Connection{ID: fmt.Sprintf("h%d", i), Name: fmt.Sprintf("host-%02d", i), Host: "x", Port: 22, User: "u", Favorite: r.IntN(3) == 0, Deleted: r.IntN(6) == 0}
			if n := r.IntN(folders + 1); n > 0 {
				cc.FolderID = fmt.Sprintf("f%d", n-1)
			}
			p.snap.Connections = append(p.snap.Connections, cc)
		}
		a := newShellApp(p)
		a.hosts.recent = nil
		live := map[string]bool{}
		for _, cc := range p.snap.Connections {
			if r.IntN(3) == 0 {
				a.hosts.recent = append(a.hosts.recent, cc.ID)
			}
			if !cc.Deleted {
				live[cc.ID] = true
			}
		}
		if r.IntN(4) == 0 {
			a.hosts.recent = append(a.hosts.recent, "gone") // a host deleted for good
		}
		connected := a.hosts.connectedHosts(a, homeHosts)
		heading, rows, target := a.homeRows("")
		if target != "" {
			t.Fatal("Enter on the empty field would act on", target)
		}
		want := map[string]string{} // the hosts of the page, and the heading each is under
		for id := range live {
			if cc, _ := a.host(id); cc.Favorite {
				want[id] = "收藏"
			}
		}
		for _, cc := range connected {
			want[cc.ID] = "最近连接"
		}
		title := "主机"
		switch {
		case len(connected) > 0:
			title = "最近连接"
		case len(want) > 0:
			title = "收藏"
		}
		if heading != title {
			t.Fatalf("connected %d: %s, want %s", len(connected), heading, title)
		}
		all := map[string]bool{}
		for i, row := range rows {
			if row.heading() {
				heading = row.title
				if i == 0 || i+1 == len(rows) || rows[i+1].heading() {
					t.Fatalf("%s is over nothing: %v", heading, rows)
				}
				continue
			}
			if !live[row.id] || all[row.id] {
				t.Fatalf("%s is deleted or listed already", row.id)
			}
			all[row.id] = true
			if title != "主机" && want[row.id] != heading {
				t.Fatalf("%s is under %s, want %q", row.id, heading, want[row.id])
			}
		}
		n := len(want)
		if title == "主机" {
			n = min(len(live), homeHosts)
		}
		if len(all) != n {
			t.Fatalf("%d hosts on the page, want %d: %v", len(all), n, rows)
		}
		tt := ui.NewTester(a.plusMenu, 400, 900)
		tt.Frame()
		if e := tt.Click("新建标签页"); e != nil {
			t.Fatal(e)
		}
		menu := tt.Menu()
		if slices.Contains(menu, "最近连接") != (len(connected) > 0) {
			t.Fatalf("connected %d: menu %q", len(connected), menu)
		}
		count := map[string]int{}
		for _, item := range menu {
			if strings.HasPrefix(item, "host-") {
				count[item]++
			}
		}
		for name, n := range count {
			i, _ := strconv.Atoi(strings.TrimPrefix(name, "host-"))
			if n > 1 || p.snap.Connections[i].Deleted {
				t.Fatalf("%s listed %d times (deleted %v): %q", name, n, p.snap.Connections[i].Deleted, menu)
			}
		}
	}
}

// f35808d: the editor's status bar named .conf and .ini files TOML. Property: for any file name, a file shown
// with TOML's highlighter is named TOML only when it is a .toml file or Cargo.lock; any other highlighter's
// name passes through; no highlighter reads 纯文本.
func FuzzShellDocLanguageName(f *testing.F) {
	for _, s := range []string{"/etc/nginx/nginx.conf", "a.toml", "Cargo.lock", "x.INI", "C:\\a\\b.properties", "", ".gitconfig", "a.TOML"} {
		f.Add(s)
	}
	toml := &editor.Language{Name: "TOML"}
	f.Fuzz(func(t *testing.T, file string) {
		base := filepath.Base(strings.ReplaceAll(file, "\\", "/"))
		ext := strings.ToLower(filepath.Ext(base))
		got := docLanguageName(file, toml)
		if (got == "TOML") != (ext == ".toml" || base == "Cargo.lock") {
			t.Fatalf("%q named %q", file, got)
		}
		if docLanguageName(file, nil) != "纯文本" || docLanguageName(file, &editor.Language{Name: "Go"}) != "Go" {
			t.Fatal("pass-through broken")
		}
	})
}

// 3cad940: one wording for the reconnect hint, and a heartbeat error in Chinese. Properties: no string in the
// package says 按回车键 (the hint is 按回车…); for any connection Validate refuses, the reason holds no English
// word (a run of three or more lowercase ASCII letters).
func TestPropShellOneWordingAndChineseValidation(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(string(b), "按回车键") {
			t.Errorf("%s says 按回车键", name)
		}
	}
	r := shellRand(53)
	ints := []int{-1, 0, 1, 30, 3600, 3601}
	for range 2000 {
		c := model.Connection{
			Name: []string{"", "web"}[r.IntN(2)], Host: []string{"", "h"}[r.IntN(2)], User: []string{"", "u"}[r.IntN(2)],
			Port: []int{0, 22, 70000}[r.IntN(3)], Auth: []string{"", "password", "key", "agent", "weird"}[r.IntN(5)],
			Color: []string{"", "#aabbcc", "red"}[r.IntN(3)], Encoding: []string{"", "utf-8", "latin1"}[r.IntN(3)],
			Keepalive: ints[r.IntN(len(ints))],
		}
		if r.IntN(2) == 0 {
			v := ints[r.IntN(len(ints))]
			c.KeepaliveIntervalSec = &v
		}
		if r.IntN(2) == 0 {
			on := r.IntN(2) == 0
			c.KeepaliveEnabled = &on
		}
		e := c.Validate()
		if e == nil {
			continue
		}
		run := 0
		for _, ch := range e.Error() {
			if ch >= 'a' && ch <= 'z' {
				run++
				if run >= 3 {
					t.Fatalf("%q reads English", e.Error())
				}
			} else {
				run = 0
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariants.

// Tab titles: two tabs with automatic titles never show the same title (tabTitle numbers a duplicate 「名称
// (2)」). Also: a manual title reads as typed; an automatic title no other automatic tab shares reads as is;
// the first tab of a name reads as is; tabs that merely repeat a name no tab is named 「名称 (n)」 after read
// 名称, 名称 (2), 名称 (3)… in order. Counterexample (fixed): hosts named 「web」, 「web」 and 「web (2)」 open in
// that order showed 「web」, 「web (2)」 and 「web (2)」.
func TestPropShellAutomaticTabTitlesAreDistinct(t *testing.T) {
	r := shellRand(59)
	titles := []string{"web", "web (2)", "db", "web (3)", "web (2) (2)", "db (2)"}
	for range 3000 {
		a := &App{}
		for i := range 1 + r.IntN(7) {
			a.Tabs = append(a.Tabs, &Session{ID: strconv.Itoa(i), Title: titles[r.IntN(len(titles))], ManualTitle: r.IntN(5) == 0})
		}
		var all []string
		count := map[string]int{}
		for _, s := range a.Tabs {
			all = append(all, s.Title)
			if !s.ManualTitle {
				count[s.Title]++
			}
		}
		seen := map[string]bool{}
		first := map[string]bool{}
		for _, s := range a.Tabs {
			tt := a.tabTitle(s)
			switch {
			case s.ManualTitle:
				if tt != s.Title {
					t.Fatalf("titles %q: manual %q reads %q", all, s.Title, tt)
				}
				continue
			case count[s.Title] == 1 || !first[s.Title]:
				if tt != s.Title {
					t.Fatalf("titles %q: the first %q reads %q", all, s.Title, tt)
				}
			}
			first[s.Title] = true
			if seen[tt] {
				t.Fatalf("titles %q show %q twice", all, tt)
			}
			seen[tt] = true
		}
		// A session not open yet reads as the next tab would.
		next := &Session{ID: "next", Title: titles[r.IntN(len(titles))]}
		want := (&App{Tabs: append(slices.Clone(a.Tabs), next)}).tabTitle(next)
		if got := a.tabTitle(next); got != want {
			t.Fatalf("titles %q: unopened %q reads %q, want %q", all, next.Title, got, want)
		}
	}
	// Plain repeats keep their numbers.
	a := &App{}
	for i := range 4 {
		a.Tabs = append(a.Tabs, &Session{ID: strconv.Itoa(i), Title: "web"})
	}
	for i, want := range []string{"web", "web (2)", "web (3)", "web (4)"} {
		if got := a.tabTitle(a.Tabs[i]); got != want {
			t.Fatalf("tab %d of four 「web」 reads %q, want %q", i, got, want)
		}
	}
}

// The palette's matcher: fuzzy(s, q) is a case-folded subsequence test. Properties, for any s: the empty
// query, a space and s itself match; any subsequence of s (chosen by mask), with spaces put anywhere,
// matches; a query that adds a rune s lacks does not match.
func TestPropShellFuzzyIsASubsequenceMatch(t *testing.T) {
	f := func(s string, mask uint64, spaces uint8) bool {
		if !fuzzy(s, "") || !fuzzy(s, s) || !fuzzy(s, " ") {
			return false
		}
		low := strings.ToLower(s)
		var q []rune
		for i, r := range []rune(low) {
			if mask&(1<<(i%64)) != 0 {
				q = append(q, r)
			}
			if spaces&(1<<(i%8)) != 0 {
				q = append(q, ' ')
			}
		}
		if !fuzzy(s, string(q)) {
			return false
		}
		for _, miss := range []rune{'☃', 'q', '9'} {
			if !strings.ContainsRune(low, unicode.ToLower(miss)) && fuzzy(s, string(q)+string(miss)) {
				return false
			}
		}
		return true
	}
	if e := quick.Check(f, shellQuick(1000)); e != nil {
		t.Fatal(e)
	}
}

// transferName and clip never panic, the name holds no route (no arrow, no 「:/」 path), and the clip is at
// most n runes plus the ellipsis, a prefix of the text (for valid UTF-8).
func FuzzShellTransferName(f *testing.F) {
	for _, s := range []string{"上传 f → host:/dir", "下载 f ← host:/dir", "复制 f ← a:/x → b:/y", "删除 host:/path/x", "x", "", "上传  → :/", "删除 :/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, label string) {
		verb, name := transferName(label)
		if verb == "" && strings.Contains(label, " ") && !strings.HasPrefix(label, " ") {
			t.Fatalf("%q: no verb", label)
		}
		// A label as the queue writes it: a verb, then at most one arrow of each kind (a server named 「a ← b」
		// would put its arrow in the name, which is the name's own text).
		wellFormed := !strings.HasPrefix(label, " ") && strings.Count(label, " → ") <= 1 && strings.Count(label, " ← ") <= 1
		if wellFormed && strings.Contains(label, " ") && (strings.Contains(name, " → ") || strings.Contains(name, " ← ")) {
			t.Fatalf("%q: name %q holds a route", label, name)
		}
		if !utf8.ValidString(label) { // clip works in runes: invalid bytes come back as U+FFFD, for display only
			return
		}
		for _, n := range []int{0, 1, 20, 30} {
			c := clip(label, n)
			if utf8.RuneCountInString(c) > n+1 || !strings.HasPrefix(label, strings.TrimSuffix(c, "…")) && c != label {
				t.Fatalf("clip(%q, %d) = %q", label, n, c)
			}
		}
	})
}

// 全部保存 closes each document of the editor window as its save is acknowledged; a failed save keeps its own
// document open. Property: for any number of unsaved popped documents, any one of them refused at any point
// among the acknowledgements, which come in any order: every other one closes when its save is acknowledged;
// the refused one stays open, and a later save of it that succeeds does not close it either.
// Counterexample (fixed): the refusal cleared closeSave for all of them, so an acknowledged one stayed open.
func TestPropShellSaveAllClosesEveryAcknowledgedDocument(t *testing.T) {
	r := shellRand(61)
	for range 300 {
		p := &shellP{}
		a := newShellApp(p)
		a.Tabs = []*Session{{ID: "s", Connection: model.Connection{ID: "h", Host: "h", Port: 22}}}
		n := 2 + r.IntN(4)
		for i := range n {
			a.receiveDocument(opened("s", fmt.Sprintf("/f%d", i), "v"))
		}
		for _, d := range a.editor.documents {
			d.Window = EditorWindow
			d.Code.Insert("x")
			d.sync()
		}
		a.saveWindow(EditorWindow)
		refused := r.IntN(n)
		var acks []int
		for _, i := range r.Perm(n) {
			if i != refused {
				acks = append(acks, i)
			}
		}
		at := r.IntN(len(acks) + 1) // the refusal comes after this many acknowledgements
		for step := 0; step <= len(acks); step++ {
			if step == at {
				p.events = []Event{{ForEditor: true, Message: "save failed: permission denied"}}
				a.poll()
			}
			if step == len(acks) {
				break
			}
			i := acks[step]
			d := a.editor.document(documentKey("h", fmt.Sprintf("/f%d", i)))
			ack := opened("s", d.Document.Path, d.Text)
			ack.Saved = true
			a.receiveDocument(ack)
			if a.editor.document(d.Key) != nil {
				t.Fatalf("/f%d acknowledged (refusal of /f%d after %d acks), yet still open", i, refused, at)
			}
		}
		d := a.editor.document(documentKey("h", fmt.Sprintf("/f%d", refused)))
		if d == nil {
			t.Fatalf("/f%d refused, yet closed", refused)
		}
		if len(a.editor.closeSave) != 0 || len(a.editor.saves) != 0 || a.editor.refused != 0 {
			t.Fatalf("settled, yet closeSave %v, saves %v, refused %d", a.editor.closeSave, a.editor.saves, a.editor.refused)
		}
		a.saveDocument(d) // saved again, by itself: it stays open
		ack := opened("s", d.Document.Path, d.Text)
		ack.Saved = true
		a.receiveDocument(ack)
		if a.editor.document(d.Key) == nil {
			t.Fatalf("/f%d closed by a later save after its 全部保存 failed", refused)
		}
	}
}

// Counterexample (found in review): a save acknowledged after its tab closed was counted off under another key, so it
// stayed in flight for good and no later refusal ever opened the banner again.
func TestPropShellSaveAcknowledgedAfterItsTabClosedCountsOff(t *testing.T) {
	p := &shellP{}
	a := newShellApp(p)
	sess := &Session{ID: "s", Connection: model.Connection{ID: "h", Host: "h", Port: 22}}
	a.Tabs = []*Session{sess}
	a.receiveDocument(opened("s", "/x", "1"))
	a.receiveDocument(opened("s", "/a", "1"))
	a.receiveDocument(opened("s", "/b", "1"))
	dx := a.editor.document(documentKey("h", "/x"))
	dx.Code.Insert("x")
	dx.sync()
	a.saveDocument(dx)
	a.Tabs = nil // the tab closes; the save had already gone through
	ack := opened("s", "/x", dx.Text)
	ack.Saved = true
	a.receiveDocument(ack)
	a.Tabs = []*Session{sess}
	// one single save of /a refused for a changed remote file: the banner must open on /a
	da := a.editor.document(documentKey("h", "/a"))
	da.Code.Insert("y")
	da.sync()
	a.saveDocument(da)
	p.events = []Event{{ForEditor: true, Message: "remote file changed since open"}}
	a.poll()
	if got := bannersSince(nil, &a.editor); !slices.Equal(got, []string{da.Key}) {
		t.Fatalf("banner on %q, want %q (saves %v refused %d)", got, da.Key, a.editor.saves, a.editor.refused)
	}
}

type shellSentSave struct{ session, path, key string }

// Property: whatever the order of saves, 全部保存, acknowledgements, refusals and tabs closing and opening again,
// a refusal opens the banner only on the file refused, and once every save is answered nothing is left counted in
// flight, waiting, or marked to close on a save.
func TestPropShellSavesInFlightSettle(t *testing.T) {
	for seed := range uint64(1000) {
		r := shellRand(7000 + seed)
		p := &shellP{}
		a := newShellApp(p)
		sess := &Session{ID: "s", Connection: model.Connection{ID: "h", Host: "h", Port: 22}}
		a.Tabs = []*Session{sess}
		for i := range 4 {
			a.receiveDocument(opened("s", "/f"+string(rune('0'+i)), "v"))
		}
		for _, d := range a.editor.documents {
			d.Window = EditorWindow
		}
		var fl []shellSentSave
		var trace []string
		for range 80 {
			s := &a.editor
			switch r.IntN(7) {
			case 0:
				if len(s.documents) > 0 {
					d := s.documents[r.IntN(len(s.documents))]
					d.Code.Insert("x")
					d.sync()
				}
			case 1:
				if len(s.documents) > 0 && len(a.Tabs) > 0 {
					d := s.documents[r.IntN(len(s.documents))]
					if d.dirty() {
						a.saveDocument(d)
						fl = append(fl, shellSentSave{"s", d.Document.Path, d.Key})
						trace = append(trace, "save "+d.Document.Path)
					}
				}
			case 2:
				if len(a.Tabs) > 0 {
					var keys []shellSentSave
					for _, d := range s.documents {
						if d.Window == EditorWindow && d.dirty() {
							keys = append(keys, shellSentSave{"s", d.Document.Path, d.Key})
						}
					}
					a.saveWindow(EditorWindow)
					fl = append(fl, keys...)
					trace = append(trace, "saveall")
				}
			case 3, 4:
				if len(fl) > 0 {
					i := r.IntN(len(fl))
					x := fl[i]
					fl = slices.Delete(fl, i, i+1)
					text := "v"
					if d := s.document(x.key); d != nil {
						text = d.Text
					}
					ack := opened(x.session, x.path, text)
					ack.Saved = true
					a.receiveDocument(ack)
					trace = append(trace, "ack "+x.path)
				}
			case 5:
				if len(fl) > 0 {
					i := r.IntN(len(fl))
					x := fl[i]
					busy := map[string]bool{}
					for _, y := range fl {
						busy[y.key] = true
					}
					fl = slices.Delete(fl, i, i+1)
					before := bannersSince(nil, s)
					p.events = append(p.events, Event{ForEditor: true, Message: "remote file changed since open"})
					a.poll()
					trace = append(trace, "refuse "+x.path)
					for _, on := range bannersSince(before, s) {
						if !strings.HasSuffix(on, "\x00"+x.path) {
							t.Fatalf("seed %d %v: banner on %q, refused %q", seed, trace, on, x.key)
						}
					}
				}
			case 6:
				if len(a.Tabs) > 0 {
					a.Tabs = nil
					trace = append(trace, "closetab")
				} else {
					a.Tabs = []*Session{sess}
					trace = append(trace, "opentab")
				}
			}
			for len(a.actions) > 0 {
				fns := a.actions
				a.actions = nil
				for _, fn := range fns {
					fn()
				}
			}
		}
		// answer everything left
		for len(fl) > 0 {
			x := fl[0]
			fl = fl[1:]
			ack := opened(x.session, x.path, "v")
			ack.Saved = true
			a.receiveDocument(ack)
		}
		s := &a.editor
		if len(s.saves) != 0 || s.refused != 0 || len(s.sent) != 0 || len(s.closeSave) != 0 {
			t.Fatalf("seed %d %v: quiet, yet saves %v refused %d sent %v", seed, trace, s.saves, s.refused, s.sent)
		}
	}
}
