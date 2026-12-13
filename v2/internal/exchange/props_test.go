package exchange

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"nextshell.dev/v2/internal/model"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

var wireAuths = []string{"password", "privateKey", "agent", "interactive"}

// propKeys are two keys with distinct names and public halves (deterministic seeds).
func propKeys(t *testing.T) []model.Key {
	t.Helper()
	var keys []model.Key
	for i, name := range []string{"deploy", "ops"} {
		seed := bytes.Repeat([]byte{byte(i + 1)}, ed25519.SeedSize)
		pub, e := ssh.NewPublicKey(ed25519.NewKeyFromSeed(seed).Public())
		if e != nil {
			t.Fatal(e)
		}
		keys = append(keys, model.Key{ID: "k" + fmt.Sprint(i), Name: name, Public: string(ssh.MarshalAuthorizedKey(pub))})
	}
	return keys
}

func randomRef(r *rand.Rand, keys []model.Key) *KeyRef {
	switch r.IntN(4) {
	case 0:
		return nil
	case 1:
		return &KeyRef{Name: keys[r.IntN(len(keys))].Name}
	case 2:
		return keyRef(keys[r.IntN(len(keys))])
	}
	return &KeyRef{Name: "absent", Fingerprint: []string{"", "SHA256:nothere"}[r.IntN(2)]}
}

func randomEntry(r *rand.Rand, keys []model.Key) Entry {
	e := Entry{Name: "host" + fmt.Sprint(r.IntN(100)), Host: "10.0.0." + fmt.Sprint(r.IntN(255)), Port: 1 + r.IntN(65535),
		Username: []string{"", "root", "中文"}[r.IntN(3)], AuthType: wireAuths[r.IntN(4)], GroupPath: "/server", Encoding: "utf-8",
		Backspace: "ascii-backspace", Delete: "vt220-delete", Monitor: r.IntN(2) == 0, KeyRef: randomRef(r, keys)}
	if r.IntN(2) == 0 {
		e.Credential = &CredentialRef{Name: "cred" + fmt.Sprint(r.IntN(5)), Username: []string{"ops", "admin"}[r.IntN(2)], AuthType: wireAuths[r.IntN(4)], KeyRef: randomRef(r, keys)}
	}
	return e
}

func authOf(wire string) string {
	return map[string]string{"password": "password", "privateKey": "key", "agent": "agent", "interactive": "keyboard"}[wire]
}

// Fix 5a9d522 and the rc2 changelog ("hosts refer to credentials by reference"). Properties, over random
// hosts and credentials exported without passwords and imported against random sets of keys:
//   - an entry may omit its user exactly when it names a credential;
//   - a credential the import can create never leaks its user or auth into the host: the host keeps its own;
//   - a credential that cannot be created (its key is not here) gives a host without a user of its own the
//     credential's user and a key login waiting for that key, and that host validates;
//   - with the credential bound (CredentialID set), every imported host validates.
func TestPropCredentialsByReference(t *testing.T) {
	r := propRand()
	all := propKeys(t)
	for range 3000 {
		e := randomEntry(r, all)
		raw, err := Encode([]Entry{e}, nil, time.Unix(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		f, err := Decode(raw, nil)
		if (err == nil) != (e.Username != "" || e.Credential != nil) {
			t.Fatalf("user %q credential %v: decode %v", e.Username, e.Credential, err)
		}
		if err != nil {
			continue
		}
		keys := all[:r.IntN(len(all)+1)]
		got := f.Connections[0]
		c := FromEntry(got, keys)
		ownAuth := authOf(e.AuthType)
		if e.KeyRef != nil {
			ownAuth = "key" // a key reference makes the host a key login, as before credentials
		}
		creatable := true
		if e.Credential != nil {
			_, creatable = FromCredential(*got.Credential, keys)
		}
		switch {
		case e.Credential == nil || creatable || e.Username != "":
			if c.User != e.Username || c.Auth != ownAuth {
				t.Fatalf("entry %+v cred %+v keys %d: host got user %q auth %q, want its own %q %q", e, e.Credential, len(keys), c.User, c.Auth, e.Username, ownAuth)
			}
		default:
			if c.User != e.Credential.Username || c.Auth != "key" || !c.NeedsKeyRebind || c.KeyID != "" || c.Validate() != nil {
				t.Fatalf("missing credential key: %+v (%v)", c, c.Validate())
			}
		}
		if e.Credential != nil && creatable {
			c.CredentialID = "bound"
		}
		if v := c.Validate(); v != nil {
			t.Fatalf("imported host does not validate: %v\nentry %+v cred %+v keys %d\n%+v", v, e, e.Credential, len(keys), c)
		}
	}
}

// Changelog rc2 ("imported private-key hosts stay private-key auth, not keyboard-interactive"). Property:
// an entry exported as privateKey imports as a key login whatever keys are here and whatever its reference
// says; merged into an existing host of any auth, it stays a key login too.
func TestPropPrivateKeyStaysKey(t *testing.T) {
	r := propRand()
	all := propKeys(t)
	for range 3000 {
		e := randomEntry(r, all)
		e.AuthType = "privateKey"
		keys := all[:r.IntN(len(all)+1)]
		c := FromEntry(e, keys)
		if e.Username != "" && c.Auth != "key" {
			t.Fatalf("%+v imported as %q", e, c.Auth)
		}
		if c.Auth == "key" && c.KeyID == "" && !c.NeedsKeyRebind {
			t.Fatalf("key login without a key and without a pending rebind: %+v", c)
		}
		old := model.Connection{ID: "x", Auth: []string{"password", "key", "agent", "keyboard"}[r.IntN(4)], KeyID: []string{"", "k0"}[r.IntN(2)]}
		if m := MergeEntry(old, e, keys); e.Username != "" && m.Auth != "key" {
			t.Fatalf("merge made %q", m.Auth)
		}
	}
}

// Changelog rc2 ("an export holds no plaintext password"). Property: an export made without a password
// holds none of the hosts' or credentials' passwords, says so, and reads back without plain credentials.
func TestPropPlainExportHoldsNoPassword(t *testing.T) {
	r := propRand()
	keys := propKeys(t)
	for i := range 500 {
		var entries []Entry
		var secrets []string
		for j := range 1 + r.IntN(4) {
			e := randomEntry(r, keys)
			e.Username = "u"
			s := fmt.Sprintf("SECRET-%d-%d-中", i, j)
			e.Password = &s
			secrets = append(secrets, s)
			if e.Credential != nil {
				cs := s + "-cred"
				e.Credential.Password = &cs
				secrets = append(secrets, cs)
			}
			entries = append(entries, e)
		}
		raw, err := Encode(entries, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		// Each secret starts with an ASCII marker, so it is found whether the JSON writer escapes 中 or not.
		for _, s := range secrets {
			if marker, _, _ := strings.Cut(s, "中"); bytes.Contains(raw, []byte(marker)) {
				t.Fatalf("export holds %q", s)
			}
		}
		f, err := Decode(raw, nil)
		if err != nil || !f.PasswordsOmitted || f.PlainCredentials {
			t.Fatalf("%v omitted=%v plain=%v", err, f.PasswordsOmitted, f.PlainCredentials)
		}
		// The caller's entries are not changed by exporting them.
		for _, e := range entries {
			if e.Password == nil || e.Credential != nil && e.Credential.Password == nil {
				t.Fatal("Encode cleared the caller's password")
			}
		}
	}
}

// Invariant: an encrypted export reads back, with the right password only, to the same hosts and the same
// passwords. (scrypt makes each round slow: a few rounds only.)
func TestPropEncryptedExportRoundTrip(t *testing.T) {
	r := propRand()
	keys := propKeys(t)
	for i := range 3 {
		var entries []Entry
		for j := range 1 + r.IntN(3) {
			e := randomEntry(r, keys)
			e.Username = "u"
			s := fmt.Sprintf("p%d%d'\"中", i, j)
			e.Password = &s
			entries = append(entries, e)
		}
		pw := fmt.Sprintf("pw-%d", r.IntN(1000))
		raw, err := Encode(entries, &pw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		f, err := Decode(raw, &pw)
		if err != nil || len(f.Connections) != len(entries) || f.PlainCredentials {
			t.Fatal(err)
		}
		for j, e := range entries {
			g := f.Connections[j]
			if g.Name != e.Name || g.Host != e.Host || g.Port != e.Port || g.Password == nil || *g.Password != *e.Password {
				t.Fatalf("%+v -> %+v", e, g)
			}
		}
		wrong := pw + "x"
		if _, err = Decode(raw, &wrong); err == nil {
			t.Fatal("wrong password accepted")
		}
	}
}

// Invariant: a valid host exported and imported against the same keys comes back as the same login: name,
// address, user, auth, key and password.
func TestPropHostRoundTrip(t *testing.T) {
	r := propRand()
	keys := propKeys(t)
	for range 3000 {
		c := model.Connection{Name: "n" + fmt.Sprint(r.IntN(9)), Host: "h", Port: 1 + r.IntN(65535), User: []string{"root", "中文", "a b"}[r.IntN(3)],
			Auth: []string{"password", "key", "agent", "keyboard"}[r.IntN(4)], Secret: []string{"", "s", "中"}[r.IntN(3)],
			Encoding: []string{"", "utf-8", "UTF8", "gbk", "GB18030", "big5"}[r.IntN(6)]}
		var key *model.Key
		if c.Auth == "key" {
			k := keys[r.IntN(len(keys))]
			key, c.KeyID = &k, k.ID
		}
		raw, err := Encode([]Entry{ToEntry(c, "/server/a", key)}, nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		f, err := Decode(raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		back := FromEntry(f.Connections[0], keys)
		wantEnc := strings.ToLower(c.Encoding)
		if wantEnc == "" || wantEnc == "utf8" {
			wantEnc = "utf-8"
		}
		if back.Name != c.Name || back.Host != c.Host || back.Port != c.Port || back.User != c.User || back.Auth != c.Auth || back.KeyID != c.KeyID || back.Encoding != wantEnc {
			t.Fatalf("%+v -> %+v", c, back)
		}
		if back.Validate() != nil {
			t.Fatal(back.Validate())
		}
	}
}

// Invariant: Decode never panics and never accepts an entry that FromEntry turns into a nameless,
// hostless or out-of-range host.
func FuzzDecode(f *testing.F) {
	f.Add(`{"format":"nextshell-connections","version":1,"connections":[{"name":"a","host":"h","port":22,"username":"u","authType":"password"}]}`)
	f.Add(`{"format":"nextshell-connections","version":1,"passwordsOmitted":true,"connections":[{"name":"a","host":"h","port":22,"username":"","authType":"agent","credential":{"name":"c","username":"u","authType":"privateKey","sshKeyRef":{"name":"k"}}}]}`)
	f.Add("b64##AAAA")
	f.Add(`{"format":"nextshell-connections","version":1,"connections":[{"name":"a","host":"h","port":22,"username":"u","authType":"password","password":null}]}`)
	f.Fuzz(func(t *testing.T, raw string) {
		pw := "p"
		file, err := Decode([]byte(raw), &pw)
		if err != nil {
			return
		}
		for _, e := range file.Connections {
			c := FromEntry(e, nil)
			if c.Name == "" || c.Host == "" || c.Port < 1 || c.Port > 65535 {
				t.Fatalf("%+v", c)
			}
		}
	})
}

// Invariant: Segments never yields an empty or blank folder name, whatever the legacy path.
func TestPropSegmentsHaveNoBlankNames(t *testing.T) {
	r := propRand()
	parts := []string{"/", "server", "import", "workspace", " ", "a", "中", "//", " / "}
	for range 20000 {
		var b strings.Builder
		for range r.IntN(8) {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		for _, s := range Segments(b.String()) {
			if strings.TrimSpace(s) == "" || strings.Contains(s, "/") {
				t.Fatalf("Segments(%q) has %q", b.String(), s)
			}
		}
	}
}

// Invariant: an Entry survives JSON: Present records exactly the fields the wire had.
func TestPropEntryPresentMatchesWire(t *testing.T) {
	r := propRand()
	fields := []string{"tags", "notes", "favorite", "terminalEncoding", "backspaceMode", "deleteMode", "monitorSession"}
	for range 2000 {
		m := map[string]any{"name": "a", "host": "h", "port": 22, "username": "u", "authType": "agent"}
		for _, f := range fields {
			if r.IntN(2) == 0 {
				m[f] = map[string]any{"tags": []string{}, "notes": "n", "favorite": true, "monitorSession": false}[f]
				if m[f] == nil {
					m[f] = "x"
				}
			}
		}
		b, _ := json.Marshal(m)
		var e Entry
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatal(err)
		}
		for _, f := range fields {
			_, on := m[f]
			if e.Has(f) != on {
				t.Fatalf("%s: Has=%v present=%v", f, e.Has(f), on)
			}
		}
		if c := FromEntry(e, nil); c.Monitor != (!e.Has("monitorSession") || e.Monitor) {
			t.Fatalf("monitor %v", c.Monitor)
		}
	}
}
