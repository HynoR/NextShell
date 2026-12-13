package finalshell

import (
	"crypto/des"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// encrypt is FinalShell's side of Decrypt: DES-ECB with PKCS#5 padding under the key derived from the
// eight-byte head, which leads the ciphertext. ok is false for heads that give no key.
func encrypt(head []byte, signed bool, plain string) (string, bool) {
	key := finalKey(head, signed)
	if key == nil {
		return "", false
	}
	block, e := des.NewCipher(key)
	if e != nil {
		return "", false
	}
	pad := 8 - len(plain)%8
	b := []byte(plain + strings.Repeat(string(rune(pad)), pad))
	out := append([]byte{}, head...)
	for i := 0; i < len(b); i += 8 {
		c := make([]byte, 8)
		block.Encrypt(c, b[i:i+8])
		out = append(out, c...)
	}
	return base64.StdEncoding.EncodeToString(out), true
}

func randomPassword(r *rand.Rand) string {
	alphabet := []string{"a", "Z", "0", "!", " ", "中", "é", "'", "\"", "\\", "密码"}
	var b strings.Builder
	for range 1 + r.IntN(20) {
		b.WriteString(alphabet[r.IntN(len(alphabet))])
	}
	return b.String()
}

// Invariant: Decrypt inverts FinalShell's encryption for every password and every head whose bytes are
// all below 0x80, where the signed and the unsigned key derivations agree.
func TestPropDecryptInvertsEncryptASCIIHeads(t *testing.T) {
	r := propRand()
	for range 3000 {
		head := make([]byte, 8)
		for i := range head {
			head[i] = byte(r.IntN(0x80))
		}
		p := randomPassword(r)
		enc, ok := encrypt(head, false, p)
		if !ok {
			continue
		}
		if got, e := Decrypt(enc); e != nil || got != p {
			t.Fatalf("head %x: %q -> %q %v", head, p, got, e)
		}
	}
}

// Invariant: a password FinalShell encrypted (Java bytes are signed) decrypts to itself for any head.
// Decrypt used to try the unsigned derivation first and accept it when the padding and UTF-8 looked valid,
// so with a head byte >= 0x80 the wrong key could, rarely, give a plausible wrong password.
func TestPropDecryptInvertsEncryptAnyHead(t *testing.T) {
	// Found by a search with 3,000,000 cases (case 275019 of the seeded stream): under the unsigned key
	// this decrypted as a wrong password with no error.
	known, _ := hex.DecodeString("a7ce5c3b0d9a8b9d")
	if enc, ok := encrypt(known, true, "!"); !ok {
		t.Fatal("no key for the known head")
	} else if got, e := Decrypt(enc); e != nil || got != "!" {
		t.Fatalf("head %x: %q decrypts as %q (%v)", known, "!", got, e)
	}
	r := propRand()
	for i := range 60000 {
		head := make([]byte, 8)
		for j := range head {
			head[j] = byte(r.IntN(256))
		}
		p := randomPassword(r)
		if r.IntN(2) == 0 {
			p = p[:min(len(p), 1+r.IntN(3))] // short passwords are where a wrong key passes most often
			if !utf8.ValidString(p) {
				p = "!"
			}
		}
		enc, ok := encrypt(head, true, p)
		if !ok {
			continue
		}
		// An empty password is unavailable, never a wrong one read under the other key.
		if empty, _ := encrypt(head, true, ""); empty != "" {
			if got, e := Decrypt(empty); e == nil {
				t.Fatalf("signed-key empty password (head %x, case %d) decrypts as %q", head, i, got)
			}
		}
		if got, e := Decrypt(enc); e != nil || got != p {
			t.Fatalf("signed-key password %q (head %x, case %d) decrypts as %q (%v)", p, head, i, got, e)
		}
	}
}

// Invariant: Decrypt never panics and returns valid UTF-8 or an error, whatever it is given.
func FuzzDecrypt(f *testing.F) {
	f.Add("")
	f.Add("AAAAAAAAAAAAAAAAAAAAAA==")
	f.Add(base64.StdEncoding.EncodeToString(make([]byte, 16)))
	f.Fuzz(func(t *testing.T, s string) {
		if p, e := Decrypt(s); e == nil && (p == "" || !utf8.ValidString(p)) {
			t.Fatalf("Decrypt(%q) = %q", s, p)
		}
	})
}

// v1 guessed FinalShell's authentication_type wrong twice. Property: a connection is a key login exactly
// when it names a key (secret_key_id not blank), whatever authentication_type says; port 0 means 22 and a
// missing name is host:port.
func TestPropKeyLoginOnlyWithAKey(t *testing.T) {
	r := propRand()
	for range 5000 {
		row := map[string]any{"host": []string{"h", " h "}[r.IntN(2)], "user_name": "root", "authentication_type": r.IntN(7) - 1}
		key := []string{"", " ", "abc", " k1 "}[r.IntN(4)]
		if r.IntN(4) > 0 {
			row["secret_key_id"] = key
		} else {
			key = ""
		}
		port := []int{0, 22, 2222}[r.IntN(3)]
		row["port"] = port
		if r.IntN(2) == 0 {
			row["name"] = "n"
		}
		raw, _ := json.Marshal(row)
		conns, e := Parse(raw)
		if e != nil || len(conns) != 1 {
			t.Fatal(string(raw), e)
		}
		c := conns[0]
		if (c.KeyID != "") != (strings.TrimSpace(key) != "") {
			t.Fatalf("%s: KeyID %q", raw, c.KeyID)
		}
		if port == 0 {
			port = 22
		}
		if c.Port != port || c.Host != "h" || row["name"] == nil && c.Name != fmt.Sprintf("h:%d", port) {
			t.Fatalf("%s: %+v", raw, c)
		}
	}
}

// Invariant: Collect accounts for every file exactly once (skipped, a warning, or the source of its
// connections, all of them), and every group segment is a real folder name (no "", ".", ".." or
// separators), whatever paths and contents the files have. Each file's hosts carry its index, so the
// connections tell which files they came from.
func TestPropCollectAccountsForEveryFile(t *testing.T) {
	r := propRand()
	segs := []string{"conn", "a", "中", ".", "..", "", " ", "x.json", "config.json", "b\\c"}
	contents := []string{`{"host":"f%d","user_name":"u","authentication_type":0}`, `[{"host":"f%d","user_name":"u","authentication_type":1},{"host":"f%[1]d","user_name":"v","authentication_type":2}]`, `{"theme":"dark"}`, `{"host":"","user_name":"u","authentication_type":0}`, `not json`}
	perFile := []int{1, 2, 0, 0, 0} // connections a file with that content gives when it is read
	for range 3000 {
		var files []File
		want := map[string]int{}
		for i := range r.IntN(8) {
			var p []string
			for range 1 + r.IntN(4) {
				p = append(p, segs[r.IntN(len(segs))])
			}
			name := strings.Join(p, []string{"/", "\\"}[r.IntN(2)])
			if r.IntN(3) > 0 {
				name += ".json"
			}
			k := r.IntN(len(contents))
			data := contents[k]
			if strings.Contains(data, "%") {
				data = fmt.Sprintf(data, i)
			}
			want[fmt.Sprintf("f%d", i)] = perFile[k]
			files = append(files, File{Path: name, Data: []byte(data)})
		}
		n := len(files)
		res := Collect(files)
		from := map[string]int{}
		for _, c := range res.Conns {
			from[c.Host]++
			for _, g := range c.Group {
				if g == "" || g == "." || g == ".." || strings.ContainsAny(g, "/\\") || strings.TrimSpace(g) != g {
					t.Fatalf("group %q in %v", g, c.Group)
				}
			}
		}
		for h, k := range from {
			if k != want[h] {
				t.Fatalf("file %s gave %d connections, want %d", h, k, want[h])
			}
		}
		if res.Skipped+len(res.Warnings)+len(from) != n {
			t.Fatalf("%d files: %d skipped, %d warnings, %d gave connections", n, res.Skipped, len(res.Warnings), len(from))
		}
	}
}

// Invariant: Parse never panics, and a connection it returns has a host, a user and a port in range.
func FuzzParse(f *testing.F) {
	f.Add(`{"host":"h","user_name":"u","authentication_type":0}`)
	f.Add(`[{"host":"h","user_name":"u","authentication_type":1,"port":70000}]`)
	f.Add("\xef\xbb\xbf{}")
	f.Fuzz(func(t *testing.T, raw string) {
		conns, e := Parse([]byte(raw))
		if e != nil {
			return
		}
		for _, c := range conns {
			if c.Host == "" || c.User == "" || c.Port < 1 || c.Port > 65535 || c.Name == "" {
				t.Fatalf("%+v", c)
			}
		}
	})
}
