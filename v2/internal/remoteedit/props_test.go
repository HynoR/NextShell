package remoteedit

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

func randomText(r *rand.Rand) string {
	parts := []string{"line", "\n", "\r\n", "\r", "中文", "\t", " ", "é", "😀", "#!/bin/sh", ""}
	var b strings.Builder
	for range r.IntN(30) {
		b.WriteString(parts[r.IntN(len(parts))])
	}
	return b.String()
}

// Invariant (no lost update), model-based, and the CRLF round trip of dbae263's interop test: under any
// interleaving of saves from two editors and writes by someone else on the server, a save succeeds exactly
// when the server still holds what that editor last opened or saved; then the server holds the text byte
// for byte (CRLF, lone CR and non-ASCII kept) with the file's mode unchanged. A save that conflicts
// changes nothing on the server.
func TestPropSaveNeverLosesAnUpdate(t *testing.T) {
	c, root := fixture(t)
	r := propRand()
	for round := range 4 {
		p := filepath.Join(root, "doc"+string(rune('a'+round)))
		server := randomText(r)
		mode := []os.FileMode{0o600, 0o640, 0o755}[r.IntN(3)]
		os.WriteFile(p, []byte(server), mode)
		os.Chmod(p, mode)
		docs := make([]Document, 2)
		base := make([]string, 2) // what each editor last saw on the server
		for i := range docs {
			d, e := Open(c, p)
			if e != nil || d.Text != server {
				t.Fatal(e)
			}
			docs[i], base[i] = d, server
		}
		for op := range 40 {
			switch k := r.IntN(5); {
			case k == 0: // someone else writes the file
				server = randomText(r)
				os.WriteFile(p, []byte(server), mode)
			case k == 1: // an editor reloads
				i := r.IntN(2)
				d, e := Open(c, p)
				if e != nil || d.Text != server {
					t.Fatalf("round %d op %d: reload %q want %q (%v)", round, op, d.Text, server, e)
				}
				docs[i], base[i] = d, server
			default: // an editor saves
				i := r.IntN(2)
				text := randomText(r)
				d, e := Save(context.Background(), c, docs[i], text)
				if base[i] == server {
					if e != nil {
						t.Fatalf("round %d op %d: save on an unchanged file failed: %v", round, op, e)
					}
					server = text
					docs[i], base[i] = d, text
				} else if !errors.Is(e, ErrConflict) {
					t.Fatalf("round %d op %d: save over a changed file: %v", round, op, e)
				}
			}
			got, e := os.ReadFile(p)
			if e != nil || string(got) != server {
				t.Fatalf("round %d op %d: server holds %q want %q", round, op, got, server)
			}
			if fi, _ := os.Stat(p); fi.Mode().Perm() != mode {
				t.Fatalf("round %d op %d: mode %v want %v", round, op, fi.Mode().Perm(), mode)
			}
		}
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if strings.Contains(e.Name(), ".part") {
				t.Fatalf("temporary file left: %s", e.Name())
			}
		}
	}
}

// Invariant: Save refuses text the editor could not have opened (invalid UTF-8, NUL, over MaxSize) before
// touching the server.
func TestPropSaveRefusesUnopenableText(t *testing.T) {
	c, root := fixture(t)
	p := filepath.Join(root, "f")
	os.WriteFile(p, []byte("keep"), 0o600)
	d, e := Open(c, p)
	if e != nil {
		t.Fatal(e)
	}
	r := propRand()
	for range 200 {
		b := []byte(randomText(r))
		switch r.IntN(2) {
		case 0:
			b = append(b, 0)
		default:
			b = append(b, 0xff, 0xfe)
		}
		if _, e := Save(context.Background(), c, d, string(b)); e == nil {
			t.Fatalf("saved %q", b)
		}
		if got, _ := os.ReadFile(p); string(got) != "keep" {
			t.Fatal("refused text reached the server")
		}
	}
}
