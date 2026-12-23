package mcpendpoint

import (
	"context"
	"encoding/json"
	"net/http"
	"nextshell.dev/v2/internal/agent"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type reply struct {
	OK   bool
	Data struct {
		Status, RequestID, SessionID string
		Approved                     bool
	}
	Error struct {
		Code         string
		RetryAfterMs int
	}
}

func connect(t *testing.T, url, token, name string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil)
	s, e := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer{token}}, MaxRetries: -1}, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// focus calls session_focus, which this file's requests are for: the backend counts its runs.
func focus(s *mcp.ClientSession) (r reply, e error) {
	res, e := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_focus", Arguments: map[string]any{"target": "session"}})
	if e == nil {
		e = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &r)
	}
	return r, e
}

// focusWaiting returns a repeated call that waits for sure: of two, the one the other took over from has
// answered.
func focusWaiting(t *testing.T, s *mcp.ClientSession) <-chan reply {
	t.Helper()
	answers := make(chan reply, 2)
	for range 2 {
		go func() { r, _ := focus(s); answers <- r }()
	}
	if r := next(t, answers); r.Data.Status != "pending" || r.Data.Approved {
		t.Fatalf("%+v", r)
	}
	return answers
}
func next(t *testing.T, answers <-chan reply) reply {
	t.Helper()
	select {
	case r := <-answers:
		return r
	case <-time.After(10 * time.Second): // half of what a call waits by itself
		t.Fatal("the waiting call was held up")
		return reply{}
	}
}

// A client that repeats a waiting call as fast as it can, as one did 72898 times: the cards stay put, the
// log is kept, the app is not repainted, and an approved request runs once.
func TestHammeredRepeatsLeaveTheCardsAlone(t *testing.T) {
	b := &backend{}
	var changes atomic.Int32
	g := agent.New(b, func() { changes.Add(1) })
	token := testToken('a')
	e, err := New(token, g)
	if err != nil {
		t.Fatal(err)
	}
	url, err := e.Start("0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })

	calm, wild := connect(t, url, token, "calm"), connect(t, url, token, "wild")
	var ids []string
	for _, s := range []*mcp.ClientSession{calm, wild} {
		r, e := focus(s)
		if e != nil || r.Data.Status != "pending" {
			t.Fatal(r, e)
		}
		ids = append(ids, r.Data.RequestID)
	}
	order := func() (got []string) {
		for _, p := range g.Pending() {
			got = append(got, p.ID)
		}
		return got
	}
	waiting := focusWaiting(t, calm)

	before, log := changes.Load(), g.Activity()
	var calls, limited atomic.Int32
	var stop atomic.Bool
	enough := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 { // a call that waits is taken over by the next one, so these never pause
		wg.Go(func() {
			for !stop.Load() {
				r, e := focus(wild)
				switch {
				case e != nil:
					t.Error(e)
					return
				case r.Error.Code == "rate_limited" && r.Error.RetryAfterMs > 0:
					limited.Add(1)
				case r.Error.Code != "" && r.Error.Code != "not_found" && !stop.Load(): // not_found: another of the four ran it
					t.Errorf("%+v", r)
				}
				if calls.Add(1) == 500 {
					close(enough)
				}
			}
		})
	}
	for hammering := true; hammering; {
		select {
		case <-enough:
			hammering = false
		case <-time.After(5 * time.Millisecond):
		}
		if got := order(); !slices.Equal(got, ids) {
			t.Fatal("the cards moved", got, ids)
		}
	}
	if limited.Load() == 0 {
		t.Fatal("never limited")
	}
	if n := changes.Load() - before; n != 0 || !slices.Equal(g.Activity(), log) {
		t.Fatal("the repeats repainted the app", n, "times or wrote to the log", g.Activity())
	}

	g.Respond(ids[0], true)
	if r := next(t, waiting); r.Data.Status != "pending" || !r.Data.Approved || b.focus.Load() != 0 {
		t.Fatalf("%+v, %d runs", r, b.focus.Load())
	}
	if r, e := focus(calm); e != nil || r.Data.SessionID == "" || b.focus.Load() != 1 {
		t.Fatal(r, e, b.focus.Load())
	}
	g.Respond(ids[1], true)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for hammering := true; hammering; {
		select {
		case <-done:
			hammering = false
		case <-time.After(5 * time.Millisecond):
		}
		if b.focus.Load() >= 2 {
			stop.Store(true)
			for _, p := range g.Pending() { // the client went on asking: nobody has to wait for that
				g.Respond(p.ID, false)
			}
		}
	}
	if n := b.focus.Load(); n != 2 {
		t.Fatal(n, "runs of two approved requests")
	}
}

func TestStoppingIsNotHeldUpByWaitingCalls(t *testing.T) {
	for name, stop := range map[string]func(*Endpoint) error{
		"close":  func(e *Endpoint) error { return e.Close() },
		"rotate": func(e *Endpoint) error { return e.Rotate(testToken('b')) },
	} {
		t.Run(name, func(t *testing.T) {
			e, _, b, url, token := start(t)
			s := connect(t, url, token, "c")
			if r, e := focus(s); e != nil || r.Data.Status != "pending" {
				t.Fatal(r, e)
			}
			waiting := focusWaiting(t, s)
			stopped := make(chan reply, 1)
			go func() { stop(e); stopped <- reply{} }()
			next(t, stopped)
			next(t, waiting)
			if b.focus.Load() != 0 {
				t.Fatal("ran")
			}
		})
	}
}
