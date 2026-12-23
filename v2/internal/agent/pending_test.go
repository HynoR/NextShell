package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pendingIDs(g *Gateway) (ids []string) {
	for _, p := range g.Pending() {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestPendingListsKeepTheOrderOfTheRequests(t *testing.T) {
	g, _ := clock(&fake{}, nil) // a clock that stands still
	var want []string
	for i := range 20 {
		want = append(want, pendingID(t, call(g, "o", "exec", m{"target": "remote", "command": fmt.Sprint("echo ", i)})))
	}
	for range 5 {
		if got := pendingIDs(g); !slices.Equal(got, want) {
			t.Fatal("Pending", got, want)
		}
		var status []string
		for _, e := range data(t, call(g, "o", "agent_status", m{}))["pending"].([]map[string]any) {
			status = append(status, e["requestId"].(string))
		}
		if !slices.Equal(status, want) {
			t.Fatal("agent_status", status, want)
		}
	}
	g.Respond(want[3], true)
	if got := pendingIDs(g); !slices.Equal(got, slices.Delete(slices.Clone(want), 3, 4)) {
		t.Fatal("the others moved", got)
	}
}

// What a client repeats while the user decides is no news: no log entry, no repaint. What happens to the
// request is.
func TestRepeatsLeaveNoTraceAndDecisionsTellTheApp(t *testing.T) {
	var changes atomic.Int32
	g, advance := clock(&fake{}, func() { changes.Add(1) })
	args := m{"target": "remote", "command": "uptime"}
	id := pendingID(t, call(g, "o", "exec", args))
	told := func(what string, f func()) {
		t.Helper()
		before := changes.Load()
		f()
		if changes.Load() == before {
			t.Fatal(what, "did not tell the app")
		}
	}
	silent := func(what string, f func()) {
		t.Helper()
		before, log := changes.Load(), len(g.Activity())
		f()
		if changes.Load() != before || len(g.Activity()) != log {
			t.Fatal(what, "left a trace", g.Activity())
		}
	}
	silent("a repeat", func() {
		for range 5 {
			call(g, "o", "exec", args)
			call(g, "o", "exec", m{"requestId": id})
		}
	})
	told("a denial", func() { g.Respond(id, false) })
	log := len(g.Activity())
	told("the denied answer", func() { code(t, call(g, "o", "exec", args)) })
	silent("a denied answer again", func() {
		for range 5 {
			if c := code(t, call(g, "o", "exec", args)); c != "denied" {
				t.Fatal(c)
			}
			code(t, call(g, "o", "exec", m{"requestId": id}))
		}
	})
	if n := len(g.Activity()) - log; n != 1 {
		t.Fatal("denied recorded", n, "times")
	}
	advance(3 * time.Minute)
	g.Pending()
	call(g, "o", "exec", args)
	advance(3 * time.Minute)
	told("an expiry", func() { g.Pending() })
	silent("nothing left to expire", func() { g.Pending() })
	id = pendingID(t, call(g, "o", "exec", args))
	told("a withdrawal", func() { call(g, "o", "request_cancel", m{"requestId": id}) })
	call(g, "o", "exec", args)
	told("a halt", func() { g.Halt(true) })
}

// holding is a gateway whose repeated calls wait until something wakes them, never for the time.
func holding(changed func()) (*Gateway, *fake, func(time.Duration)) {
	f := &fake{}
	g, advance := clock(f, changed)
	g.repeatWait = time.Hour
	return g, f, advance
}

// repeat makes a call in the background and returns once n calls wait.
func repeat(t *testing.T, g *Gateway, ctx context.Context, n int, args any) <-chan Result {
	t.Helper()
	raw, _ := json.Marshal(args)
	done := make(chan Result, 1)
	go func() { done <- g.Call(ctx, "o", "test client", "exec", raw) }()
	waitersAre(t, g, n)
	return done
}
func waitersAre(t *testing.T, g *Gateway, n int) {
	t.Helper()
	for range 5000 {
		g.mu.Lock()
		got := g.waiters
		g.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("never saw", n, "calls waiting")
}
func answer(t *testing.T, done <-chan Result) Result {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting call was not woken")
		return Result{}
	}
}

func TestRepeatedCallWaitsForTheDecisionAndNeverRunsTheCommand(t *testing.T) {
	g, f, advance := holding(nil)
	args := m{"target": "remote", "command": "uptime"}
	id := pendingID(t, call(g, "o", "exec", args)) // the first call answers at once
	advance(pendingFor - time.Second)              // the approval comes at the last moment
	done := repeat(t, g, context.Background(), 1, args)
	log := len(g.Activity())
	g.Respond(id, true)
	d := data(t, answer(t, done))
	if d["status"] != "pending" || d["approved"] != true || d["requestId"] != id || !strings.Contains(d["message"].(string), "call again") {
		t.Fatal(d)
	}
	if len(f.calls) != 0 || len(g.Activity()) != log {
		t.Fatal("the waiting call ran the command or logged", f.calls, g.Activity())
	}
	waitersAre(t, g, 0)
	advance(approvedFor - time.Second) // past the request's own two minutes
	if r := call(g, "o", "exec", args); !r.OK || len(f.calls) != 1 {
		t.Fatal(r, f.calls)
	}
	// Spent: the same call is a new request.
	if next := pendingID(t, call(g, "o", "exec", args)); next == id || len(f.calls) != 1 {
		t.Fatal("ran twice", f.calls)
	}
}

func TestWhatEndsTheWaitOfARepeatedCall(t *testing.T) {
	for _, tc := range []struct {
		name, code, says string // no code: the usual pending answer
		end              func(g *Gateway, id string, advance func(time.Duration), cancel func())
	}{
		{"denied", "denied", "", func(g *Gateway, id string, _ func(time.Duration), _ func()) { g.Respond(id, false) }},
		{"expired", "not_found", "expired", func(g *Gateway, _ string, advance func(time.Duration), _ func()) { advance(pendingFor); g.Pending() }},
		{"withdrawn", "not_found", "withdrawn", func(g *Gateway, id string, _ func(time.Duration), _ func()) {
			call(g, "o", "request_cancel", m{"requestId": id})
		}},
		{"halted", "forbidden", "", func(g *Gateway, _ string, _ func(time.Duration), _ func()) { g.Halt(true) }},
		{"halted and resumed", "forbidden", "", func(g *Gateway, _ string, _ func(time.Duration), _ func()) { g.Halt(true); g.Halt(false) }},
		{"client cancelled", "", "", func(_ *Gateway, _ string, _ func(time.Duration), cancel func()) { cancel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, f, advance := holding(nil)
			args := m{"target": "remote", "command": "uptime"}
			id := pendingID(t, call(g, "o", "exec", args))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := repeat(t, g, ctx, 1, m{"requestId": id})
			tc.end(g, id, advance, cancel)
			r := answer(t, done)
			if tc.code == "" {
				if pendingID(t, r) != id || r.Data.(map[string]any)["approved"] != nil {
					t.Fatal(r)
				}
			} else if code(t, r) != tc.code || !strings.Contains(r.Error.Message, tc.says) {
				t.Fatal(r.Error)
			}
			waitersAre(t, g, 0)
			if len(f.calls) != 0 {
				t.Fatal("ran", f.calls)
			}
		})
	}
}

func TestOneWaitingCallPerRequestAndAFewInAll(t *testing.T) {
	g, _, _ := holding(nil)
	var ids []string
	for i := range maxWaiters + 1 {
		ids = append(ids, pendingID(t, call(g, "o", "exec", m{"target": "remote", "command": fmt.Sprint("echo ", i)})))
	}
	older := repeat(t, g, context.Background(), 1, m{"requestId": ids[0]})
	raw, _ := json.Marshal(m{"requestId": ids[0]})
	newer := make(chan Result, 1)
	go func() { newer <- g.Call(context.Background(), "o", "c", "exec", raw) }()
	if d := data(t, answer(t, older)); d["status"] != "pending" || d["approved"] != nil {
		t.Fatal("taken over", d)
	}
	waitersAre(t, g, 1)
	for i := 1; i < maxWaiters; i++ {
		repeat(t, g, context.Background(), i+1, m{"requestId": ids[i]})
	}
	if id := pendingID(t, call(g, "o", "exec", m{"requestId": ids[maxWaiters]})); id != ids[maxWaiters] { // answers at once
		t.Fatal(id)
	}
	waitersAre(t, g, maxWaiters)
	g.Respond(ids[0], true)
	if d := data(t, answer(t, newer)); d["approved"] != true {
		t.Fatal(d)
	}
	g.Halt(true)
	waitersAre(t, g, 0)
}

func TestRateLimitPerClient(t *testing.T) {
	var changes atomic.Int32
	f := &fake{}
	g, advance := clock(f, func() { changes.Add(1) })
	args := m{"target": "remote", "command": "uptime"}
	id := pendingID(t, call(g, "o", "exec", args))
	for i := 1; i < callBurst; i++ {
		if d := data(t, call(g, "o", "exec", args)); d["requestId"] != id {
			t.Fatal(i, d)
		}
	}
	before, log := changes.Load(), len(g.Activity())
	limited := func(tool string, raw string) {
		t.Helper()
		r := g.Call(context.Background(), "o", "c", tool, json.RawMessage(raw))
		if c := code(t, r); c != "rate_limited" || r.Error.RetryAfterMs != 100 {
			t.Fatal(tool, r.Error)
		}
	}
	for range 100 {
		limited("exec", `{"target":"remote","command":"another"}`)
		limited("request_cancel", `{"requestId":"`+id+`"}`)
		limited("agent_status", `{}`)
		limited("nonsense", `{`)
	}
	if len(f.calls) != 0 || changes.Load() != before || len(g.Activity()) != log || !slices.Equal(pendingIDs(g), []string{id}) {
		t.Fatal("a limited call left a trace")
	}
	g.Halt(true)
	limited("session_list", `{}`) // before the halted check too
	g.Halt(false)
	if r := call(g, "other", "session_list", m{}); !r.OK {
		t.Fatal("another client is limited too", r.Error)
	}
	advance(100 * time.Millisecond)
	if r := call(g, "o", "session_list", m{}); !r.OK {
		t.Fatal("not refilled after retryAfterMs", r.Error)
	}
	limited("session_list", `{}`)
	raw, _ := json.Marshal(fail("denied"))
	if strings.Contains(string(raw), "retryAfterMs") {
		t.Fatal(string(raw))
	}
	// Clients that left are forgotten.
	for i := range 50 {
		call(g, fmt.Sprint("gone", i), "session_list", m{})
	}
	advance(callsRefilled)
	call(g, "o", "session_list", m{})
	if len(g.buckets) != 1 {
		t.Fatal(len(g.buckets), "buckets kept")
	}
}
