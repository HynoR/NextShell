package model

import (
	"encoding/json"
	mathrand "math/rand"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/quick"
)

// propRand is the seeded source every property here draws from: the same inputs on every run.
func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// nameAlphabet mixes the characters a remote directory listing can hold, the dangerous ones included.
var nameAlphabet = []string{"a", "b", "中", ".", "..", "/", "\\", "\x00", "\r", "\n", " ", "'", ";", "$", "~", ":", "-", "é"}

func randomName(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(6) {
		b.WriteString(nameAlphabet[r.IntN(len(nameAlphabet))])
	}
	return b.String()
}

// Fix 44dad0a. Property: a name ValidateDownloadName accepts, joined to any download directory, is one
// path segment directly inside that directory: it cannot climb out, name another directory or an absolute
// path, or carry bytes that end a line or a C string. On Windows it is also no drive, stream or device and
// does not end in what Windows drops (windowsAlters).
func TestPropDownloadNameStaysInsideTheDirectory(t *testing.T) {
	check := func(name string) bool {
		if ValidateDownloadName(name) != nil {
			return true
		}
		dir := filepath.Join(string(filepath.Separator)+"home", "u", "Downloads")
		joined := filepath.Join(dir, name)
		return filepath.Dir(joined) == dir && filepath.Base(joined) == name && filepath.IsLocal(name) &&
			!strings.ContainsAny(name, "/\\\x00\r\n") && !(runtime.GOOS == "windows" && windowsAlters(name))
	}
	r := propRand()
	for range 20000 {
		if name := randomName(r); !check(name) {
			t.Fatalf("accepted %q, which escapes or is not one segment", name)
		}
	}
	if e := quick.Check(check, &quick.Config{MaxCount: 5000, Rand: newQuickRand()}); e != nil {
		t.Fatal(e)
	}
	// The other direction, so a guard that refuses everything does not pass: a non-empty name of ordinary
	// characters (dots included, as in "..a" or "a.."), other than "." and "..", is accepted; on Windows,
	// unless Windows would not keep it as given.
	safe := []string{"a", "中", ".", " ", "-", "'", "$", "~", ":", "é", ";"}
	for range 5000 {
		var b strings.Builder
		for range 1 + r.IntN(6) {
			b.WriteString(safe[r.IntN(len(safe))])
		}
		name := b.String()
		if runtime.GOOS == "windows" && windowsAlters(name) {
			continue
		}
		if name != "." && name != ".." && ValidateDownloadName(name) != nil {
			t.Fatalf("refused the ordinary name %q", name)
		}
	}
}

func FuzzDownloadName(f *testing.F) {
	for _, s := range []string{"", ".", "..", "../x", "a/b", "a\\b", "ok.txt", "中文.txt", "a\x00b", "a\nb"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if ValidateDownloadName(name) == nil {
			dir := filepath.FromSlash("/d")
			joined := filepath.Join(dir, name)
			if filepath.Dir(joined) != dir || filepath.Base(joined) != name {
				t.Fatalf("%q escapes", name)
			}
		}
	})
}

// Invariant: Connection.Validate never panics and is stable across a JSON round trip of the record (the
// store saves records as JSON; a record that validated before saving validates after loading, and the
// other way round). Secret is not serialised, and nothing in Validate looks at it.
func TestPropConnectionValidateSurvivesJSON(t *testing.T) {
	r := propRand()
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	for range 5000 {
		c := Connection{
			Name: pick("", " ", "web", "中"), Host: pick("", "h", "10.0.0.1", "::1"), User: pick("", " ", "root"),
			Port: r.IntN(70000) - 2, Auth: pick("", "password", "key", "agent", "keyboard", "x"),
			KeyID: pick("", "k"), CredentialID: pick("", "c"), NeedsKeyRebind: r.IntN(2) == 0,
			Color: pick("", "#00ff00", "red", "#12345"), Encoding: pick("", "utf-8", "UTF8", "gbk", "latin1"),
			Keepalive: r.IntN(4000) - 10, Monitor: r.IntN(2) == 0, Secret: pick("", "s"),
		}
		if r.IntN(2) == 0 {
			v := r.IntN(4000) - 10
			c.KeepaliveIntervalSec = &v
		}
		if r.IntN(2) == 0 {
			v := r.IntN(2) == 0
			c.KeepaliveEnabled = &v
		}
		b, e := json.Marshal(c)
		if e != nil {
			t.Fatal(e)
		}
		var back Connection
		if e = json.Unmarshal(b, &back); e != nil {
			t.Fatal(e)
		}
		if (c.Validate() == nil) != (back.Validate() == nil) {
			t.Fatalf("validity changed over JSON: %+v -> %+v", c, back)
		}
		back.Secret = c.Secret
		if !reflect.DeepEqual(c, back) {
			t.Fatalf("round trip changed the record:\n%+v\n%+v", c, back)
		}
	}
}

// Invariant: a record written without monitorSession reads as monitored, whatever else it holds; only an
// explicit false turns monitoring off.
func TestPropMonitorDefaultsOn(t *testing.T) {
	check := func(name, host string, port uint16, explicit, value bool) bool {
		m := map[string]any{"name": name, "host": host, "port": int(port)}
		if explicit {
			m["monitorSession"] = value
		}
		b, _ := json.Marshal(m)
		var c Connection
		if json.Unmarshal(b, &c) != nil {
			return false
		}
		return c.Monitor == (!explicit || value)
	}
	if e := quick.Check(check, &quick.Config{MaxCount: 2000, Rand: newQuickRand()}); e != nil {
		t.Fatal(e)
	}
}

// Invariant: a credential's user and auth replace the host's when it connects through it, and a key from
// the credential ends a pending rebind; the host's identity fields stay.
func TestPropWithCredentialReplacesOnlyLogin(t *testing.T) {
	r := propRand()
	for range 2000 {
		c := Connection{ID: "id", Name: "n", Host: "h", Port: 22, User: randomName(r), Auth: "key", NeedsKeyRebind: r.IntN(2) == 0, Secret: "own"}
		cr := Credential{User: randomName(r), Auth: []string{"password", "key", "agent", "keyboard"}[r.IntN(4)], Secret: "shared"}
		if r.IntN(2) == 0 {
			cr.KeyID = "k"
		}
		got := c.WithCredential(cr)
		if got.User != cr.User || got.Auth != cr.Auth || got.KeyID != cr.KeyID || got.Secret != cr.Secret ||
			got.ID != c.ID || got.Name != c.Name || got.Host != c.Host || got.Port != c.Port {
			t.Fatalf("%+v + %+v = %+v", c, cr, got)
		}
		if cr.KeyID != "" && got.NeedsKeyRebind {
			t.Fatal("a credential's key left the rebind pending")
		}
	}
}

// Invariant: Preferences.Validate only accepts a background picture that is a bare file name inside the
// data folder, and DefaultPreferences validates.
func TestPropBackgroundImageIsABareName(t *testing.T) {
	if e := DefaultPreferences().Validate(); e != nil {
		t.Fatal(e)
	}
	r := propRand()
	for range 20000 {
		p := DefaultPreferences()
		p.BackgroundImage = randomName(r)
		if p.Validate() == nil && p.BackgroundImage != "" {
			dir := filepath.FromSlash("/data")
			joined := filepath.Join(dir, p.BackgroundImage)
			if filepath.Dir(joined) != dir || filepath.Base(joined) != p.BackgroundImage || !filepath.IsLocal(p.BackgroundImage) ||
				runtime.GOOS == "windows" && windowsAlters(p.BackgroundImage) {
				t.Fatalf("accepted %q", p.BackgroundImage)
			}
		}
	}
}

// Invariant: QuickConnect never panics, and whatever it returns without error validates.
func TestPropQuickConnectResultValidates(t *testing.T) {
	r := propRand()
	parts := []string{"ssh://", "root", "@", "host", ":", "22", "[", "::1", "]", " ", "中", "65536", "0"}
	for range 20000 {
		var b strings.Builder
		for range r.IntN(7) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		c, e := QuickConnect(b.String())
		if e == nil && c.Validate() != nil {
			t.Fatalf("%q: %+v", b.String(), c)
		}
	}
}

// windowsAlters is whether Windows would not store name as that one entry of a folder: a colon (drive or
// NTFS stream), or a trailing dot or space, which it drops. Device names are left to filepath.IsLocal.
func windowsAlters(name string) bool {
	return strings.ContainsRune(name, ':') || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ")
}

// newQuickRand is the fixed-seed source testing/quick needs (it takes math/rand, not v2).
func newQuickRand() *mathrand.Rand { return mathrand.New(mathrand.NewSource(1)) }
