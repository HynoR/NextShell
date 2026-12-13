// Package finalshell reads FinalShell's connection files: one JSON object (or an array) per file, under
// the conn folder of FinalShell's configuration, subfolders being its folders. Saved passwords are
// decrypted; FinalShell's keys live elsewhere and are not read, so a host that names one is reported as
// such, to be given a key after import.
//
// What FinalShell's authentication_type numbers mean is not documented, and NextShell v1 guessed it
// wrong twice: a host counts as key login only when it names a key (secret_key_id).
package finalshell

import (
	"bytes"
	"crypto/des"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

type javaRandom struct{ seed uint64 }

func newJavaRandom(seed int64) *javaRandom {
	return &javaRandom{(uint64(seed) ^ 25214903917) & ((1 << 48) - 1)}
}
func (r *javaRandom) next(bits uint) uint32 {
	r.seed = (r.seed*25214903917 + 11) & ((1 << 48) - 1)
	return uint32(r.seed >> (48 - bits))
}
func (r *javaRandom) nextInt(bound int32) int32 {
	if bound&(bound-1) == 0 {
		return int32((int64(bound) * int64(r.next(31))) >> 31)
	}
	for {
		bits := int32(r.next(31))
		v := bits % bound
		if int64(bits)-int64(v)+int64(bound-1) >= 0 {
			return v
		}
	}
}
func (r *javaRandom) nextLong() int64 {
	return (int64(int32(r.next(32))) << 32) + int64(int32(r.next(32)))
}
func finalKey(head []byte, signed bool) []byte {
	if len(head) != 8 {
		return nil
	}
	value := func(i int) int64 {
		if signed {
			return int64(int8(head[i]))
		}
		return int64(head[i])
	}
	div := newJavaRandom(value(5)).nextInt(127)
	if div == 0 {
		return nil
	}
	r := newJavaRandom(3680984568597093857 / int64(div))
	for i := int64(0); i < value(0); i++ {
		r.nextLong()
	}
	r2 := newJavaRandom(r.nextLong())
	values := []int64{value(4), r2.nextLong(), value(7), value(3), r2.nextLong(), value(1), r.nextLong(), value(2)}
	b := make([]byte, 64)
	for i, n := range values {
		binary.BigEndian.PutUint64(b[i*8:], uint64(n))
	}
	sum := md5.Sum(b)
	return sum[:8]
}

// Decrypt reads a FinalShell password. FinalShell is Java, so it derives the key from the head's bytes as
// signed values; that key is tried first. The unsigned derivation (v1 read some passwords that way) is only
// the fallback: there is no MAC, so with a head byte >= 0x80 the wrong key now and then gives plausible
// padding and UTF-8, and trying it first imported about 1 in 16,000 short FinalShell passwords wrongly.
func Decrypt(encoded string) (string, error) {
	b, e := base64.StdEncoding.Strict().DecodeString(encoded)
	if e != nil || len(b) <= 8 || (len(b)-8)%8 != 0 {
		return "", errors.New("FinalShell password unavailable: invalid ciphertext")
	}
	for _, signed := range []bool{true, false} {
		key := finalKey(b[:8], signed)
		if key == nil {
			continue
		}
		block, e := des.NewCipher(key)
		if e != nil {
			continue
		}
		plain := make([]byte, len(b)-8)
		for i := range len(plain) / 8 {
			block.Decrypt(plain[i*8:], b[8+i*8:16+i*8])
		}
		pad := int(plain[len(plain)-1])
		if pad < 1 || pad > 8 || pad > len(plain) {
			continue
		}
		ok := true
		for _, v := range plain[len(plain)-pad:] {
			if int(v) != pad {
				ok = false
			}
		}
		plain = plain[:len(plain)-pad]
		if ok && len(plain) == 0 {
			// A whole block of padding is an empty password under this key (a wrong key gives that about
			// once in 2^64); trying the other key would only turn it into a plausible wrong one.
			break
		}
		if ok && utf8.Valid(plain) {
			return string(plain), nil
		}
	}
	return "", errors.New("FinalShell password unavailable: cannot decrypt")
}

// Conn is one FinalShell connection.
type Conn struct {
	Name, Host string
	Port       int
	User       string
	Password   string // decrypted; empty when there is none, or it could not be decrypted
	KeyID      string // FinalShell's id of the key it logs in with; empty for a password login
	Encoding   string // utf-8, gb18030, gbk or big5
	DeleteKey  bool   // Backspace sends DEL (0x7f), not ^H
	Group      []string
}

// HasPassword reports whether the connection comes with its password.
func (c Conn) HasPassword() bool { return c.Password != "" }

type row struct {
	Name, Host string
	Port       int
	User       string `json:"user_name"`
	Auth       *int   `json:"authentication_type"`
	Password   string
	KeyID      string `json:"secret_key_id"`
	Encoding   string `json:"terminal_encoding"`
	Backspace  int    `json:"backspace_key_sequence"`
}

// ErrNotConnection is a JSON file that is not a FinalShell connection (FinalShell keeps its settings
// beside them).
var ErrNotConnection = errors.New("not a FinalShell connection")

// Parse reads one file: a connection object, or an array of them.
func Parse(raw []byte) ([]Conn, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}) // a byte order mark, as Windows editors leave
	var rows []json.RawMessage
	var obj json.RawMessage
	if e := json.Unmarshal(raw, &obj); e != nil {
		return nil, e
	}
	if len(obj) > 0 && obj[0] == '[' {
		if e := json.Unmarshal(raw, &rows); e != nil {
			return nil, e
		}
	} else {
		rows = []json.RawMessage{obj}
	}
	var out []Conn
	for _, r := range rows {
		var v row
		if e := json.Unmarshal(r, &v); e != nil {
			return nil, ErrNotConnection
		}
		if v.Auth == nil {
			return nil, ErrNotConnection
		}
		if strings.TrimSpace(v.User) == "" || strings.TrimSpace(v.Host) == "" {
			return nil, errors.New("invalid FinalShell connection")
		}
		if v.Port == 0 {
			v.Port = 22
		}
		if v.Port < 1 || v.Port > 65535 {
			return nil, errors.New("invalid FinalShell port")
		}
		c := Conn{Name: strings.TrimSpace(v.Name), Host: strings.TrimSpace(v.Host), Port: v.Port, User: strings.TrimSpace(v.User),
			KeyID: strings.TrimSpace(v.KeyID), Encoding: "utf-8", DeleteKey: v.Backspace == 2}
		if c.Name == "" {
			c.Name = fmt.Sprintf("%s:%d", c.Host, c.Port)
		}
		switch enc := strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(v.Encoding)); enc {
		case "gb18030", "gbk", "big5":
			c.Encoding = enc
		}
		if v.Password != "" {
			c.Password, _ = Decrypt(v.Password)
		}
		out = append(out, c)
	}
	return out, nil
}

// File is one file of a FinalShell configuration, at its slash-separated path.
type File struct {
	Path string
	Data []byte
}

// Result is what a set of files holds.
type Result struct {
	Conns    []Conn
	Skipped  int      // files that are not connections: FinalShell's own settings and the like
	Warnings []string // files that look like connections but could not be read
}

// Collect reads the connections among files. Given all of FinalShell's configuration, only its conn
// folder is read; the folders below it (or below the root, without one) become each connection's Group.
func Collect(files []File) Result {
	var res Result
	root := ""
	for _, f := range files {
		p := clean(f.Path)
		if i := connDir(p); i >= 0 {
			if dir := strings.Join(strings.Split(p, "/")[:i+1], "/"); root == "" || len(dir) < len(root) {
				root = dir
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, f := range files {
		p := clean(f.Path)
		if root != "" {
			if !strings.HasPrefix(p, root+"/") {
				res.Skipped++
				continue
			}
			p = strings.TrimPrefix(p, root+"/")
		}
		if !strings.EqualFold(path.Ext(p), ".json") {
			res.Skipped++
			continue
		}
		conns, e := Parse(f.Data)
		if errors.Is(e, ErrNotConnection) {
			res.Skipped++
			continue
		}
		if e != nil {
			res.Warnings = append(res.Warnings, p+": "+e.Error())
			continue
		}
		var group []string
		if dir := path.Dir(p); dir != "." {
			group = strings.Split(dir, "/")
		}
		for i := range conns {
			conns[i].Group = group
		}
		res.Conns = append(res.Conns, conns...)
	}
	return res
}

// clean makes a path slash-separated and relative, without empty, . or .. segments.
func clean(p string) string {
	var out []string
	for _, s := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
		if s = strings.TrimSpace(s); s != "" && s != "." && s != ".." {
			out = append(out, s)
		}
	}
	return strings.Join(out, "/")
}

// connDir is the index of the segment of p that is FinalShell's conn folder, or -1.
func connDir(p string) int {
	segs := strings.Split(p, "/")
	for i, s := range segs[:len(segs)-1] {
		if s == "conn" {
			return i
		}
	}
	return -1
}
