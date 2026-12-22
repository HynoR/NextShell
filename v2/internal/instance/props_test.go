package instance

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Invariant (model-based): under any sequence of launches (Take) and quits (Release) of several processes
// on two profiles, each named several ways, at most one lock per profile is held; a launch is let in
// exactly when no other lock holds its profile, and a launch turned away wakes the holder.
func TestPropOneHolderPerProfile(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	names := [][]string{
		{filepath.Join(dir, "a.db"), filepath.Join(dir, ".", "a.db"), filepath.Join(dir, "x", "..", "a.db")},
		{filepath.Join(dir, "b.db"), filepath.Join(dir, "b.db")},
	}
	type proc struct {
		lock    *Lock
		profile int
		held    bool
		woke    *atomic.Int64
	}
	var procs []*proc
	for i := range 6 {
		p := &proc{profile: i % 2, woke: &atomic.Int64{}}
		w := p.woke
		p.lock = New(names[p.profile][i%len(names[p.profile])], func() { w.Add(1) })
		procs = append(procs, p)
	}
	defer func() {
		for _, p := range procs {
			p.lock.Release()
		}
	}()
	holder := func(profile int) *proc {
		for _, p := range procs {
			if p.profile == profile && p.held {
				return p
			}
		}
		return nil
	}
	r := rand.New(rand.NewPCG(1, 2))
	for op := range 120 {
		p := procs[r.IntN(len(procs))]
		if r.IntN(3) == 0 {
			p.lock.Release()
			if _, e := os.Stat(p.lock.path); p.held && !os.IsNotExist(e) {
				t.Fatalf("op %d: the socket stayed: %v", op, e)
			}
			p.held = false
			continue
		}
		h := holder(p.profile)
		var before int64
		if h != nil {
			before = h.woke.Load()
		}
		got := p.lock.Take()
		want := h == nil || h == p
		if got != want {
			t.Fatalf("op %d: Take = %v, holder %v", op, got, h != nil)
		}
		if got {
			p.held = true
		} else {
			deadline := time.Now().Add(2 * time.Second)
			for h.woke.Load() == before && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if h.woke.Load() == before {
				t.Fatalf("op %d: the holder was not woken", op)
			}
		}
		for prof := range 2 {
			n := 0
			for _, q := range procs {
				if q.profile == prof && q.held {
					n++
				}
			}
			if n > 1 {
				t.Fatalf("op %d: %d holders of profile %d", op, n, prof)
			}
		}
	}
}
