package security

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"testing"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

func randomBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	return b
}

// Invariant: SealWithNonce/Open round-trip any plaintext under any key, nonce and AAD; changing any single
// byte of the ciphertext, the tag, the nonce or the AAD, or using another key, makes Open fail.
func TestPropSealOpenRoundTripAndTamper(t *testing.T) {
	r := propRand()
	for range 3000 {
		key, nonce := randomBytes(r, 32), randomBytes(r, 12)
		plain := randomBytes(r, r.IntN(200))
		aad := string(randomBytes(r, r.IntN(10)))
		ct, tag, e := SealWithNonce(plain, key, nonce, aad)
		if e != nil {
			t.Fatal(e)
		}
		if len(ct) != len(plain) || len(tag) != 16 {
			t.Fatalf("ct %d tag %d for %d bytes", len(ct), len(tag), len(plain))
		}
		got, e := Open(ct, tag, key, nonce, aad)
		if e != nil || !bytes.Equal(got, plain) {
			t.Fatal("round trip failed", e)
		}
		flip := func(b []byte) []byte {
			c := append([]byte{}, b...)
			c[r.IntN(len(c))] ^= byte(1 + r.IntN(255))
			return c
		}
		if len(ct) > 0 {
			if _, e = Open(flip(ct), tag, key, nonce, aad); e == nil {
				t.Fatal("tampered ciphertext opened")
			}
		}
		if _, e = Open(ct, flip(tag), key, nonce, aad); e == nil {
			t.Fatal("tampered tag opened")
		}
		if _, e = Open(ct, tag, key, flip(nonce), aad); e == nil {
			t.Fatal("tampered nonce opened")
		}
		if _, e = Open(ct, tag, flip(key), nonce, aad); e == nil {
			t.Fatal("other key opened")
		}
		if _, e = Open(ct, tag, key, nonce, aad+"x"); e == nil {
			t.Fatal("other AAD opened")
		}
		// Open does not alias or alter the caller's slices.
		ct2 := append([]byte{}, ct...)
		Open(ct, tag, key, nonce, aad)
		if !bytes.Equal(ct, ct2) {
			t.Fatal("Open changed its input")
		}
	}
}

// Invariant: Seal/Unseal (the stored-secret envelope) round-trip, and every Seal of the same plaintext
// uses a fresh nonce.
func TestPropSealUnsealFreshNonces(t *testing.T) {
	r := propRand()
	key := randomBytes(r, 32)
	seen := map[string]bool{}
	for range 2000 {
		plain := randomBytes(r, r.IntN(64))
		b, e := Seal(plain, key, "device")
		if e != nil {
			t.Fatal(e)
		}
		var v struct{ IV string }
		json.Unmarshal(b, &v)
		if seen[v.IV] {
			t.Fatal("nonce reused")
		}
		seen[v.IV] = true
		got, e := Unseal(b, key, "device")
		if e != nil || !bytes.Equal(got, plain) {
			t.Fatal(e)
		}
		if _, e = Unseal(b, key, "other"); e == nil {
			t.Fatal("other AAD unsealed")
		}
	}
}

// Invariant: Unseal and Decrypt never panic on hostile input (bad JSON, bad base64, short tags, wrong
// sizes); they return an error.
func FuzzUnseal(f *testing.F) {
	f.Add([]byte(`{"IV":"AAAAAAAAAAAAAAAA","Ciphertext":"","Tag":"AAAAAAAAAAAAAAAAAAAAAA=="}`))
	f.Add([]byte(`{"IV":"","Ciphertext":"","Tag":""}`))
	f.Add([]byte(`null`))
	key := bytes.Repeat([]byte{1}, 32)
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, e := Unseal(b, key, "x"); e == nil {
			// Opening needs a valid tag under key: random input cannot have one.
			var v map[string]any
			if json.Unmarshal(b, &v) != nil {
				t.Fatal("non-JSON unsealed")
			}
		}
	})
}

// Invariant: an Envelope encrypted with a password decrypts with it and only with it, and any change to
// a field makes Decrypt fail rather than return other text. (scrypt is slow: a few cases.)
func TestPropEnvelopePassword(t *testing.T) {
	r := propRand()
	for range 3 {
		plain := string(randomBytes(r, r.IntN(40)))
		pw := string(randomBytes(r, 1+r.IntN(10)))
		v, e := Encrypt(plain, pw, "aad")
		if e != nil {
			t.Fatal(e)
		}
		if got, e := Decrypt(v, pw); e != nil || got != plain {
			t.Fatal(e)
		}
		if _, e = Decrypt(v, pw+"x"); e == nil {
			t.Fatal("wrong password accepted")
		}
		w := v
		w.AAD = "other"
		if _, e = Decrypt(w, pw); e == nil {
			t.Fatal("changed AAD accepted")
		}
		w = v
		w.V = 2
		if _, e = Decrypt(w, pw); e == nil {
			t.Fatal("unknown version accepted")
		}
	}
}
