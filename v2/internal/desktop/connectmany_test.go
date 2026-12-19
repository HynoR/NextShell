package desktop

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// manyServer is an SSH server whose logins wait, once gated, until the test lets one through. The user names
// the host.
type manyServer struct {
	addr       string
	gate       chan struct{} // nil: logins do not wait
	entered    chan string   // the user of each login that waits
	mu         sync.Mutex
	busy, most int // logins under way, and the most there were
}

func newManyServer(t *testing.T, gated bool) *manyServer {
	t.Helper()
	s := &manyServer{entered: make(chan string, 100)}
	if gated {
		s.gate = make(chan struct{})
	}
	_, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	signer, e := ssh.NewSignerFromKey(priv)
	if e != nil {
		t.Fatal(e)
	}
	quit := make(chan struct{})
	login := func(user string) (*ssh.Permissions, error) {
		s.mu.Lock()
		s.busy++
		s.most = max(s.most, s.busy)
		s.mu.Unlock()
		if s.gate != nil {
			s.entered <- user
			select {
			case <-s.gate:
			case <-quit:
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.busy--
		return nil, nil
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if string(pw) != "secret" {
				return nil, errors.New("denied")
			}
			return login(c.User())
		},
		KeyboardInteractiveCallback: func(c ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			for _, q := range []string{"Password:", "Verification code:"} {
				a, e := ask("", "", []string{q}, []bool{false})
				if e != nil {
					return nil, e
				}
				if len(a) != 1 || a[0] != c.User()+q {
					return nil, errors.New("denied")
				}
			}
			return login(c.User())
		},
	}
	cfg.AddHostKey(signer)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	s.addr = l.Addr().String()
	var wg sync.WaitGroup
	var conns sync.Map
	wg.Go(func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			conns.Store(c, true)
			wg.Go(func() {
				defer c.Close()
				conn, chans, reqs, e := ssh.NewServerConn(c, cfg)
				if e != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for n := range chans {
					ch, rs, e := n.Accept()
					if e != nil {
						return
					}
					go func() {
						for r := range rs {
							r.Reply(r.Type == "pty-req" || r.Type == "shell", nil)
						}
					}()
					go io.Copy(io.Discard, ch)
				}
			})
		}
	})
	t.Cleanup(func() {
		close(quit)
		l.Close()
		conns.Range(func(c, _ any) bool { c.(net.Conn).Close(); return true })
		wg.Wait()
	})
	return s
}

// hosts saves n hosts u01, u02, … at the server, which is trusted unless unknown.
func (s *manyServer) hosts(t *testing.T, p *Platform, n int, change func(i int, c *model.Connection)) []model.Connection {
	t.Helper()
	p.trustNewHosts.Store(true)
	host, ps, _ := net.SplitHostPort(s.addr)
	port, _ := strconv.Atoi(ps)
	var out []model.Connection
	for i := range n {
		c := model.Connection{ID: p.NewID(), Name: fmt.Sprintf("h%02d", i+1), Host: host, Port: port, User: fmt.Sprintf("u%02d", i+1), Auth: "password", Encoding: "utf-8"}
		secret := "secret"
		if change != nil {
			change(i, &c)
		}
		if c.Notes == "ask" { // no password saved
			secret = ""
		}
		if e := p.SaveConnection(c, &secret); e != nil {
			t.Fatal(e)
		}
		out = append(out, c)
	}
	return out
}

// outcomes collects events until n hosts have ended, answering the questions with answer.
func outcomes(t *testing.T, p *Platform, n int, answer func(*appui.Prompt)) (connected, failed []string) {
	t.Helper()
	for len(connected)+len(failed) < n {
		e := anyEvent(t, p)
		switch {
		case e.Session != nil:
			connected = append(connected, e.Session.Connection.Name)
		case e.Failed != "":
			failed = append(failed, e.Host)
		case e.Prompt != nil && answer != nil:
			answer(e.Prompt)
		case e.Prompt != nil:
			t.Fatal("asked", e.Prompt)
		}
	}
	return connected, failed
}

var pendingEvents = map[*Platform][]appui.Event{}

// notes are the lines for 最近操作 anyEvent passed by.
var notes = map[*Platform][]string{}

// anyEvent is the next event that says something.
func anyEvent(t *testing.T, p *Platform) appui.Event {
	t.Helper()
	for until := time.Now().Add(30 * time.Second); time.Now().Before(until); time.Sleep(2 * time.Millisecond) {
		q := append(pendingEvents[p], p.Poll()...)
		for len(q) > 0 {
			e := q[0]
			q = q[1:]
			if e.Note != "" {
				notes[p] = append(notes[p], e.Note+" "+e.NoteDetail)
			}
			if e.Session != nil || e.Failed != "" || e.Prompt != nil {
				pendingEvents[p] = q
				return e
			}
		}
		pendingEvents[p] = nil
	}
	t.Fatal("event timeout")
	return appui.Event{}
}

// manyFree checks that nothing of ConnectMany is held any more.
func manyFree(t *testing.T, p *Platform) {
	t.Helper()
	waitIdle(t, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.connects) != 0 || len(p.manySlots) != 0 || len(p.manyAsking) != 0 {
		t.Fatal("left behind", len(p.connects), len(p.manySlots), len(p.manyAsking))
	}
}

func TestConnectManyFourAtATimeInOrder(t *testing.T) {
	s := newManyServer(t, true)
	p := desktopFixture(t)
	p.ConnectMany(s.hosts(t, p, 12, func(i int, c *model.Connection) {
		if i == 2 || i == 5 {
			c.Port = 1 // nobody listens
		}
	}))
	var first []string
	for range manySlots {
		first = append(first, <-s.entered)
	}
	slices.Sort(first)
	if !slices.Equal(first, []string{"u01", "u02", "u04", "u05"}) { // u03 failed at once
		t.Fatal("not in order", first)
	}
	for range 10 {
		s.gate <- struct{}{}
	}
	connected, failed := outcomes(t, p, 12, nil)
	slices.Sort(failed)
	if len(connected) != 10 || !slices.Equal(failed, []string{"h03", "h06"}) {
		t.Fatal(connected, failed)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.most != manySlots {
		t.Fatal("logins at the same time:", s.most)
	}
	manyFree(t, p)
}

// Questions come one at a time, each naming its host, and the hosts that need none do not wait for an answer.
func TestConnectManyUnansweredQuestionBlocksNobody(t *testing.T) {
	s := newManyServer(t, false)
	p := desktopFixture(t)
	p.ConnectMany(s.hosts(t, p, 14, func(i int, c *model.Connection) {
		switch {
		case i < 3:
			c.Notes = "ask"
		case i < 6:
			c.Auth = "keyboard"
		}
	}))
	var asked *appui.Prompt
	var connected []string
	for len(connected) < 8 || asked == nil {
		switch e := anyEvent(t, p); {
		case e.Session != nil:
			connected = append(connected, e.Session.Connection.Name)
		case e.Prompt != nil && asked == nil:
			asked = e.Prompt
		default:
			t.Fatalf("%+v", e)
		}
	}
	slices.Sort(connected)
	if connected[0] != "h07" || connected[7] != "h14" {
		t.Fatal(connected)
	}
	names := map[string]int{}
	answer := func(q *appui.Prompt) {
		var name, user, port string
		if _, e := fmt.Sscanf(q.Host, "%3s · %3s@127.0.0.1:%s", &name, &user, &port); e != nil || !q.Many {
			t.Fatal("does not name its host", q.Host)
		}
		names[name]++
		if q.Kind == appui.PromptPassword {
			q.Answers <- []string{"secret"}
		} else {
			q.Answers <- []string{user + q.Questions[0]}
		}
	}
	answer(asked)
	if got, failed := outcomes(t, p, 6, answer); len(got) != 6 {
		t.Fatal(got, failed)
	}
	for i := range 6 { // the second question of a login is the same login's, so none is asked twice
		if name := fmt.Sprintf("h%02d", i+1); names[name] != 1+i/3 {
			t.Fatal(name, names)
		}
	}
	manyFree(t, p)
}

// Several hosts at an address nobody trusted yet: one question, and the others go by its answer.
func TestConnectManyUnknownHostIsAskedOnce(t *testing.T) {
	s := newManyServer(t, false)
	p := desktopFixture(t)
	cs := s.hosts(t, p, 6, nil)
	p.trustNewHosts.Store(false)
	p.ConnectMany(cs)
	n := 0
	connected, _ := outcomes(t, p, 6, func(q *appui.Prompt) {
		if n++; q.Kind != appui.PromptHostKey {
			t.Fatal(q)
		}
		q.Answers <- []string{}
	})
	if len(connected) != 6 || n != 1 {
		t.Fatal(connected, n)
	}
	manyFree(t, p)
}

// A shared credential's password, once remembered, is not asked for again by the hosts after it.
func TestConnectManyRemembersACredential(t *testing.T) {
	s := newManyServer(t, false)
	p := desktopFixture(t)
	cr := model.Credential{ID: p.NewID(), Name: "ops", User: "ops", Auth: "password"}
	if e := p.SaveCredential(cr, nil); e != nil {
		t.Fatal(e)
	}
	p.ConnectMany(s.hosts(t, p, 6, func(_ int, c *model.Connection) { c.CredentialID = cr.ID; c.Notes = "ask" }))
	n := 0
	connected, _ := outcomes(t, p, 6, func(q *appui.Prompt) {
		n++
		q.Remember = true
		q.Answers <- []string{"secret"}
	})
	if len(connected) != 6 || n != 1 {
		t.Fatal(connected, n)
	}
}

// Giving up: a host that waits for its turn, one in its handshake and one whose question is up end without a
// word, and the others go on.
func TestConnectManyCancel(t *testing.T) {
	s := newManyServer(t, true)
	p := desktopFixture(t)
	cs := s.hosts(t, p, 8, func(i int, c *model.Connection) {
		if i == 0 {
			c.Notes = "ask"
		}
	})
	p.ConnectMany(cs)
	q := anyEvent(t, p).Prompt
	for range 3 { // u02, u03 and u04 fill the other slots
		<-s.entered
	}
	p.CancelConnect(cs[6].ID)
	p.CancelConnect(cs[2].ID)
	p.CancelConnect(cs[0].ID)
	<-q.Done
	for range 6 { // u03's login also waits at the server still
		s.gate <- struct{}{}
	}
	connected, failed := outcomes(t, p, 5, nil)
	slices.Sort(connected)
	if !slices.Equal(connected, []string{"h02", "h04", "h05", "h06", "h08"}) || len(failed) != 0 {
		t.Fatal(connected, failed)
	}
	manyFree(t, p)
	for _, e := range append(pendingEvents[p], p.Poll()...) {
		if e.Failed != "" || e.Session != nil {
			t.Fatalf("%+v", e)
		}
	}
}

// Quitting in the middle of a batch ends all of it: Shutdown waits for what it started.
func TestConnectManyQuit(t *testing.T) {
	s := newManyServer(t, true)
	p := desktopFixture(t)
	p.ConnectMany(s.hosts(t, p, 20, func(i int, c *model.Connection) {
		if i < 2 {
			c.Notes = "ask"
		}
	}))
	if anyEvent(t, p).Prompt == nil {
		t.Fatal("no question")
	}
	<-s.entered
	p.Shutdown()
	manyFree(t, p)
	p.ConnectMany([]model.Connection{{ID: "late"}}) // nothing starts any more
	waitIdle(t, p)
}

// 全部信任 pins the first-seen keys of the other hosts of the batch without a question, each with a line in
// 最近操作; a key that changed is still asked about, and once the batch is over the next connect asks again.
func TestConnectManyTrustRest(t *testing.T) {
	p := desktopFixture(t)
	var cs []model.Connection
	for i := range 4 {
		s := newManyServer(t, false)
		c := s.hosts(t, p, 1, func(_ int, c *model.Connection) { c.Name = fmt.Sprintf("h%02d", i+1) })[0]
		if i == 3 {
			if e := p.store.PinHost(s.addr, "SHA256:other"); e != nil {
				t.Fatal(e)
			}
		}
		cs = append(cs, c)
	}
	p.trustNewHosts.Store(false)
	p.ConnectMany(cs)
	asked, changed := 0, 0
	connected, failed := outcomes(t, p, 4, func(q *appui.Prompt) {
		switch q.Kind {
		case appui.PromptHostKey:
			asked++
			q.TrustRest = true
			q.Answers <- []string{}
		case appui.PromptHostKeyChanged:
			changed++
			q.Answers <- nil
		default:
			t.Fatal(q)
		}
	})
	if len(connected) != 3 || !slices.Equal(failed, []string{"h04"}) || asked != 1 || changed != 1 {
		t.Fatal(connected, failed, asked, changed)
	}
	manyFree(t, p)
	pendingEvents[p] = append(pendingEvents[p], p.Poll()...)
	for _, e := range pendingEvents[p] {
		if e.Note != "" {
			notes[p] = append(notes[p], e.Note+" "+e.NoteDetail)
		}
	}
	if len(notes[p]) != 2 {
		t.Fatal(notes[p])
	}
	for _, n := range notes[p] {
		if !strings.Contains(n, "全部信任") || !strings.Contains(n, "SHA256:") || !strings.Contains(n, " · 127.0.0.1:") {
			t.Fatal(n)
		}
	}

	// The batch is over: a new host is asked about, alone or in a batch.
	later := func() model.Connection {
		s := newManyServer(t, false)
		p.trustNewHosts.Store(false)
		c := s.hosts(t, p, 1, nil)[0]
		p.trustNewHosts.Store(false)
		return c
	}
	p.Connect(later())
	p.ConnectMany([]model.Connection{later(), later()})
	asked = 0
	if connected, _ := outcomes(t, p, 3, func(q *appui.Prompt) {
		if q.Kind != appui.PromptHostKey {
			t.Fatal(q)
		}
		asked++
		q.Answers <- []string{}
	}); len(connected) != 3 || asked != 3 {
		t.Fatal(connected, asked)
	}
	manyFree(t, p)
}
