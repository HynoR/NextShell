package commandtemplate

import (
	"math/rand/v2"
	"strings"
	"testing"
)

var tokens = []string{"[#", "]", "a", "B", "_", "9", "#", "[", " ", "中", "-", "$x", "[#x]", "[#y]", "[#a_1]"}

func randomTemplate(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(12) {
		b.WriteString(tokens[r.IntN(len(tokens))])
	}
	return b.String()
}

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// render is the reference: one left-to-right scan, each [#word] replaced by its value (absent: empty), the
// replacement never scanned again.
func render(text string, params map[string]string) (string, []string) {
	var out strings.Builder
	var keys []string
	seen := map[string]bool{}
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], "[#") {
			j := i + 2
			for j < len(text) && isWord(text[j]) {
				j++
			}
			if j > i+2 && j < len(text) && text[j] == ']' {
				k := text[i+2 : j]
				out.WriteString(params[k])
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
				i = j + 1
				continue
			}
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String(), keys
}

// Invariant (v1's commandTemplate.ts contract): Render is a single pass and Keys lists each placeholder
// once, in order of first appearance. A value that itself looks like a placeholder stays literal.
func TestPropRenderIsOneLiteralPass(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		text := randomTemplate(r)
		params := map[string]string{}
		for range r.IntN(4) {
			params[[]string{"x", "y", "a_1", "B"}[r.IntN(4)]] = randomTemplate(r)
		}
		want, keys := render(text, params)
		if got := Render(text, params); got != want {
			t.Fatalf("Render(%q, %v) = %q, want %q", text, params, got, want)
		}
		got := Keys(text)
		if len(got) != len(keys) {
			t.Fatalf("Keys(%q) = %v, want %v", text, got, keys)
		}
		for i := range got {
			if got[i] != keys[i] {
				t.Fatalf("Keys(%q) = %v, want %v", text, got, keys)
			}
		}
		// Mapping every key to its own placeholder changes nothing.
		self := map[string]string{}
		for _, k := range got {
			self[k] = "[#" + k + "]"
		}
		if Render(text, self) != text {
			t.Fatalf("identity render changed %q", text)
		}
	}
}

func FuzzRender(f *testing.F) {
	for _, s := range []string{"", "[#a]", "[#a][#b]", "[#]", "[[#a]]", "echo [#host] [#host]"} {
		f.Add(s, "v")
	}
	f.Fuzz(func(t *testing.T, text, v string) {
		params := map[string]string{}
		for _, k := range Keys(text) {
			params[k] = v
		}
		want, _ := render(text, params)
		if got := Render(text, params); got != want {
			t.Fatalf("%q", text)
		}
	})
}
