package finalshell

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The key derivation and decryption agree with NextShell v1's, on v1's vectors.
func TestDecryptMatchesV1(t *testing.T) {
	b, e := os.ReadFile("../internal/exchange/testdata/v1-vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	var v struct {
		Finals []struct {
			Signed                           bool
			KeyHex, Head, Plaintext, Encoded string
		}
	}
	json.Unmarshal(b, &v)
	if len(v.Finals) == 0 {
		t.Fatal("no vectors")
	}
	for _, f := range v.Finals {
		head, _ := base64.StdEncoding.DecodeString(f.Head)
		if hex.EncodeToString(finalKey(head, f.Signed)) != f.KeyHex {
			t.Fatal("Java Random/DES derivation differs from v1")
		}
		if got, e := Decrypt(f.Encoded); e != nil || got != f.Plaintext {
			t.Fatal(got, e)
		}
	}
}

func TestCollectReadsOnlyTheConnFolder(t *testing.T) {
	b, _ := os.ReadFile("../internal/exchange/testdata/v1-vectors.json")
	var v struct {
		Finals []struct{ Plaintext, Encoded string }
	}
	json.Unmarshal(b, &v)
	pw := v.Finals[0]
	conn := func(name, extra string) []byte {
		return []byte(`{"name":"` + name + `","host":"10.0.0.1","port":2222,"user_name":"root","authentication_type":1` + extra + `}`)
	}
	files := []File{
		{"finalshell/config.json", []byte(`{"theme":"dark"}`)},
		{"finalshell/knownhosts/x.json", conn("not-in-conn", "")},
		{"finalshell/conn/a_connect_config.json", conn("web1", `,"password":"`+pw.Encoded+`"`)},
		{"finalshell/conn/生产/db/b_connect_config.json", conn("db1", `,"secret_key_id":"k1","terminal_encoding":"GBK","backspace_key_sequence":2`)},
		{"finalshell/conn/生产/settings.json", []byte(`{"layout":1}`)},
		{"finalshell/conn/broken_connect_config.json", []byte(`{"authentication_type":1,"host":""}`)},
		{"finalshell/conn/readme.txt", []byte("hi")},
		{`finalshell\conn\win\c_connect_config.json`, append([]byte{0xef, 0xbb, 0xbf}, conn("", "")...)},
	}
	r := Collect(files)
	if len(r.Conns) != 3 || r.Skipped != 4 || len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "broken_connect_config.json") {
		t.Fatalf("%+v", r)
	}
	byName := map[string]Conn{}
	for _, c := range r.Conns {
		byName[c.Name] = c
	}
	if c := byName["web1"]; c.Password != pw.Plaintext || c.KeyID != "" || len(c.Group) != 0 || c.Port != 2222 {
		t.Fatalf("%+v", c)
	}
	if c := byName["db1"]; c.HasPassword() || c.KeyID != "k1" || strings.Join(c.Group, "/") != "生产/db" || c.Encoding != "gbk" || !c.DeleteKey {
		t.Fatalf("%+v", c)
	}
	if c := byName["10.0.0.1:2222"]; strings.Join(c.Group, "/") != "win" {
		t.Fatalf("%+v", c)
	}
	// Just the conn folder's files, without the folder itself: folders below the root.
	r = Collect([]File{{"x/y.json", conn("y", "")}})
	if len(r.Conns) != 1 || strings.Join(r.Conns[0].Group, "/") != "x" {
		t.Fatalf("%+v", r)
	}
}
