package agent

import (
	"fmt"
	"slices"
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
