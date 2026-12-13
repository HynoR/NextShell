package tabswitch

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// Property (47cbe59), checked against independent oracles rather than a transcription of the code: in every
// random sequence of frames, Ctrl+Tab presses, releases, Esc, clicks, new and closed tabs,
//   - after every frame Order is a permutation of the live tabs, and with no transaction it starts with the
//     tab the window shows;
//   - a press returns the shown tab or a live tab, and the first press of a transaction over two or more tabs
//     moves off the shown tab;
//   - while Ctrl is held, a frame whose window still shows the origin keeps the transaction and its preview
//     (the window selects nothing before the release); a frame showing any other tab ends it;
//   - the release returns the preview reached and ends the transaction; Esc returns the origin (if open).
func TestPropMRUHeldControlTransaction(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for run := range 400 {
		var m MRU
		var live []string
		current, next := "", 0
		newTab := func() {
			id := "t" + strconv.Itoa(next)
			next++
			live = append(live, id)
			current = id
		}
		for range 1 + rng.IntN(4) {
			newTab()
			m.Sync(live, current)
		}
		for step := range 60 {
			wasActive, wasPreview, origin := m.Active(), m.Preview(), m.Origin
			what := ""
			switch k := rng.IntN(20); {
			case k < 8:
				what = "press"
				got := m.Step(live, current, rng.IntN(3) == 0)
				if got != current && !slices.Contains(live, got) {
					t.Fatalf("run %d step %d: press returned %q, neither shown (%q) nor open %v", run, step, got, current, live)
				}
				if !wasActive && len(live) >= 2 && (got == current || !m.Active()) {
					t.Fatalf("run %d step %d: the first press over %v stayed on %q", run, step, live, got)
				}
			case k < 11:
				what = "release"
				if wasActive {
					got := m.Commit()
					if got != wasPreview || m.Active() {
						t.Fatalf("run %d step %d: release returned %q (active %v), preview was %q", run, step, got, m.Active(), wasPreview)
					}
					if slices.Contains(live, got) { // the window selects it; a tab closed meanwhile cannot be
						current = got
					}
				}
			case k < 12:
				what = "esc"
				if wasActive {
					got := m.Cancel(live)
					if m.Active() || got != "" && got != origin || got == "" && slices.Contains(live, origin) {
						t.Fatalf("run %d step %d: Esc returned %q (active %v), origin %q", run, step, got, m.Active(), origin)
					}
				}
			case k < 14:
				what = "click"
				if len(live) > 0 {
					current = live[rng.IntN(len(live))]
				}
			case k < 16:
				what = "new"
				newTab()
			case k < 18:
				what = "close"
				if len(live) > 0 {
					i := rng.IntN(len(live))
					gone := live[i]
					live = slices.Delete(slices.Clone(live), i, i+1)
					if current == gone {
						current = ""
						if len(live) > 0 {
							current = live[0]
						}
					}
				}
			default:
				what = "frame"
			}
			heldBefore, previewBefore := m.Active(), m.Preview()
			m.Sync(live, current)
			switch {
			case heldBefore && current == m.Origin && (!m.Active() || m.Preview() != previewBefore):
				t.Fatalf("run %d step %d (%s): a frame still on the origin %q ended the transaction (preview %q -> %q)", run, step, what, current, previewBefore, m.Preview())
			case heldBefore && current != m.Origin && m.Active():
				t.Fatalf("run %d step %d (%s): the window shows %q, not the origin %q, yet Ctrl+Tab goes on", run, step, what, current, m.Origin)
			}
			if !m.Active() && current != "" && m.Order[0] != current {
				t.Fatalf("run %d step %d (%s): no transaction but %q is not first in %v", run, step, what, current, m.Order)
			}
			if len(m.Order) != len(live) {
				t.Fatalf("run %d step %d (%s): order %v is not a permutation of %v", run, step, what, m.Order, live)
			}
			for _, x := range live {
				if !slices.Contains(m.Order, x) {
					t.Fatalf("run %d step %d (%s): %q missing from %v", run, step, what, x, m.Order)
				}
			}
		}
	}
}

// Property (47cbe59, the direct form): for n tabs and k presses with the window still on the origin tab,
// release selects snapshot[k mod n] (forward) and the selected tab becomes the most recent.
func TestPropKPressesThenReleaseSelectsTheKthRecent(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 300 {
		n := 2 + rng.IntN(7)
		var m MRU
		var live []string
		for i := range n {
			live = append(live, "t"+strconv.Itoa(i))
		}
		for range 3 * n { // a random history of activations
			m.Sync(live, live[rng.IntN(n)])
		}
		origin := m.Order[0]
		snap := slices.Clone(m.Order)
		k := 1 + rng.IntN(2*n)
		for range k {
			m.Step(live, origin, false)
			m.Sync(live, origin) // the frames between presses: the window has not selected anything
		}
		want := snap[k%n]
		if got := m.Commit(); got != want || m.Order[0] != want {
			t.Fatalf("n=%d k=%d snap=%v: committed %q (order %v), want %q", n, k, snap, got, m.Order, want)
		}
	}
}
