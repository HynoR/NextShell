package mcpendpoint

// Property tests for the endpoint's state that the agent gateway depends on, and for the discovery file.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"nextshell.dev/v2/internal/agent"
)

// Rotating the token or closing the endpoint (MCP off) is an emergency stop: auto-approve, including
// "Always", is off afterwards and cannot be turned on until the gateway is resumed. Model-based.
func TestPropRotateAndCloseCancelAutoApprove(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		g := agent.New(&backend{}, nil)
		e, err := New(testToken('a'), g)
		if err != nil {
			t.Fatal(err)
		}
		halted, on := false, false
		for step := 0; step < 20; step++ {
			switch r.IntN(5) {
			case 0, 1:
				d := []time.Duration{agent.Always, agent.UntilExit, time.Hour, 0}[r.IntN(4)]
				err := g.SetAutoApprove(d)
				switch {
				case d != 0 && halted:
					if !errors.Is(err, agent.ErrHalted) {
						t.Fatalf("step %d: auto-approve %v accepted while halted: %v", step, d, err)
					}
				case err != nil:
					t.Fatal(err)
				default:
					on = d != 0
				}
			case 2:
				raw := make([]byte, 32)
				for i := range raw {
					raw[i] = byte(r.IntN(256))
				}
				if err := e.Rotate(base64.RawURLEncoding.EncodeToString(raw)); err != nil {
					t.Fatal(err)
				}
				halted, on = true, false
			case 3:
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				halted, on = true, false
			case 4:
				g.Halt(false)
				halted = false
			}
			if g.Halted() != halted || g.AutoApproval().On != on {
				t.Fatalf("step %d: halted=%v auto=%+v, want halted=%v on=%v", step, g.Halted(), g.AutoApproval(), halted, on)
			}
		}
	}
}

// A malformed token never replaces the verifier and never halts the gateway.
func TestPropRotateRejectsMalformedTokensWithoutSideEffects(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	g := agent.New(&backend{}, nil)
	e, err := New(testToken('a'), g)
	if err != nil {
		t.Fatal(err)
	}
	before := e.verifier
	for range 500 {
		n := r.IntN(40)
		if n == 32 {
			n = 31
		}
		raw := make([]byte, n)
		for i := range raw {
			raw[i] = byte(r.IntN(256))
		}
		token := base64.RawURLEncoding.EncodeToString(raw)
		if r.IntN(3) == 0 {
			token = base64.StdEncoding.EncodeToString(make([]byte, 32)) // padded, wrong alphabet
		}
		if e.Rotate(token) == nil {
			t.Fatalf("accepted %q", token)
		}
	}
	if e.verifier != before || g.Halted() {
		t.Fatal("a rejected token changed the endpoint")
	}
}

// adaf288 and the atomic publish: while readers hold the file open, every rewrite succeeds, every read
// sees one complete document that was written, the last write wins, and no temp file is left behind.
// (The Windows sharing-violation retry itself only runs on Windows; elsewhere a rename over an open
// file always succeeds. There a reader opened like os.Open blocks the rename while it holds the file, so
// the readers here pause between reads, as a real bridge or scanner does: three readers re-opening it
// back to back would keep it open nearly all the time and no rename could ever land.)
func TestPropDiscoveryRewritesAreAtomicUnderReaders(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	path := filepath.Join(t.TempDir(), "d", DiscoveryFile)
	written := sync.Map{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	stopReaders := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer stopReaders() // also after a failure: an open reader would keep the temp dir from being removed
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, err := os.Open(path)
				if err != nil {
					continue
				}
				var d Discovery
				err = json.NewDecoder(f).Decode(&d)
				time.Sleep(50 * time.Microsecond) // hold the file open across a rename
				f.Close()
				if runtime.GOOS == "windows" {
					time.Sleep(2 * time.Millisecond)
				}
				if err != nil {
					t.Error("torn read:", err)
					return
				}
				if _, ok := written.Load(d); !ok {
					t.Errorf("read %+v, which was never written", d)
					return
				}
			}
		}()
	}
	var last Discovery
	for i := range 150 {
		d := Discovery{Port: 1 + r.IntN(65535), Token: strconv.Itoa(i) + "-" + strconv.Itoa(r.IntN(1e6))}
		written.Store(d, true)
		if err := WriteDiscovery(path, d.Port, d.Token); err != nil {
			t.Fatal(err)
		}
		last = d
	}
	stopReaders()
	if got := readDiscovery(t, path); got != last {
		t.Fatalf("file holds %+v, last write was %+v", got, last)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatal("temp files left behind:", entries)
	}
}
