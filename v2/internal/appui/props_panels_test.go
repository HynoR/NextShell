package appui

// Property, model-based and fuzz tests for the SFTP panel, the monitor, the snippets panel, the remote
// editor's hooks into the list, and the small helpers they share. Each test names the fix it guards
// (commit hash) and states the general property that fix restored. All generators are seeded, so a
// failure reproduces exactly.

import (
	"errors"
	"fmt"
	mrand "math/rand"
	"math/rand/v2"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/quick"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

// pnPlat is the least of a Platform these properties need: what they read is set in fields, what the
// app asks of it is recorded. Any other call panics on the nil embedded interface, so a test that
// reaches further than it means to says so.
type pnPlat struct {
	Platform
	prefs   model.Preferences
	data    Snapshot
	exited  map[string]bool
	dirs    map[string]string
	listed  []string
	sent    []pnSend
	actions [][3]string
	jobs    []transfer.Job
	queued  []TransferRequest
	nextJob int
	quits   int
	opened  []string
	events  []Event
}

type pnSend struct{ session, text string }

func newPnPlat() *pnPlat {
	return &pnPlat{exited: map[string]bool{}, dirs: map[string]string{}}
}

func (p *pnPlat) Snapshot() (Snapshot, error)          { return p.data, nil }
func (p *pnPlat) Preferences() model.Preferences       { return p.prefs }
func (p *pnPlat) UIState(string) string                { return "" }
func (p *pnPlat) SaveUIState(string, string) error     { return nil }
func (p *pnPlat) Exited(id string) bool                { return p.exited[id] }
func (p *pnPlat) SessionDir(id string) string          { return p.dirs[id] }
func (p *pnPlat) ListFiles(session, dir string)        { p.listed = append(p.listed, session+":"+dir) }
func (p *pnPlat) Transfers() []transfer.Job            { return p.jobs }
func (p *pnPlat) Quit()                                { p.quits++ }
func (p *pnPlat) TerminalTitle(string) string          { return "" }
func (p *pnPlat) CopyText(string)                      {}
func (p *pnPlat) OpenFolder(string) error              { return nil }
func (p *pnPlat) OpenURL(u string) error               { p.opened = append(p.opened, u); return nil }
func (p *pnPlat) AgentOverview() AgentOverview         { return AgentOverview{} }
func (p *pnPlat) CountRemoval(string, []string) func() { return func() {} }
func (p *pnPlat) Poll() []Event {
	e := p.events
	p.events = nil
	return e
}
func (p *pnPlat) FileAction(session, action, from, to string) {
	p.actions = append(p.actions, [3]string{action, from, to})
}
func (p *pnPlat) ExecuteCommand(session, text string, appendCR ...bool) error {
	p.sent = append(p.sent, pnSend{session, text})
	return nil
}
func (p *pnPlat) Send(id, text string) error {
	p.sent = append(p.sent, pnSend{id, text})
	return nil
}
func (p *pnPlat) QueueTransfer(r TransferRequest) (string, error) {
	p.nextJob++
	id := fmt.Sprint("job", p.nextJob)
	p.queued = append(p.queued, r)
	p.jobs = append(p.jobs, transfer.Job{ID: id, State: "queued"})
	return id, nil
}

// pnApp is the app on a pnPlat with remote tabs of the given ids, the first active.
func pnApp(p *pnPlat, ids ...string) *App {
	a := New(p)
	for _, id := range ids {
		a.Tabs = append(a.Tabs, &Session{ID: id, Title: id, Connection: model.Connection{Host: id + ".example", Port: 22, User: "root", Monitor: true}})
	}
	if len(ids) > 0 {
		a.Active = 0
	}
	return a
}

// flush runs what the view left for after it, as App.View does.
func pnFlush(a *App) {
	for len(a.actions) > 0 {
		run := a.actions
		a.actions = nil
		for _, fn := range run {
			fn()
		}
	}
}

// pnView is a window that draws fn, then runs what it left for later.
func pnView(a *App, w, h int, fn func(c *ui.Context)) *ui.Tester {
	return ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(10).Children(func() { fn(c) })
		pnFlush(a)
	}, w, h)
}

// pnCountExact is how many texts of the window read s exactly.
func pnCountExact(tt *ui.Tester, s string) int {
	n := 0
	for _, v := range tt.Texts() {
		if v == s {
			n++
		}
	}
	return n
}

func pnPick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

// pnWord is a short lowercase name, or one with digits and dashes like a date.
func pnWord(r *rand.Rand) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789-_."
	n := 1 + r.IntN(10)
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[r.IntN(len(letters))]
	}
	return string(b)
}

// ---------------------------------------------------------------------------------------------------
// 772cca3 后退 / 前进. Property: the SFTP history is that of a browser. A listing of the folder already
// shown (a refresh, a follow) is not a move and leaves both stacks and any 后退 / 前进 on its way alone;
// a step's own listing moves exactly one folder between the stacks; a failure clears only the step it
// answers. Checked against a reference model over random interleavings of navigation, steps, refreshes,
// failures and tab switches across two sessions. The model also carries the implicit invariants: the list
// only ever shows the session that was active when its listing came; back+forward never hold more than
// historyDepth folders; 历史目录 has no duplicates, at most recentDepth entries, and leads with the folder
// shown.
// ---------------------------------------------------------------------------------------------------

type pnHistModel struct {
	back, fwd map[string][]string
	recent    map[string][]string
	sess, dir string
	step      historyStep
}

func (m *pnHistModel) listing(active, sess, dir string) {
	if sess != active {
		return // the list shows the active tab's session alone
	}
	defer func() {
		l := slices.DeleteFunc(slices.Clone(m.recent[sess]), func(p string) bool { return p == dir })
		m.recent[sess] = append([]string{dir}, l[:min(len(l), recentDepth-1)]...)
	}()
	switch {
	case m.sess != sess:
		m.sess, m.dir, m.step = sess, dir, historyStep{}
	case m.dir == dir: // a refresh: nothing moves, a step on its way stays on its way
	case m.step.session == sess && m.step.dir == dir && m.step.by != 0:
		take, put := m.back, m.fwd
		if m.step.by > 0 {
			take, put = m.fwd, m.back
		}
		take[sess] = take[sess][:len(take[sess])-1]
		put[sess] = append(put[sess], m.dir)
		m.dir, m.step = dir, historyStep{}
	default:
		m.back[sess] = append(m.back[sess], m.dir)
		if l := m.back[sess]; len(l) > historyDepth {
			m.back[sess] = l[len(l)-historyDepth:]
		}
		delete(m.fwd, sess)
		m.dir, m.step = dir, historyStep{}
	}
}

func TestPropFilesHistoryMatchesBrowserModel(t *testing.T) {
	dirs := []string{"/", "/srv", "/srv/a", "/var", "/var/log", "/opt", "/home/u", "/etc", "/tmp"}
	sessions := []string{"one", "two"}
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 772))
		p := newPnPlat()
		a := pnApp(p, sessions...)
		m := &pnHistModel{back: map[string][]string{}, fwd: map[string][]string{}, recent: map[string][]string{}}
		active := func() string { return a.Tabs[a.Active].ID }
		deliver := func(sess, dir string) {
			a.files.handle(a, Event{Files: &FileListing{Session: sess, Path: dir}})
			m.listing(active(), sess, dir)
		}
		var trace []string
		for i := range 120 {
			op := r.IntN(10)
			switch op {
			case 0, 1: // a folder opened, typed or followed
				d := pnPick(r, dirs)
				trace = append(trace, "nav "+d)
				deliver(active(), d)
			case 2, 3: // 后退 / 前进 asked: its listing comes later
				by := []int{-1, 1}[op-2]
				id := active()
				l := m.back[id]
				if by > 0 {
					l = m.fwd[id]
				}
				if len(l) > 0 {
					m.step = historyStep{id, l[len(l)-1], by}
				}
				trace = append(trace, fmt.Sprint("step ", by))
				a.step(id, by)
				if len(l) > 0 && a.files.failed[id] != "" {
					t.Fatalf("seed %d: a step leaves the failure of %s up", seed, id)
				}
			case 4: // the step's listing lands
				if m.step.by != 0 && m.step.session == active() {
					trace = append(trace, "land "+m.step.dir)
					deliver(m.step.session, m.step.dir)
				}
			case 5, 6: // a refresh of the folder shown lands, maybe while a step is on its way
				if m.sess == active() && m.dir != "" {
					trace = append(trace, "refresh "+m.dir)
					deliver(m.sess, m.dir)
				}
			case 7: // a listing fails: the step's, or another folder's
				sess, dir := pnPick(r, sessions), pnPick(r, dirs)
				if m.step.by != 0 && r.IntN(2) == 0 {
					sess, dir = m.step.session, m.step.dir
				}
				trace = append(trace, "fail "+sess+":"+dir)
				a.files.handle(a, Event{FilesFailed: &FileFailure{Session: sess, Path: dir, Err: "sftp: permission denied"}})
				if m.step.session == sess && m.step.dir == dir {
					m.step = historyStep{}
				}
				// e5a959b: a first listing that fails takes the pane with why (not an endless spinner);
				// a failure of the list shown is a toast and leaves the list.
				if why := a.files.failed[sess]; (why != "") != (sess != m.sess) {
					t.Fatalf("seed %d op %d: failure of %s recorded %q (shown %s)", seed, i, sess, why, m.sess)
				}
			case 8: // another tab comes forward
				a.Active = 1 - a.Active
				trace = append(trace, "switch to "+active())
			case 9: // a listing of the session in the background arrives
				other := sessions[1-a.Active]
				d := pnPick(r, dirs)
				trace = append(trace, "background "+other+":"+d)
				deliver(other, d)
			}
			s := &a.files
			fail := func(what string, got, want any) {
				t.Fatalf("seed %d op %d: %s = %v, want %v\ntrace: %s", seed, i, what, got, want, strings.Join(trace, " | "))
			}
			if s.session != m.sess || s.path != m.dir {
				fail("shown", s.session+":"+s.path, m.sess+":"+m.dir)
			}
			if s.stepping != m.step {
				fail("step on its way", s.stepping, m.step)
			}
			for _, id := range sessions {
				if !slices.Equal(s.back[id], m.back[id]) {
					fail("后退 of "+id, s.back[id], m.back[id])
				}
				if !slices.Equal(s.forward[id], m.fwd[id]) {
					fail("前进 of "+id, s.forward[id], m.fwd[id])
				}
				if n := len(s.back[id]) + len(s.forward[id]); n > historyDepth {
					fail("history of "+id+" holds", n, historyDepth)
				}
				rec := s.recent[id]
				if !slices.Equal(rec, m.recent[id]) {
					fail("历史目录 of "+id, rec, m.recent[id])
				}
				if len(rec) > recentDepth || len(slices.Compact(slices.Sorted(slices.Values(rec)))) != len(rec) {
					fail("历史目录 of "+id+" is a set of at most 15", rec, "unique")
				}
			}
			if s.failed[s.session] != "" {
				fail("failure of the session shown", s.failed[s.session], "none")
			}
			if s.session != "" && s.recent[s.session][0] != s.path {
				fail("历史目录 head", s.recent[s.session][0], s.path)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 7ed6845 refresh after an upload. Property: for any interleaving of transfers queued into folders of
// two servers, state changes, and moves of the list, the folder shown is listed again in the frame after a
// transfer into it ended (done, failed or cancelled), exactly once per frame however many ended, never while
// one is queued or running, and never for a transfer into another folder or server. Each transfer counts once.
// ---------------------------------------------------------------------------------------------------

func TestPropFilesListRefreshesOnceWhenATransferIntoItEnds(t *testing.T) {
	dirs := []string{"/dest", "/srv", "/srv/app", "/tmp"}
	sessions := []string{"one", "two"}
	ended := func(s string) bool { return s == "done" || s == "failed" || s == "cancelled" }
	for seed := range uint64(80) {
		r := rand.New(rand.NewPCG(seed, 7))
		p := newPnPlat()
		a := pnApp(p, sessions...)
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/dest"}})
		spots := map[string]fileSpot{}   // job -> where it lands, for jobs the model still waits on
		retried := map[string]fileSpot{} // failed or cancelled jobs, which 重试 can run again
		for i := range 80 {
			switch r.IntN(5) {
			case 0: // queue an upload or a copy into a random folder
				spot := fileSpot{pnPick(r, sessions), pnPick(r, dirs)}
				var req TransferRequest
				if r.IntN(2) == 0 {
					req = TransferRequest{Session: spot.session, Kind: "upload", Local: "/l/x", Remote: path.Join(spot.dir, pnWord(r))}
				} else {
					from := pnPick(r, sessions)
					req = TransferRequest{Session: from, TargetSession: spot.session, Kind: pnPick(r, []string{"copy", "move", "cross"}), Remote: "/x", Destination: path.Join(spot.dir, pnWord(r))}
					if spot.session == from && r.IntN(2) == 0 {
						req.TargetSession = "" // a copy within one server names no target
					}
				}
				a.queue(req)
				spots[p.jobs[len(p.jobs)-1].ID] = spot
			case 1, 2: // a job moves on
				if len(p.jobs) > 0 {
					j := &p.jobs[r.IntN(len(p.jobs))]
					if !ended(j.State) {
						j.State = pnPick(r, []string{"running", "done", "failed", "cancelled"})
					} else if spot, ok := retried[j.ID]; ok && r.IntN(2) == 0 { // 重试: the same ID, queued again
						delete(retried, j.ID)
						spots[j.ID] = spot
						// A retry can also run and end between two frames, never seen queued.
						j.State, j.Attempt = pnPick(r, []string{"queued", "running", "done", "failed", "cancelled"}), j.Attempt+1
					}
				}
			case 3: // the list moves (the active tab's session only)
				a.Active = r.IntN(2)
				a.files.handle(a, Event{Files: &FileListing{Session: a.Tabs[a.Active].ID, Path: pnPick(r, dirs)}})
			}
			// A frame: what the model expects.
			want := 0
			for _, j := range p.jobs {
				if spot, ok := spots[j.ID]; ok && ended(j.State) {
					delete(spots, j.ID)
					if j.State != "done" {
						retried[j.ID] = spot
					}
					if spot.session == a.files.session && spot.dir == a.files.path {
						want = 1
					}
				}
			}
			before := len(p.listed)
			a.refreshLanded()
			got := p.listed[before:]
			if len(got) != want {
				t.Fatalf("seed %d op %d: listed %v in a frame, want %d (shown %s:%s, jobs %+v)", seed, i, got, want, a.files.session, a.files.path, p.jobs)
			}
			if want == 1 && got[0] != a.files.session+":"+a.files.path {
				t.Fatalf("seed %d: listed %s, not the folder shown %s:%s", seed, got[0], a.files.session, a.files.path)
			}
		}
	}
}

// The same property across a retry: 重试 runs a failed or cancelled job again under the same ID
// (transfer.Queue.Retry), so the retried upload into the folder shown is listed again once it ends. (It once
// was not: refreshLanded forgot the job when it first failed.) A job removed after failing is forgotten.
func TestPropFilesListRefreshesAfterARetriedTransferEnds(t *testing.T) {
	for _, first := range []string{"failed", "cancelled"} {
		p := newPnPlat()
		a := pnApp(p, "one")
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/dest"}})
		a.queue(TransferRequest{Session: "one", Kind: "upload", Local: "/l/x", Remote: "/dest/x"})
		p.jobs[0].State = first
		a.refreshLanded()
		p.jobs[0].State, p.jobs[0].Attempt = "queued", 2 // 重试: the same job, queued again
		a.refreshLanded()
		p.jobs[0].State = "done"
		before := len(p.listed)
		a.refreshLanded()
		if got := p.listed[before:]; len(got) != 1 {
			t.Fatalf("after a %s upload was retried and done, listed %v, want one:/dest once", first, got)
		}
		a.refreshLanded()
		if len(a.files.landing) != 0 || len(a.files.retryable) != 0 {
			t.Fatalf("a done job is still remembered: landing %v, retryable %v", a.files.landing, a.files.retryable)
		}
		a.refreshLanded()
		p.jobs[0].State = first // it fails again, and is removed from the activity column
		a.refreshLanded()
		p.jobs = nil
		a.refreshLanded()
		if len(a.files.landing) != 0 || len(a.files.retryable) != 0 {
			t.Fatalf("a removed job is still remembered: landing %v, retryable %v", a.files.landing, a.files.retryable)
		}
		// A retry that runs and ends between two frames, never seen queued or running, is listed too.
		p = newPnPlat()
		a = pnApp(p, "one")
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/dest"}})
		a.queue(TransferRequest{Session: "one", Kind: "upload", Local: "/l/x", Remote: "/dest/x"})
		p.jobs[0].State = first
		a.refreshLanded()
		for _, end := range []string{"failed", "cancelled", "done"} {
			p.jobs[0].State, p.jobs[0].Attempt = end, p.jobs[0].Attempt+1
			before = len(p.listed)
			a.refreshLanded()
			if got := p.listed[before:]; len(got) != 1 {
				t.Fatalf("a retry that ended %s between frames: listed %v, want one:/dest once", end, got)
			}
			before = len(p.listed)
			a.refreshLanded()
			if got := p.listed[before:]; len(got) != 0 {
				t.Fatalf("a retry that ended %s was listed again on the next frame: %v", end, got)
			}
		}
	}
}

// landsIn names the server a transfer writes on: its target, or for a copy within one server, its own.
func TestPropLandsInNamesTheWritingServer(t *testing.T) {
	f := func(sess, target, remote, dest string, kind uint8) bool {
		kinds := []string{"upload", "upload-packed", "copy", "move", "cross", "download", "download-packed", "remove"}
		req := TransferRequest{Session: sess, TargetSession: target, Kind: kinds[int(kind)%len(kinds)], Remote: remote, Destination: dest}
		spot, ok := landsIn(req)
		switch req.Kind {
		case "upload", "upload-packed":
			return ok == (remote != "") && (!ok || spot == fileSpot{sess, path.Dir(remote)})
		case "copy", "move", "cross":
			want := orDefault(target, sess)
			return ok == (dest != "") && (!ok || spot == fileSpot{want, path.Dir(dest)})
		}
		return !ok
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(1), MaxCount: 2000}); e != nil {
		t.Fatal(e)
	}
}

// pnQuickRand is testing/quick's generator, seeded so a failure reproduces.
func pnQuickRand(seed int64) *mrand.Rand { return mrand.New(mrand.NewSource(seed)) }

// ---------------------------------------------------------------------------------------------------
// ae9e4c8 process memory. Property: a process's memory never reads 1024M or more: every figure in
// megabytes is below 1024 once rounded, and every amount that would round to 1024M reads in gigabytes.
// ---------------------------------------------------------------------------------------------------

func TestPropProcessMemoryNeverReads1024M(t *testing.T) {
	check := func(mb float64) bool {
		got := procMemory(mb)
		switch {
		case strings.HasSuffix(got, "M"):
			v, e := strconv.ParseFloat(strings.TrimSuffix(got, "M"), 64)
			return e == nil && v < 1024
		case strings.HasSuffix(got, "G"):
			v, e := strconv.ParseFloat(strings.TrimSuffix(got, "G"), 64)
			return e == nil && v >= 1.0 && mb >= 1023.5
		}
		return false
	}
	if e := quick.Check(func(x uint32) bool { return check(float64(x%(1<<22)) / 997) }, &quick.Config{Rand: pnQuickRand(2), MaxCount: 5000}); e != nil {
		t.Fatal(e)
	}
	for mb := 1022.0; mb < 1025; mb += 0.01 { // the edge, densely
		if !check(mb) {
			t.Fatalf("%v reads %s", mb, procMemory(mb))
		}
	}
}

// Implicit invariant of every size the panels print (the list, transfers, the monitor): a figure never reads
// 1024.0 of a unit, as procMemory once did. humanSize divides while v >= 1024 and only then rounds, so
// 1048575 bytes (1023.999K) prints as "1024.0K".
func TestPropHumanSizeNeverReads1024OfAUnit(t *testing.T) {
	f := func(n uint64) bool {
		s := humanSize(int64(n >> 4))
		return !strings.HasPrefix(s, "1024.0")
	}
	for _, n := range []int64{1048575, 1<<30 - 1, 1<<20 - 30} {
		if s := humanSize(n); strings.HasPrefix(s, "1024.0") {
			t.Fatalf("humanSize(%d) = %s", n, s)
		}
	}
	// Densely around every unit edge below T: no 1024.0, and the figure never goes down as the size grows.
	for unit := int64(1 << 10); unit <= 1<<30; unit <<= 10 {
		edge := unit << 10
		prev := 0.0
		for d := -unit / 10; d <= unit/10; d += max(1, unit/5000) {
			n := edge + d
			s := humanSize(n)
			if strings.HasPrefix(s, "1024.0") {
				t.Fatalf("humanSize(%d) = %s", n, s)
			}
			var v float64
			var u string
			if _, err := fmt.Sscanf(s, "%f%s", &v, &u); err != nil {
				t.Fatalf("humanSize(%d) = %q: %v", n, s, err)
			}
			scaled := v * float64(int64(1)<<(10*strings.Index("BKMGT", u)))
			if scaled < prev {
				t.Fatalf("humanSize(%d) = %s reads less than the size before it", n, s)
			}
			prev = scaled
		}
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(3), MaxCount: 5000}); e != nil {
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------------------------------------------
// 1693588 agent toast. Property: whatever the request's text (a script of many lines, tabs, runs of
// spaces), the toast's description is one line: no line break, tab or run of spaces, at most 60 runes of
// what it does after the target, and still the request's words in order.
// ---------------------------------------------------------------------------------------------------

func TestPropPendingAgentToastIsOneLine(t *testing.T) {
	r := rand.New(rand.NewPCG(16, 93))
	spaces := []string{" ", "  ", "\n", "\r\n", "\t", "\n  ", " \t\n"}
	now := time.Unix(1_800_000_000, 0)
	for range 2000 {
		var words []string
		var b strings.Builder
		for i := range 1 + r.IntN(12) {
			w := pnWord(r)
			words = append(words, w)
			if i > 0 || r.IntN(3) == 0 {
				b.WriteString(pnPick(r, spaces))
			}
			b.WriteString(w)
		}
		if r.IntN(3) == 0 {
			b.WriteString(pnPick(r, spaces))
		}
		tool := pnPick(r, []string{"exec", "session_send_text", "session_open", "file_write"})
		target := pnPick(r, []string{"", "prod-web-01", "db"})
		ps := []agent.Pending{{ID: "x", Tool: tool, TargetName: target, Summary: b.String(), CreatedAt: now}}
		_, desc := pendingToast(ps)
		if strings.ContainsAny(desc, "\n\r\t") || strings.Contains(desc, "  ") {
			t.Fatalf("not one line: %q (summary %q)", desc, b.String())
		}
		what := desc
		if target != "" {
			what = strings.TrimPrefix(desc, target+" · ")
		}
		if n := utf8.RuneCountInString(strings.TrimSuffix(what, "…")); n > 60 {
			t.Fatalf("%d runes: %q", n, desc)
		}
		if tool == "exec" {
			if want := clip(strings.Join(words, " "), 60); what != want {
				t.Fatalf("exec reads %q, want %q", what, want)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 188dcf7, bb2cce7 errors in Chinese. Property: an error that contains a known cause (in any letter case,
// with any server wording around it) reads as its Chinese reason, which no longer carries the English cause;
// an error with no known cause is returned unchanged and unknown. Never panics (fuzz).
// ---------------------------------------------------------------------------------------------------

var pnKnownCauses = []string{
	"unable to authenticate", "connection refused", "no route to host", "network is unreachable", "host is down",
	"no such host", "i/o timeout", "deadline exceeded", "timed out", "connection reset", "permission denied",
	"no such file", "file does not exist", "file exists", "knownhosts: key mismatch", "resource is in use",
	"remote file changed since open",
}

func pnRandCase(r *rand.Rand, s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' && r.IntN(2) == 0 {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func TestPropHumanizeKnownCausesReadInChinese(t *testing.T) {
	r := rand.New(rand.NewPCG(188, 1))
	contexts := []string{"", "sftp: ", "ssh: handshake failed: ", "delete folder: ", "dial tcp 10.0.0.1:22: ", "store: constraint: "}
	for range 3000 {
		cause := pnPick(r, pnKnownCauses)
		msg := pnPick(r, contexts) + pnRandCase(r, cause) + pnPick(r, []string{"", " (SSH_FX_FAILURE)", ": 3 references", "\nmore"})
		text, ok := humanize(msg)
		if !ok || text == msg || strings.Contains(strings.ToLower(text), cause) {
			t.Fatalf("humanize(%q) = %q, %v", msg, text, ok)
		}
	}
	// Words with none of the causes stay as they were.
	f := func(s string) bool {
		low := strings.ToLower(s)
		for _, c := range pnKnownCauses {
			if strings.Contains(low, c) {
				return true
			}
		}
		text, ok := humanize(s)
		return text == s && !ok
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(4), MaxCount: 3000}); e != nil {
		t.Fatal(e)
	}
}

func FuzzPropHumanizeAndListReason(f *testing.F) {
	for _, s := range append(slices.Clone(pnKnownCauses), "", "subsystem request failed", "\x00\xff", "SFTP: Permission Denied") {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, msg string) {
		text, ok := humanize(msg)
		if !ok && text != msg || ok && text == "" {
			t.Fatalf("humanize(%q) = %q, %v", msg, text, ok)
		}
		// e5a959b: a failed listing always says why, in words; the server's own wording is kept as the
		// detail exactly when it is not a known cause.
		reason, detail := listReason(msg)
		if reason == "" || reason == msg && msg != "" {
			t.Fatalf("listReason(%q) = %q", msg, reason)
		}
		known := ok || strings.Contains(strings.ToLower(msg), "subsystem")
		if known != (detail == "") && msg != "" {
			t.Fatalf("listReason(%q) detail %q (known %v)", msg, detail, known)
		}
	})
}

// ---------------------------------------------------------------------------------------------------
// a9e3e29 names in a delete confirm. Property: for any set of files, the confirm names the first five, each
// whole in 「」 (so 2026-11-01 or a name with 、 reads as one), names no file past the fifth, and says how
// many there are exactly when there are more than five.
// ---------------------------------------------------------------------------------------------------

func TestPropDeleteConfirmNamesEachFileWhole(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 3))
	for range 1500 {
		n := 1 + r.IntN(12)
		files := make([]sftpfs.Entry, n)
		for i := range files {
			files[i].Name = fmt.Sprintf("%s%s-%d", pnWord(r), pnPick(r, []string{"", "、", " ", "2026-11-01"}), i)
		}
		got := fileNames(files)
		for i, f := range files {
			if in := strings.Contains(got, "「"+f.Name+"」"); in != (i < 5) {
				t.Fatalf("%q names %q: %v", got, f.Name, in)
			}
		}
		if more := strings.HasSuffix(got, fmt.Sprintf("等 %d 项", n)); more != (n > 5) {
			t.Fatalf("%d files: %q", n, got)
		}
		if strings.Count(got, "「") != min(n, 5) {
			t.Fatalf("%q", got)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 01dd5b0 transfer rows. Property: a row never shows a size nothing moved for (「失败 · 0 B」), and shows the
// bytes moved whenever some did, for any state, attempt and total.
// ---------------------------------------------------------------------------------------------------

func TestPropTransferDetailShowsOnlySizesThatMoved(t *testing.T) {
	f := func(bytes, total uint32, state, attempt uint8, items bool) bool {
		j := transfer.Job{State: []string{"queued", "running", "done", "failed", "cancelled"}[int(state)%5], Bytes: int64(bytes % 5000000), Total: int64(total % 3 * total), Attempt: 1 + int(attempt%4), Items: items}
		if j.Bytes%3 == 0 {
			j.Bytes = 0
		}
		word := map[string]string{"queued": "等待", "running": "进行中", "done": "完成", "failed": "失败", "cancelled": "已取消"}[j.State]
		d := transferDetail(j, word)
		if !strings.HasPrefix(d, word) {
			return false
		}
		if j.Bytes == 0 && j.Total == 0 && (strings.Contains(d, "0 B") || strings.Contains(d, "已删除 0")) {
			return false
		}
		if j.Bytes > 0 && !j.Items && !strings.Contains(d, humanSize(j.Bytes)) {
			return false
		}
		return j.Attempt > 1 == strings.Contains(d, fmt.Sprintf("第 %d 次", j.Attempt))
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(5), MaxCount: 4000}); e != nil {
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------------------------------------------
// 5f35e65 chart colors. Property: a series' color is its metric's, in both themes, and a name the palette
// does not know is the accent, never an unset (black, transparent) color.
// ---------------------------------------------------------------------------------------------------

func TestPropMetricColorFallsBackToTheAccent(t *testing.T) {
	known := map[string]bool{"cpu": true, "mem": true, "swap": true, "disk": true, "up": true, "down": true}
	f := func(name string, dark bool) bool {
		th := ui.LightTheme()
		if dark {
			th = ui.DarkTheme()
		}
		got := kit.MetricColor(th, name)
		if known[name] {
			return got != (ui.Color{})
		}
		return got == th.Accent
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(6), MaxCount: 2000}); e != nil {
		t.Fatal(e)
	}
	for name := range known {
		for _, dark := range []bool{false, true} {
			if !f(name, dark) {
				t.Fatal(name, dark)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// af000a7, 60aa38e, 9002622 the follow hint. Properties, over every Shell 集成 setting, hook outcome (on its
// way, typed, not bash/zsh, any other error) and system:
//   - while the automatic hook is on its way, or once it is typed, there is no banner (text == "");
//   - the hint warns exactly when the automatic hook failed;
//   - followPending holds exactly while the automatic hook is on its way and the folder is not told;
//   - a hint that says what to do names the app's palette shortcut of this system (appShortcutLabel K,
//     which a focused terminal does not take), and a palette entry the palette really lists.
// ---------------------------------------------------------------------------------------------------

func TestPropFollowHintSaysWhatToDoAndNothingWhileSettingUp(t *testing.T) {
	r := rand.New(rand.NewPCG(60, 1))
	defer func(old string) { osName = old }(osName)
	quoted := func(s string) []string {
		var out []string
		for {
			_, rest, ok := strings.Cut(s, "「")
			if !ok {
				return out
			}
			name, after, _ := strings.Cut(rest, "」")
			out, s = append(out, name), after
		}
	}
	for range 1500 {
		osName = pnPick(r, []string{"darwin", "linux", "windows"})
		prefs := model.Preferences{ShellIntegration: pnPick(r, []string{"", "auto", "manual", "off"})}
		hooks := map[string]error{}
		outcome := r.IntN(4)
		switch outcome {
		case 1:
			hooks["s"] = nil
		case 2:
			hooks["s"] = errors.New("login shell /bin/fish is not bash or zsh")
		case 3:
			hooks["s"] = errors.New(pnPick(r, []string{"write hook: permission denied", "i/o timeout", pnWord(r)}))
		}
		text, warn := followHintText(prefs, hooks, "s")
		auto := prefs.ShellAuto()
		if auto && (outcome == 0 || outcome == 1) && text != "" {
			t.Fatalf("a banner while the hook is on its way or typed: %q", text)
		}
		if warn != (auto && outcome >= 2) {
			t.Fatalf("warn %v for %+v outcome %d", warn, prefs, outcome)
		}
		p := newPnPlat()
		p.prefs = prefs
		if r.IntN(3) == 0 {
			p.dirs["s"] = "/srv"
		}
		a := pnApp(p, "s")
		a.files.hooks = hooks
		if got, want := a.followPending("s"), auto && outcome == 0 && p.dirs["s"] == ""; got != want {
			t.Fatalf("followPending %v, want %v (%+v outcome %d)", got, want, prefs, outcome)
		}
		if !strings.Contains(text, "执行") {
			continue
		}
		if !strings.Contains(text, "按 "+appShortcutLabel("K")+" ") {
			t.Fatalf("%s: %q does not name %s", osName, text, appShortcutLabel("K"))
		}
		var titles []string
		for _, it := range a.paletteItems() {
			titles = append(titles, it.title)
		}
		for _, name := range quoted(text) {
			if strings.HasPrefix(name, "设置") {
				continue
			}
			if !slices.ContainsFunc(titles, func(s string) bool { return strings.HasPrefix(s, name) }) {
				t.Fatalf("the hint names 「%s」, which the palette does not list: %q", name, titles)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 4a976b9, 7d7e9f6 monitor failures. Model: per host, failed samples count against the session that
// sent them; a good sample, or a failure from another session, starts the count again. Properties, over
// random streams of good and failed samples from three sessions on two hosts:
//   - a session's server is given up on (monitorStopped) exactly when its host's last stopAfter or more
//     samples failed, all from that session;
//   - the failure is logged once per run, at the stopAfter-th failure, not at every sample;
//   - the log line is Chinese (no known English cause in it) and keeps the original error as its detail.
// ---------------------------------------------------------------------------------------------------

func TestPropMonitorGivesUpAfterThreeAndLogsOnce(t *testing.T) {
	type pnHostModel struct {
		fails   int
		session string
	}
	errs := []string{"probe: i/o timeout", "ssh: connection reset by peer", "probe: unsupported platform", "exit status 127: " + "command not found"}
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 4))
		p := newPnPlat()
		a := pnApp(p, "s1", "s2", "s3")
		a.Tabs[0].Connection.ID, a.Tabs[1].Connection.ID, a.Tabs[2].Connection.ID = "h1", "h1", "h2"
		model := map[string]*pnHostModel{"h1": {}, "h2": {}}
		at := time.Unix(1_800_000_000, 0)
		logged := 0
		for i := range 150 {
			s := pnPick(r, a.Tabs)
			key := hostKey(s)
			h := model[key]
			at = at.Add(2 * time.Second)
			if r.IntN(4) == 0 {
				a.monitor.handle(a, Event{Monitor: &MonitorResult{Session: s.ID, Snapshot: monitor.Snapshot{At: at, MemoryTotal: 100}}})
				h.fails, h.session = 0, s.ID
			} else {
				raw := pnPick(r, errs)
				var err error = errors.New(raw)
				if strings.Contains(raw, "unsupported") {
					err = fmt.Errorf("%w: %s", monitor.ErrUnsupported, raw)
				}
				a.monitor.handle(a, Event{Monitor: &MonitorResult{Session: s.ID, Err: err}})
				if h.session != s.ID {
					h.fails, h.session = 0, s.ID
				}
				h.fails++
				if h.fails == stopAfter {
					logged++
					last := a.logs[len(a.logs)-1]
					if last.detail != err.Error() || !strings.HasPrefix(last.text, "无法读取主机状态") {
						t.Fatalf("seed %d: log %+v for %q", seed, last, err)
					}
					if reason, known := humanize(err.Error()); known && (strings.Contains(last.text, raw) || !strings.Contains(last.text, reason)) {
						t.Fatalf("seed %d: the log line is not in Chinese: %q", seed, last.text)
					}
				}
			}
			n := 0
			for _, l := range a.logs {
				if strings.HasPrefix(l.text, "无法读取主机状态") {
					n++
				}
			}
			if n != logged {
				t.Fatalf("seed %d op %d: %d log lines, want %d", seed, i, n, logged)
			}
			for _, o := range a.Tabs {
				m := model[hostKey(o)]
				if got, want := a.monitorStopped(o), m.fails >= stopAfter && m.session == o.ID; got != want {
					t.Fatalf("seed %d op %d: %s stopped %v, want %v (model %+v)", seed, i, o.ID, got, want, *m)
				}
			}
		}
	}
}

// Implicit invariant: the monitor keeps at most 32 hosts, whatever order samples and failures of however
// many hosts come in, and the host a sample just came for is kept.
func TestPropMonitorKeepsAtMost32Hosts(t *testing.T) {
	r := rand.New(rand.NewPCG(32, 32))
	a := &App{}
	a.monitor.init()
	at := time.Unix(1_800_000_000, 0)
	for range 3000 {
		key := fmt.Sprint("h", r.IntN(80))
		at = at.Add(time.Duration(r.IntN(3000)) * time.Millisecond)
		if r.IntN(3) == 0 {
			a.monitor.entry(key).fails++
		} else {
			a.monitor.record(key, monitor.Snapshot{At: at})
		}
		if len(a.monitor.hosts) > 32 || a.monitor.hosts[key] == nil {
			t.Fatalf("%d hosts, %s kept: %v", len(a.monitor.hosts), key, a.monitor.hosts[key] != nil)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 4360758, ed713e3, a9e3e29 send to all. Model: the tabs connected when the user is asked. Properties, over
// random tabs (duplicate hosts, agents' tabs, disconnected ones), commands and changes while the confirm is
// open:
//   - the confirm counts and names every connected tab by its tab title, and no disconnected one;
//   - the command is set apart (the confirm's code, exactly), not mixed into the message;
//   - the confirmed send goes to exactly the tabs named, once each, never the active tab alone nor a tab
//     opened after the question.
// ---------------------------------------------------------------------------------------------------

func TestPropSendToAllGoesToExactlyTheTabsNamed(t *testing.T) {
	r := rand.New(rand.NewPCG(43, 60))
	for range 400 {
		p := newPnPlat()
		a := pnApp(p)
		n := 1 + r.IntN(14)
		var live []string
		var names []string
		for i := range n {
			id := fmt.Sprint("t", i)
			s := &Session{ID: id, Title: pnPick(r, []string{"prod-web-01", "db", "cache", pnWord(r)}), ByAgent: r.IntN(5) == 0}
			a.Tabs = append(a.Tabs, s)
			if r.IntN(4) == 0 {
				p.exited[id] = true
			}
		}
		for _, s := range a.Tabs {
			if !p.exited[s.ID] {
				live = append(live, s.ID)
				name := a.tabTitle(s)
				if s.ByAgent {
					name += "（Agent 打开）"
				}
				names = append(names, name)
			}
		}
		a.Active = r.IntN(n)
		cmd := "echo " + pnWord(r) + "-ZQ" + fmt.Sprint(r.IntN(1e6))
		a.sendToAll(cmd, true)
		c := a.dialogs.pending
		if len(live) == 0 {
			if c != nil {
				t.Fatal("asks with nothing to send to")
			}
			continue
		}
		if c == nil || c.code != cmd || strings.Contains(c.message, cmd) {
			t.Fatalf("the command is not set apart: %+v", c)
		}
		if !strings.Contains(c.message, fmt.Sprintf("%d 个会话", len(live))) || c.action != fmt.Sprintf("发送到 %d 个会话", len(live)) {
			t.Fatalf("count: %q / %q, want %d", c.message, c.action, len(live))
		}
		// The bulleted lines are exactly the connected tabs, in order, by tab title (an agent's tab marked as
		// such): no disconnected tab, no other tab, and not a title that merely starts the same.
		var listed []string
		for _, l := range strings.Split(c.message, "\n") {
			if rest, ok := strings.CutPrefix(l, "· "); ok {
				listed = append(listed, rest)
			}
		}
		if !slices.Equal(listed, names[:min(len(names), 10)]) {
			t.Fatalf("named %q, want %q", listed, names[:min(len(names), 10)])
		}
		// Meanwhile a tab opens and the user switches to it.
		a.Tabs = append(a.Tabs, &Session{ID: "late", Title: "late"})
		a.Active = len(a.Tabs) - 1
		c.run()
		var got []string
		for _, s := range p.sent {
			if s.text != cmd {
				t.Fatalf("sent %q", s.text)
			}
			got = append(got, s.session)
		}
		if !slices.Equal(got, live) {
			t.Fatalf("sent to %v, want the tabs named %v", got, live)
		}
	}
}

// Implicit invariant the confirms rely on to tell tabs apart: no two automatic tab titles read alike.
// tabTitle numbers a repeat of an earlier tab's title 「名称 (2)」, but a host whose own name is
// 「web (2)」 reads the same as the second tab of 「web」.
func TestPropAutomaticTabTitlesAreDistinct(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 5))
	for range 2000 {
		a := &App{}
		for i := range 1 + r.IntN(6) {
			a.Tabs = append(a.Tabs, &Session{ID: fmt.Sprint(i), Title: pnPick(r, []string{"web", "db", "web (2)", "db (3)"})})
		}
		seen := map[string]bool{}
		for _, s := range a.Tabs {
			title := a.tabTitle(s)
			if seen[title] {
				t.Fatalf("two tabs read %q: %v", title, a.Tabs)
			}
			seen[title] = true
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// ad2d35e 在 SFTP 中显示. Property: a finished transfer offers to show its server's folder exactly when
// that session's tab is open and still connected; a download always offers its local folder.
// ---------------------------------------------------------------------------------------------------

func TestPropRevealTransferOnlyForALiveSession(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 2))
	for range 60 {
		p := newPnPlat()
		a := pnApp(p, "one", "two", "three")
		for _, id := range []string{"one", "two", "three"} {
			p.exited[id] = r.IntN(2) == 0
		}
		job := "j"
		var want string
		switch r.IntN(3) {
		case 0:
			a.files.ends[job] = transferEnd{local: "/Users/me/Downloads/" + pnWord(r)}
			want = "打开文件夹"
		default:
			sess := pnPick(r, []string{"one", "two", "three", "closed"})
			a.files.ends[job] = transferEnd{spot: fileSpot{sess, "/srv/" + pnWord(r)}}
			if sess != "closed" && !p.exited[sess] {
				want = "在 SFTP 中显示"
			}
		}
		tt := pnView(a, 400, 200, func(c *ui.Context) { a.revealTransfer(c, job) })
		tt.Frame()
		_, sftp := tt.Access("在 SFTP 中显示")
		_, folder := tt.Access("打开文件夹")
		if sftp != (want == "在 SFTP 中显示") || folder != (want == "打开文件夹") {
			t.Fatalf("end %+v exited %v: sftp %v folder %v, want %q", a.files.ends[job], p.exited, sftp, folder, want)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 2f8eaf7 interface choice. Property: however many interfaces or disks a host lists, every one of them,
// the last included, can be chosen in the compact select of a small window.
// ---------------------------------------------------------------------------------------------------

func TestPropCompactSelectReachesEveryOption(t *testing.T) {
	r := rand.New(rand.NewPCG(26, 0))
	for _, n := range []int{1, 3, 12, 25 + r.IntN(10), 60 + r.IntN(30)} {
		opts := []string{allNICs}
		for i := range n {
			opts = append(opts, fmt.Sprintf("veth%03d", i))
		}
		want := opts[len(opts)-1]
		if r.IntN(2) == 0 && n > 2 {
			want = opts[1+r.IntN(n)]
		}
		v := allNICs
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).Fill().Padding(20).Children(func() { kit.CompactSelect(c, "网卡", &v, opts, allNICs) })
		}, 400, 500)
		tt.Frame()
		if e := tt.Click("网卡"); e != nil {
			t.Fatal(e)
		}
		// Scroll the list down until the option can be clicked, as a user would.
		var err error
		for range 60 {
			if err = tt.Click(want); err == nil {
				break
			}
			tt.Scroll(80, 150, 0, 60)
		}
		if err != nil {
			t.Fatalf("%d options: %v", n, err)
		}
		if v != want {
			t.Fatalf("%d options: chose %q, want %q", n, v, want)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// c416303 a folder that failed to list. Properties, for any folder asked of a session whose list has not
// come (home, the root, any path) while another session's list is shown at any path:
//   - the error page names the folder asked for (~ for home) and offers 前往根目录 / when home failed,
//     回到主目录 otherwise;
//   - the address bar names the folder asked for, shows no crumbs of the other session's list, and a path
//     typed into it starts from the folder asked for, never from the other session's.
// ---------------------------------------------------------------------------------------------------

func TestPropUnlistedSessionNeverShowsAnotherSessionsPath(t *testing.T) {
	r := rand.New(rand.NewPCG(41, 6))
	for range 60 {
		p := newPnPlat()
		a := pnApp(p, "one", "two")
		shown := "/" + pnWord(r) + "/" + pnWord(r)
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: shown}})
		asked := pnPick(r, []string{".", "", "/", "/var/" + pnWord(r), "/" + pnWord(r)})
		if asked != "" {
			a.files.paths["two"] = asked
		}
		a.Active = 1
		tt := pnView(a, 700, 400, func(c *ui.Context) {
			ui.Row(c).FillWidth().Children(func() { a.pathBar(c, "two") })
			a.listError(c, "two", "权限不足")
		})
		tt.Frame()
		home := asked == "" || asked == "."
		if !tt.HasText("无法读取目录 " + shownDir(asked)) {
			t.Fatalf("asked %q: %q", asked, tt.Texts())
		}
		if _, root := tt.Access("前往根目录 /"); root != home {
			t.Fatalf("asked %q: 前往根目录 %v", asked, root)
		}
		if _, back := tt.Access("回到主目录"); back == home {
			t.Fatalf("asked %q: 回到主目录 %v", asked, back)
		}
		if _, ok := tt.Access("远程目录 " + shownDir(asked)); !ok {
			t.Fatalf("asked %q: the address bar does not name it", asked)
		}
		if _, crumbs := tt.Access("路径"); crumbs {
			t.Fatalf("asked %q: the address bar shows crumbs of %s", asked, shown)
		}
		for _, s := range tt.Texts() {
			if strings.Contains(s, shown) && shown != asked {
				t.Fatalf("asked %q: shows %s of another session", asked, shown)
			}
		}
		if e := tt.Click("输入路径"); e != nil {
			t.Fatal(e)
		}
		if want := strings.TrimPrefix(asked, "."); a.files.pathInput != want {
			t.Fatalf("asked %q: a typed path starts from %q", asked, a.files.pathInput)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// a0dc703, eb725ef the left column's monitor. Properties, over connected / disconnected, with or without
// figures, and any number of probe warnings:
//   - 连接已断开 is said under the session card only when there is nothing to show (once), never beside
//     the figures the disconnect left;
//   - warnings are one quiet line (部分信息无法读取), never the probe's own lines.
// ---------------------------------------------------------------------------------------------------

func TestPropMonitorSaysTheDisconnectOnlyWhenEmpty(t *testing.T) {
	r := rand.New(rand.NewPCG(10, 13))
	for range 60 {
		p := newPnPlat()
		a := pnApp(p, "one")
		s := a.Tabs[0]
		exited, has := r.IntN(2) == 0, r.IntN(2) == 0
		p.exited["one"] = exited
		var warnings []string
		for range r.IntN(4) {
			warnings = append(warnings, "probe: "+pnWord(r)+" unreadable")
		}
		h := a.monitor.entry(hostKey(s))
		if has {
			a.monitor.record(hostKey(s), monitor.Snapshot{At: time.Now(), MemoryTotal: 1024, MemoryAvailable: 512, Load: "0.42 0.38 0.35", Warnings: warnings})
			h.session = "one"
		}
		tt := pnView(a, 300, 700, func(c *ui.Context) { a.monitorBody(c, s, h, has, false) })
		tt.Frame()
		want := 0
		if exited && !has {
			want = 1
		}
		if got := pnCountExact(tt, "连接已断开"); got != want {
			t.Fatalf("exited %v has %v: 连接已断开 %d times, want %d: %q", exited, has, got, want, tt.Texts())
		}
		wantWarn := 0
		if has && len(warnings) > 0 {
			wantWarn = 1
		}
		if got := pnCountExact(tt, "部分信息无法读取"); got != wantWarn {
			t.Fatalf("%d warnings: %d lines", len(warnings), got)
		}
		for _, w := range warnings {
			if tt.HasText(w) {
				t.Fatalf("the probe's own line %q shows", w)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// d0d32e1 an unreadable server. Property: for any reason the samples failed, 重试 comes first and 关闭状态
// 监控 beside it on the same line, in both placements of the panel.
// ---------------------------------------------------------------------------------------------------

func TestPropMonitorUnreadableOffersRetryFirst(t *testing.T) {
	r := rand.New(rand.NewPCG(0xd0, 1))
	for range 30 {
		p := newPnPlat()
		a := pnApp(p, "one")
		s := a.Tabs[0]
		var err error = errors.New(pnWord(r))
		if r.IntN(2) == 0 {
			err = fmt.Errorf("%w: %s", monitor.ErrUnsupported, pnWord(r))
		}
		h := a.monitor.entry(hostKey(s))
		h.fails, h.failSession, h.failErr = stopAfter, "one", err
		centered := r.IntN(2) == 0
		tt := pnView(a, 320, 300, func(c *ui.Context) { a.monitorUnreadable(c, s, centered) })
		tt.Frame()
		retry, ok1 := tt.Access("重试")
		off, ok2 := tt.Access("关闭状态监控")
		if !ok1 || !ok2 {
			t.Fatalf("missing a way on: %q", tt.Texts())
		}
		if mid := func(b ui.Rect) float32 { return b.Y + b.H/2 }; retry.Bounds.X >= off.Bounds.X || mid(retry.Bounds)-mid(off.Bounds) > 1 || mid(off.Bounds)-mid(retry.Bounds) > 1 {
			t.Fatalf("%v: 重试 at %+v, 关闭状态监控 at %+v", err, retry.Bounds, off.Bounds)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// fd81e48 a click on a snippet. Model: a single click puts a one-line snippet in the command bar (a
// script waits for ▶) and sends nothing; a double click sends it once to the active session. Property over
// random lists of snippets and random sequences of single and double clicks.
// ---------------------------------------------------------------------------------------------------

func TestPropSnippetClickFillsAndOnlyDoubleClickSends(t *testing.T) {
	r := rand.New(rand.NewPCG(0xfd, 81))
	for seed := range 12 {
		p := newPnPlat()
		a := pnApp(p, "one", "two")
		a.Active = r.IntN(2)
		now := time.Unix(1_800_000_000, 0)
		a.Clock = func() time.Time { return now }
		var cmds []model.Command
		for i := range 2 + r.IntN(4) {
			text := "echo " + pnWord(r)
			if r.IntN(4) == 0 {
				text += "\nuptime"
			}
			cmds = append(cmds, model.Command{ID: fmt.Sprint("c", i), Name: fmt.Sprintf("片段%d", i), Text: text})
		}
		tt := pnView(a, 360, 600, func(c *ui.Context) {
			for _, v := range cmds {
				a.snippetRow(c, v)
			}
		})
		tt.Frame()
		var wantSent []pnSend
		for range 10 {
			v := pnPick(r, cmds)
			b, ok := tt.Find("片段 " + v.Name)
			if !ok {
				t.Fatal("no row", v.Name)
			}
			x, y := b.X+8, b.Y+b.H/2
			now = now.Add(2 * time.Second)
			tt.Advance(2 * time.Second)
			barBefore := a.cmdbar.text
			if r.IntN(3) == 0 {
				tt.ClickAt(x, y)
				tt.ClickAt(x, y)
				tt.Frame()
				wantSent = append(wantSent, pnSend{a.Tabs[a.Active].ID, v.Text})
			} else {
				tt.ClickAt(x, y)
				tt.Frame()
				want := barBefore
				if !strings.Contains(strings.TrimSpace(v.Text), "\n") {
					want = v.Text
				}
				if a.cmdbar.text != want {
					t.Fatalf("seed %d: a click on %q left the bar %q, want %q", seed, v.Text, a.cmdbar.text, want)
				}
			}
			if !slices.Equal(p.sent, wantSent) {
				t.Fatalf("seed %d: sent %v, want %v", seed, p.sent, wantSent)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 74ffc56 Enter in the SFTP dialogs. Property: in 新建文件 / 新建目录 / 修改权限, Enter does what the
// primary button does: for any text typed, it acts once exactly when the button would be enabled (a name
// that is not blank; an octal mode), and a blank name leaves the dialog open with nothing done.
// ---------------------------------------------------------------------------------------------------

func TestPropEnterInTheFileDialogsActsAsTheButton(t *testing.T) {
	r := rand.New(rand.NewPCG(74, 0xff))
	for range 40 {
		p := newPnPlat()
		a := pnApp(p, "one")
		a.files.handle(a, Event{Files: &FileListing{Session: "one", Path: "/dest"}})
		kind := pnPick(r, []string{"create", "mkdir", "chmod"})
		var typed string
		switch kind {
		case "chmod":
			typed = pnPick(r, []string{"644", "0755", "4755", "9", "abc", "", "77777"})
			a.files.selection.Clear()
			a.openFileDialog(kind, sftpfs.Entry{Name: "x", Path: "/dest/x", Mode: "-rw-r--r--"})
			a.files.dialog.text = ""
		default:
			typed = pnPick(r, []string{"a.txt", "  ", "", " dir2 ", pnWord(r), "a/b"})
			a.openFileDialog(kind, sftpfs.Entry{})
		}
		tt := pnView(a, 700, 600, func(c *ui.Context) { a.fileDialogView(c) })
		tt.Frame()
		tt.Type(typed)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		name := strings.TrimSpace(typed)
		var want [][3]string
		switch {
		case kind == "chmod":
			if m, ok := octalMode(typed); ok {
				want = [][3]string{{"chmod", "/dest/x", fmt.Sprintf("%o", m)}}
			}
		case name != "" && !strings.Contains(name, "/"):
			want = [][3]string{{kind, path.Join("/dest", name), ""}}
		}
		if !slices.Equal(p.actions, want) {
			t.Fatalf("%s, typed %q, Enter: %v, want %v", kind, typed, p.actions, want)
		}
		valid := name != ""
		if kind == "chmod" {
			_, valid = octalMode(typed)
		}
		if a.files.dialog.open == valid && (kind == "chmod" || !strings.Contains(name, "/")) {
			t.Fatalf("%s, typed %q: the dialog open %v after Enter", kind, typed, a.files.dialog.open)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 84c4eee quitting. Property: every quit the user asks for (the tray's, the shortcut's) goes through the
// exit guard: it quits at once exactly when nothing would be lost (no tab, or the confirm turned off, or
// already confirmed), and otherwise asks, without quitting.
// ---------------------------------------------------------------------------------------------------

func TestPropEveryQuitGoesThroughTheGuard(t *testing.T) {
	f := func(tabs uint8, noConfirm, confirmed, tray bool) bool {
		p := newPnPlat()
		a := pnApp(p)
		for i := range int(tabs % 4) {
			a.Tabs = append(a.Tabs, &Session{ID: fmt.Sprint(i)})
		}
		a.Prefs.NoCloseConfirm, a.ExitConfirmed = noConfirm, confirmed
		if tray {
			a.TrayQuit()
		} else {
			a.RequestQuit()
		}
		safe := confirmed || len(a.Tabs) == 0 || noConfirm
		return (p.quits == 1) == safe && a.ConfirmExit == !safe
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(84), MaxCount: 300}); e != nil {
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------------------------------------------
// 457e36a the connecting page. Property: for any host, with its own user or one from a shared credential,
// the page names the user it logs in as, never 「@host」 with an empty user while a credential has one.
// ---------------------------------------------------------------------------------------------------

func TestPropConnectingPageNamesTheLoginUser(t *testing.T) {
	r := rand.New(rand.NewPCG(45, 7))
	for range 40 {
		p := newPnPlat()
		cred := model.Credential{ID: "cr", Name: "运维账号", User: pnPick(r, []string{"ops", "deploy", "root"}), Auth: "password"}
		p.data.Credentials = []model.Credential{cred}
		a := pnApp(p)
		cc := model.Connection{ID: "h", Name: pnWord(r), Host: pnWord(r) + ".example.com", Port: 22 + r.IntN(3)}
		withCred := r.IntN(2) == 0
		if withCred {
			cc.CredentialID = "cr"
		} else {
			cc.User = pnPick(r, []string{"alice", "bob"})
		}
		user := cc.User
		if withCred {
			user = cred.User
		}
		tt := pnView(a, 700, 400, func(c *ui.Context) { a.connectingView(c, []model.Connection{cc}) })
		tt.Frame()
		want := user + "@" + cc.Address()
		if !tt.HasText(want) {
			t.Fatalf("credential %v: the page does not read %q: %q", withCred, want, tt.Texts())
		}
		for _, s := range tt.Texts() {
			if strings.HasPrefix(s, "@") {
				t.Fatalf("names an empty user: %q", s)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// 96a712c, 9002622, 7d7e9f6 events the window applies (poll). Properties over random event streams:
//   - a terminal link opens without asking only when 打开链接前确认 is off; with it on, it is never opened
//     and waits in order for the confirm;
//   - the directory hook's outcome per session is the last one told, a failure is logged once per event
//     (in Chinese, the original as its detail), and the window never types into a terminal for it;
//   - a failed connect is logged as 「连接 <host> 失败：<reason>」 in Chinese, the server's words kept as
//     the detail.
// ---------------------------------------------------------------------------------------------------

func TestPropPollAppliesLinksHooksAndFailures(t *testing.T) {
	r := rand.New(rand.NewPCG(0x96, 0x90))
	for seed := range 30 {
		p := newPnPlat()
		p.prefs.HyperlinkConfirm = r.IntN(2) == 0
		a := pnApp(p, "one", "two")
		var links []string
		hooks := map[string]error{}
		hookLogs := 0
		for i := range 40 {
			var e Event
			switch r.IntN(3) {
			case 0:
				e.Link = "https://" + pnWord(r) + ".example/" + pnWord(r)
				links = append(links, e.Link)
			case 1:
				sess := pnPick(r, []string{"one", "two"})
				var err error
				if r.IntN(2) == 0 {
					err = errors.New(pnPick(r, []string{"write hook: permission denied", "login shell is not bash or zsh", pnWord(r)}))
					hookLogs++
				}
				hooks[sess] = err
				e.ShellHook = &ShellHookResult{Session: sess, Err: err}
			case 2:
				raw := "dial tcp: " + pnPick(r, pnKnownCauses)
				host := pnWord(r)
				e.Failed, e.Host, e.Message = "h-"+host, host, raw
				p.events = append(p.events, e)
				a.poll()
				var last logEntry
				for _, l := range a.logs {
					if l.detail == raw {
						last = l
					}
				}
				reason, _ := humanize(raw)
				if last.text != connectTitle(host, reason) || strings.Contains(last.text, raw) {
					t.Fatalf("seed %d op %d: logged %+v for %q", seed, i, last, raw)
				}
				continue
			}
			p.events = append(p.events, e)
			a.poll()
		}
		if p.prefs.HyperlinkConfirm {
			if len(p.opened) != 0 || !slices.Equal(a.dialogs.links, links) {
				t.Fatalf("seed %d: confirm on: opened %v, waiting %v, want %v", seed, p.opened, a.dialogs.links, links)
			}
		} else if !slices.Equal(p.opened, links) || len(a.dialogs.links) != 0 {
			t.Fatalf("seed %d: confirm off: opened %v, want %v", seed, p.opened, links)
		}
		for s, e := range hooks {
			if got, ok := a.files.hooks[s]; !ok || got != e {
				t.Fatalf("seed %d: hook of %s is %v, want %v", seed, s, got, e)
			}
		}
		n := 0
		for _, l := range a.logs {
			if strings.HasPrefix(l.text, "Shell 集成未启用") {
				n++
				if l.detail == "" {
					t.Fatalf("seed %d: hook failure logged without its error: %+v", seed, l)
				}
			}
		}
		if n != min(hookLogs, 100) || len(p.sent) != 0 {
			t.Fatalf("seed %d: %d hook logs, want %d; typed %v", seed, n, hookLogs, p.sent)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// Implicit invariants of the SFTP list's helpers.
// ---------------------------------------------------------------------------------------------------

// naturalCompare is a total preorder (the list's sort needs one): reflexive, antisymmetric in sign, and
// transitive, over names built from digits, letters of both cases, and runs of leading zeros.
func TestPropNaturalCompareIsATotalPreorder(t *testing.T) {
	r := rand.New(rand.NewPCG(61, 0))
	parts := []string{"a", "B", "file", "0", "00", "1", "01", "2", "10", "009", "x", "-", ".", "é", "Z"}
	name := func() string {
		var b strings.Builder
		for range 1 + r.IntN(4) {
			b.WriteString(pnPick(r, parts))
		}
		return b.String()
	}
	sign := func(x int) int { return max(-1, min(1, x)) }
	for range 20000 {
		x, y, z := name(), name(), name()
		if naturalCompare(x, x) != 0 {
			t.Fatalf("%q != itself", x)
		}
		if sign(naturalCompare(x, y)) != -sign(naturalCompare(y, x)) {
			t.Fatalf("not antisymmetric: %q %q", x, y)
		}
		if naturalCompare(x, y) <= 0 && naturalCompare(y, z) <= 0 && naturalCompare(x, z) > 0 {
			t.Fatalf("not transitive: %q <= %q <= %q but %q > %q", x, y, z, x, z)
		}
	}
}

// sortEntries keeps every folder before every file in both directions of every column, and keeps the
// entries it was given; filterEntries hides exactly the dotfiles when they are hidden.
func TestPropSortKeepsFoldersFirstAndFilterHidesOnlyDotfiles(t *testing.T) {
	r := rand.New(rand.NewPCG(62, 0))
	for range 500 {
		var s filesState
		for i := range r.IntN(20) {
			n := pnWord(r)
			if r.IntN(4) == 0 {
				n = "." + n
			}
			s.all = append(s.all, sftpfs.Entry{Name: n, Path: fmt.Sprint("/d/", i, n), Directory: r.IntN(3) == 0, Size: int64(r.IntN(5000)), Modified: time.Unix(int64(r.IntN(1e6)), 0)})
		}
		s.hidden = r.IntN(2) == 0
		s.sort = ui.SortOrder{Column: pnPick(r, []string{"", "name", "size", "modified"}), Descending: r.IntN(2) == 0}
		s.filterEntries()
		want := 0
		for _, f := range s.all {
			if s.hidden || !strings.HasPrefix(f.Name, ".") {
				want++
			}
		}
		if len(s.entries) != want {
			t.Fatalf("%d entries shown, want %d", len(s.entries), want)
		}
		seenFile := false
		for _, f := range s.entries {
			if !s.hidden && strings.HasPrefix(f.Name, ".") {
				t.Fatalf("a hidden dotfile shows: %s", f.Name)
			}
			if f.Directory && seenFile {
				t.Fatalf("a folder after a file (%+v)", s.sort)
			}
			seenFile = seenFile || !f.Directory
		}
	}
}

// The mode helpers agree: any mode chmod takes reads back the same through octalText / octalMode, and the
// boxes set from a mode give back that mode; an ls mode string reads as the bits it shows.
func TestPropFileModesRoundTrip(t *testing.T) {
	for mode := uint32(0); mode <= 0o7777; mode++ {
		if m, ok := octalMode(octalText(mode)); !ok || m != mode {
			t.Fatalf("%o -> %q -> %o %v", mode, octalText(mode), m, ok)
		}
		var d fileDialog
		d.setMode(mode)
		d.boxesChanged()
		if m, ok := octalMode(d.text); !ok || m != mode {
			t.Fatalf("boxes of %o read %q", mode, d.text)
		}
		ls := []byte("-")
		for i := range 9 {
			c := byte('-')
			if mode&(1<<uint(8-i)) != 0 {
				c = "rwxrwxrwx"[i]
			}
			ls = append(ls, c)
		}
		special := map[int]uint32{2: 0o4000, 5: 0o2000, 8: 0o1000}
		for i, bit := range special {
			if mode&bit != 0 {
				if ls[1+i] == '-' {
					ls[1+i] = "SST"[i/3]
				} else {
					ls[1+i] = "sst"[i/3]
				}
			}
		}
		if m, ok := modeOfLs(string(ls)); !ok || m != mode {
			t.Fatalf("%s reads %o, want %o", ls, m, mode)
		}
	}
}

// The address bar's crumbs lead back to the folder: the last crumb's path is the folder, cleaned, and each
// crumb's path is the folder above the next; pathBelow names a direct child of dir on the way to sub.
func TestPropCrumbsAndPathBelowAgreeWithPathClean(t *testing.T) {
	f := func(segs []uint8, extraSlashes bool) bool {
		var parts []string
		for _, s := range segs[:min(len(segs), 6)] {
			parts = append(parts, fmt.Sprintf("d%d", s%7))
		}
		sep := "/"
		if extraSlashes {
			sep = "//"
		}
		dir := "/" + strings.Join(parts, sep)
		cs := crumbs(dir)
		if crumbPath(cs, len(cs)-1) != path.Clean(dir) {
			return false
		}
		for i := 1; i < len(cs); i++ {
			if path.Dir(crumbPath(cs, i)) != crumbPath(cs, i-1) {
				return false
			}
		}
		clean := path.Clean(dir)
		for i := range len(cs) - 1 {
			above := crumbPath(cs, i)
			below := pathBelow(above, clean)
			if below != crumbPath(cs, i+1) {
				return false
			}
		}
		return pathBelow(clean, clean) == ""
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(63), MaxCount: 3000}); e != nil {
		t.Fatal(e)
	}
}

// A folder sent to the terminal (cd in terminal) is one word to the shell: shellQuote's output, read back
// by the shell's single-quote rules, is the folder exactly, for any bytes.
func TestPropShellQuoteReadsBackExactly(t *testing.T) {
	unquote := func(q string) (string, bool) {
		var b strings.Builder
		in := false
		for i := 0; i < len(q); i++ {
			switch c := q[i]; {
			case c == '\'':
				in = !in
			case in:
				b.WriteByte(c)
			case c == '\\' && i+1 < len(q):
				i++
				b.WriteByte(q[i])
			default:
				return "", false // an unquoted byte the shell would read
			}
		}
		return b.String(), !in
	}
	f := func(s string) bool {
		got, ok := unquote(shellQuote(s))
		return ok && got == s
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(64), MaxCount: 5000}); e != nil {
		t.Fatal(e)
	}
}

// safeTerminalPath refuses every control character (its own error says 路径包含控制字符): C0, DEL, the C1
// controls (U+0080–U+009F, among them U+009B CSI and U+0085 NEL), and a raw byte 0x80–0x9F that is not UTF-8
// (8-bit C1). Any other folder passes, a Latin-1 name included: the path is single-quoted for the shell.
func TestPropSafeTerminalPathRefusesEveryControl(t *testing.T) {
	for _, s := range []string{"/a\u009bb", "/a\x9bb", "/a\u0085b", "/a\x1bb", "/a\x7fb", "/a\x80", "/a\x9f"} {
		if safeTerminalPath(s) == nil {
			t.Fatalf("%q passes", s)
		}
	}
	for _, s := range []string{"/srv/web app", "/文件/目录", "/caf\xe9", "/a\u00a0b", "/a\ufffdb", "/emoji \U0001F600"} {
		if e := safeTerminalPath(s); e != nil {
			t.Fatalf("%q refused: %v", s, e)
		}
	}
	// The model: refused exactly when some rune is a control, or some byte that is not UTF-8 is 0x80–0x9F.
	model := func(s string) bool {
		for i := 0; i < len(s); {
			r, n := utf8.DecodeRuneInString(s[i:])
			if unicode.IsControl(r) || n == 1 && r == utf8.RuneError && s[i] >= 0x80 && s[i] < 0xa0 {
				return true
			}
			i += n
		}
		return false
	}
	r := rand.New(rand.NewPCG(5, 77))
	for range 20000 {
		b := make([]byte, r.IntN(12))
		for k := range b {
			switch r.IntN(4) {
			case 0:
				b[k] = byte(r.IntN(256))
			default:
				b[k] = byte(32 + r.IntN(95))
			}
		}
		s := string(b)
		if r.IntN(3) == 0 {
			s += string(rune(r.IntN(0x300)))
		}
		if got, want := safeTerminalPath(s) != nil, model(s); got != want {
			t.Fatalf("%q: refused %v, want %v", s, got, want)
		}
	}
}

// clip keeps at most n runes and never splits a rune, for any text.
func TestPropClipNeverSplitsARune(t *testing.T) {
	f := func(s string, n uint8) bool {
		k := int(n % 80)
		got := clip(s, k)
		body := strings.TrimSuffix(got, "…")
		return utf8.RuneCountInString(body) <= k && strings.HasPrefix(s, body) && (got == s || utf8.ValidString(s) == utf8.ValidString(body))
	}
	if e := quick.Check(f, &quick.Config{Rand: pnQuickRand(65), MaxCount: 5000}); e != nil {
		t.Fatal(e)
	}
}

// connState words the states it knows and leaves any other as it came, never panicking.
func FuzzPropConnState(f *testing.F) {
	for _, s := range []string{"LISTEN", "ESTAB", "time_wait", "FIN-WAIT1", "", "weird", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := connState(s)
		if got != s && connState(got) != got {
			t.Fatalf("%q -> %q -> %q", s, got, connState(got))
		}
	})
}
