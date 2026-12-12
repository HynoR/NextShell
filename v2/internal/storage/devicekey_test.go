package storage

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
)

type fakeKeys struct {
	items             map[string][]byte
	calls             int
	loadErr, saveErr  error
	saveDropsSilently bool // a keychain that says yes and keeps nothing
}

func (f *fakeKeys) Load(a string) ([]byte, bool, error) {
	f.calls++
	if f.loadErr != nil {
		return nil, false, f.loadErr
	}
	k, ok := f.items[a]
	return k, ok, nil
}
func (f *fakeKeys) Delete(a string) error {
	delete(f.items, a)
	return nil
}
func (f *fakeKeys) Save(a string, k []byte) error {
	f.calls++
	if f.saveErr != nil {
		return f.saveErr
	}
	if !f.saveDropsSilently {
		f.items[a] = append([]byte(nil), k...)
	}
	return nil
}

// openWith closes the store when the test ends: Windows cannot delete a test's folder with a database open in it.
func openWith(t *testing.T, path string, keys *fakeKeys) (*Store, error) {
	t.Helper()
	s, e := OpenWith(path, keys)
	if e == nil {
		t.Cleanup(func() { s.Close() })
	}
	return s, e
}

func newKeys() *fakeKeys { return &fakeKeys{items: map[string][]byte{}} }

// a profile in the database-key layout every existing profile has, with one secret in it.
func legacyProfile(t *testing.T) (path string, key []byte) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "p.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	pw := "hunter2"
	if e := s.SaveConnection(model.Connection{ID: ID(), Name: "h", Host: "10.0.0.1", Port: 22, User: "u", Auth: "password"}, &pw); e != nil {
		t.Fatal(e)
	}
	key = append([]byte(nil), s.key...)
	s.Close()
	return path, key
}

// chosenProfile is a legacyProfile whose user turned on 用系统钥匙串保护 (the next open with a keychain moves it).
func chosenProfile(t *testing.T) (path string, key []byte) {
	t.Helper()
	path, key = legacyProfile(t)
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.setSetting(keyStoreSetting, KeyInKeychain); e != nil {
		t.Fatal(e)
	}
	s.Close()
	return path, key
}

func secretOf(t *testing.T, s *Store) string {
	t.Helper()
	cs, e := s.Connections()
	if e != nil || len(cs) != 1 {
		t.Fatal(cs, e)
	}
	c, e := s.Connection(cs[0].ID)
	if e != nil {
		t.Fatal(e)
	}
	return c.Secret
}

func TestDeviceKeyMovesToKeychainAndLeavesNoTrace(t *testing.T) {
	path, key := chosenProfile(t)
	keys := newKeys()
	s, e := openWith(t, path, keys)
	if e != nil {
		t.Fatal(e)
	}
	if s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(s.KeyLocation())
	}
	if _, ok, _ := s.setting("device_key"); ok {
		t.Fatal("the database kept its copy")
	}
	s.Close()
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte(hex.EncodeToString(key))) {
		t.Fatal("the key's bytes are still in the database file")
	}
	// Reopened, it reads the keychain's key.
	s, e = openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
	s.Close()
	// The database alone no longer opens its secrets: that is the point.
	if _, e := Open(path); e == nil {
		t.Fatal("a database copy without the keychain made itself a new key over its secrets")
	}
}

// NextShell 1.x made a new key when the keychain failed to answer, and every saved password was lost.
func TestKeychainFailureNeverMakesANewKey(t *testing.T) {
	path, _ := chosenProfile(t)
	keys := newKeys()
	s, _ := openWith(t, path, keys)
	s.Close()
	keys.loadErr = errors.New("locked")
	if _, e := openWith(t, path, keys); e == nil || !strings.Contains(e.Error(), "没有新建密钥") {
		t.Fatalf("got %v", e)
	}
	keys.loadErr = nil
	if s, e := openWith(t, path, keys); e != nil || secretOf(t, s) != "hunter2" {
		t.Fatal("the key did not survive a failed read", e)
	}
}

// Failing to read with the key still in the database: keep using it, and move it another time.
func TestKeychainFailureBeforeMoveKeepsDatabaseKey(t *testing.T) {
	path, key := chosenProfile(t)
	keys := newKeys()
	keys.loadErr = errors.New("locked")
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInDatabase || !bytes.Equal(s.key, key) {
		t.Fatal(e)
	}
	s.Close()
	keys.loadErr = nil
	s, e = openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
}

// A keychain that will not keep the key: the database keeps it, nothing is dropped.
func TestKeychainThatWillNotKeepIt(t *testing.T) {
	for name, keys := range map[string]*fakeKeys{
		"save fails":    {items: map[string][]byte{}, saveErr: errors.New("denied")},
		"save vanishes": {items: map[string][]byte{}, saveDropsSilently: true},
	} {
		t.Run(name, func(t *testing.T) {
			path, key := chosenProfile(t)
			s, e := openWith(t, path, keys)
			if e != nil || s.KeyLocation() != KeyInDatabase || !bytes.Equal(s.key, key) || secretOf(t, s) != "hunter2" {
				t.Fatal(e)
			}
			s.Close()
			// Turning it on in a default profile fails the same way and keeps the key where it was.
			path, _ = legacyProfile(t)
			s, _ = openWith(t, path, keys)
			if e = s.UseKeychain(true); e == nil || s.KeyLocation() != KeyInDatabase {
				t.Fatal("turned on with nothing in the keychain", e)
			}
			if _, ok, _ := s.setting("device_key"); !ok {
				t.Fatal("the key left the database")
			}
		})
	}
}

// The default: a profile keeps its key in the database and never runs the keychain tool.
func TestDefaultProfileLeavesTheKeychainAlone(t *testing.T) {
	keys := newKeys()
	s, e := openWith(t, filepath.Join(t.TempDir(), "new.db"), keys)
	if e != nil || s.KeyLocation() != KeyInDatabase || !s.KeychainAvailable() {
		t.Fatal(e)
	}
	path, _ := legacyProfile(t)
	if s, e = openWith(t, path, keys); e != nil || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
	if keys.calls != 0 || len(keys.items) != 0 {
		t.Fatal("the keychain was used", keys.calls)
	}
}

// 用系统钥匙串保护 on and off, each surviving a restart.
func TestUseKeychainBothWays(t *testing.T) {
	path, key := legacyProfile(t)
	keys := newKeys()
	s, _ := openWith(t, path, keys)
	if e := s.UseKeychain(true); e != nil || s.KeyLocation() != KeyInKeychain {
		t.Fatal(e)
	}
	if _, ok, _ := s.setting("device_key"); ok || len(keys.items) != 1 {
		t.Fatal("the key is not only in the keychain")
	}
	s.Close()
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
	if e = s.UseKeychain(false); e != nil || s.KeyLocation() != KeyInDatabase || len(keys.items) != 0 {
		t.Fatal(e, keys.items)
	}
	s.Close()
	s, e = openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInDatabase || !bytes.Equal(s.key, key) || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
}

// Two profiles, two items.
func TestProfilesHaveTheirOwnItems(t *testing.T) {
	keys := newKeys()
	a, _ := openWith(t, filepath.Join(t.TempDir(), "a.db"), keys)
	b, _ := openWith(t, filepath.Join(t.TempDir(), "b.db"), keys)
	a.UseKeychain(true)
	b.UseKeychain(true)
	if len(keys.items) != 2 || bytes.Equal(a.key, b.key) {
		t.Fatal("profiles share a key")
	}
}

// A move interrupted after the keychain write: the next open finishes it; a disagreement is refused.
func TestBothCopies(t *testing.T) {
	path, key := chosenProfile(t)
	keys := newKeys()
	probe, _ := Open(path)
	id, _ := probe.profileID()
	probe.Close()
	keys.items[id] = append([]byte(nil), key...)
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain {
		t.Fatal(e)
	}
	if _, ok, _ := s.setting("device_key"); ok {
		t.Fatal("the interrupted move was not finished")
	}
	s.Close()

	path, key = chosenProfile(t)
	probe, _ = Open(path)
	id, _ = probe.profileID()
	probe.Close()
	other := bytes.Clone(key)
	other[0] ^= 1
	keys.items[id] = other
	if _, e := openWith(t, path, keys); e == nil {
		t.Fatal("two different keys: one was guessed")
	}
}
