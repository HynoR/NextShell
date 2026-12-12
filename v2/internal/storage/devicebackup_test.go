package storage

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// 2.0.0-rc3 moved the key to the keychain without asking: it comes back to the database, and the
// keychain item goes. A keychain that does not answer then never leads to a new key.
func TestRC3KeychainKeyComesBack(t *testing.T) {
	path, key := chosenProfile(t)
	keys := newKeys()
	s, _ := openWith(t, path, keys)
	s.Close()
	probe, _ := Open(path) // no keychain: the rc3 profile does not open
	if probe != nil {
		t.Fatal("opened without its key")
	}
	raw, _ := openDB(path)
	raw.db.Exec("DELETE FROM app_settings WHERE key=?", keyStoreSetting) // what rc3 left: no choice made
	raw.Close()

	keys.loadErr = errors.New("locked")
	if _, e := openWith(t, path, keys); e == nil || !strings.Contains(e.Error(), "没有新建密钥") {
		t.Fatalf("got %v", e)
	}
	keys.loadErr = nil
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInDatabase || !bytes.Equal(s.key, key) || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
	if len(keys.items) != 0 {
		t.Fatal("the keychain item stayed")
	}
	s.Close()
	if s, e = Open(path); e != nil || secretOf(t, s) != "hunter2" {
		t.Fatal("the database does not open by itself again", e)
	}
	s.Close()
}

// The profile goes to another Mac (or the keychain is reset): it will not open, and the backup
// brings its secrets back.
func TestDeviceKeyBackupRestoresTheProfile(t *testing.T) {
	path, _ := chosenProfile(t)
	keys := newKeys()
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain {
		t.Fatal(e)
	}
	backup, e := s.DeviceKeyBackup()
	if e != nil {
		t.Fatal(e)
	}
	s.Close()

	elsewhere := newKeys()
	if _, e = openWith(t, path, elsewhere); !errors.Is(e, ErrNoKeyForSecrets) {
		t.Fatalf("got %v", e)
	}
	if e = RestoreDeviceKey(path, elsewhere, []byte(`{"format":"other"}`)); e == nil {
		t.Fatal("a foreign file was taken")
	}
	other, _ := legacyProfile(t)
	o, _ := openWith(t, other, newKeys())
	wrong, _ := o.DeviceKeyBackup()
	o.Close()
	if e = RestoreDeviceKey(path, elsewhere, wrong); e == nil || len(elsewhere.items) != 0 {
		t.Fatal("another profile's key was taken", e)
	}
	if e = RestoreDeviceKey(path, elsewhere, backup); e != nil {
		t.Fatal(e)
	}
	s, e = openWith(t, path, elsewhere)
	if e != nil || s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
}

// Removing the database's copy fails (a full disk, a busy database): the profile still opens from
// the keychain, and the next start removes the copy.
func TestDatabaseCopyThatWillNotGoKeepsTheProfileOpen(t *testing.T) {
	path, _ := chosenProfile(t)
	dropKeyCopy = func(*Store) error { return errors.New("disk full") }
	t.Cleanup(func() { dropKeyCopy = (*Store).dropDatabaseKey })
	keys := newKeys()
	s, e := openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain || secretOf(t, s) != "hunter2" {
		t.Fatal(e)
	}
	if _, ok, _ := s.setting("device_key"); !ok {
		t.Fatal("the copy went")
	}
	s.Close()
	dropKeyCopy = (*Store).dropDatabaseKey
	s, e = openWith(t, path, keys)
	if e != nil || s.KeyLocation() != KeyInKeychain {
		t.Fatal(e)
	}
	if _, ok, _ := s.setting("device_key"); ok {
		t.Fatal("the copy stayed")
	}
}
