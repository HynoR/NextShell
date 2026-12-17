package storage

// The device key seals every secret of a profile. By default it is kept in the profile's database, as
// NextShell 1.x ended up doing: the saved passwords are not in plain text, but a copy of the database
// opens them. A user who wants more turns on 用系统钥匙串保护 (UseKeychain); the key then lives in
// the system keychain, so a copy of the database alone does not carry it, and a backup of the key is
// what opens the profile on another Mac.
//
// What NextShell 1.x learned the hard way, and what the keychain path keeps to:
//   - Only an answer of "no such item" lets it make or move a key. A keychain that fails to answer
//     (locked, unreachable) never leads to a new key: that would leave every stored secret sealed
//     with a key nobody has.
//   - A copy is removed only after the other copy was written and read back equal.
//   - A keychain key and a database key that differ are not guessed between.
//   - Once the keychain holds the key, nothing that goes wrong afterwards keeps the profile closed.
//   - The default profile never runs the keychain tool at all.

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"

	"github.com/google/uuid"
	"nextshell.dev/v2/internal/security"
)

// KeyStore is where a device key lives outside the database (the system keychain). Load reports
// found=false only when there is certainly no key for account.
type KeyStore interface {
	Load(account string) (key []byte, found bool, err error)
	Save(account string, key []byte) error
	Delete(account string) error
}

const (
	KeyInKeychain = "keychain"
	KeyInDatabase = "database"
)

// keyStoreSetting is the user's choice of where the key lives: KeyInKeychain, or absent for the
// database. It is the only thing that sends a profile's key to the keychain.
const keyStoreSetting = "device_key_store"

// KeyLocation says where this profile's device key is kept.
func (s *Store) KeyLocation() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyIn
}

// KeychainAvailable says the key could be kept in a system keychain here.
func (s *Store) KeychainAvailable() bool { return s.keys != nil }

func (s *Store) keychainChosen() (bool, error) {
	v, _, e := s.setting(keyStoreSetting)
	return v == KeyInKeychain, e
}

func (s *Store) setSetting(key, value string) error {
	_, e := s.db.Exec("INSERT INTO app_settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, value)
	return e
}

func (s *Store) setting(key string) (string, bool, error) {
	var v string
	e := s.db.QueryRow("SELECT value FROM app_settings WHERE key=?", key).Scan(&v)
	if errors.Is(e, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, e == nil, e
}

// profileID names the profile's keychain item; it is not secret.
func (s *Store) profileID() (string, error) {
	if _, e := s.db.Exec("INSERT INTO app_settings(key,value) VALUES('profile_id',?) ON CONFLICT(key) DO NOTHING", uuid.NewString()); e != nil {
		return "", e
	}
	id, _, e := s.setting("profile_id")
	return id, e
}

func (s *Store) hasSecrets() (bool, error) {
	var n int
	e := s.db.QueryRow("SELECT count(*) FROM secrets").Scan(&n)
	return n > 0, e
}

func (s *Store) databaseKey() ([]byte, error) {
	h, ok, e := s.setting("device_key")
	if e != nil || !ok {
		return nil, e
	}
	k, e := hex.DecodeString(h)
	if e != nil || len(k) != 32 {
		return nil, errors.New("invalid stored device key; refusing to replace it")
	}
	return k, nil
}

func (s *Store) saveDatabaseKey(k []byte) error {
	_, e := s.db.Exec("INSERT INTO app_settings(key,value) VALUES('device_key',?)", hex.EncodeToString(k))
	return e
}

// dropDatabaseKey removes the database's copy and overwrites the bytes it took on disk.
func (s *Store) dropDatabaseKey() error {
	s.removeBackups() // they hold it too
	if _, e := s.db.Exec("PRAGMA secure_delete=ON"); e != nil {
		return e
	}
	if _, e := s.db.Exec("DELETE FROM app_settings WHERE key='device_key'"); e != nil {
		return e
	}
	_, e := s.db.Exec("VACUUM")
	return e
}

// ErrNoKeyForSecrets: the profile has saved secrets and neither the database nor the keychain holds
// their key, as when a profile is copied to another Mac or the login keychain was reset. The key can
// come back from a backup (RestoreDeviceKey); a new one is never made over the secrets.
// dropDatabaseKeyLater removes the database's copy once the keychain holds the key. A failure (a
// full disk, a busy database) keeps the profile open: the copy stays, both copies agree, and the next
// start removes it.
func (s *Store) dropDatabaseKeyLater() {
	if e := dropKeyCopy(s); e != nil {
		log.Printf("device key: the database copy stays until the next start: %v", e)
	}
}

var dropKeyCopy = (*Store).dropDatabaseKey // tests make it fail

var ErrNoKeyForSecrets = errors.New("系统钥匙串里没有此配置文件的设备密钥，已保存的密码无法解密。为保留这些密码，NextShell 没有新建密钥")

func (s *Store) resolveKey(keys KeyStore) error {
	s.keys = keys
	dbKey, e := s.databaseKey()
	if e != nil {
		return e
	}
	chosen, e := s.keychainChosen()
	if e != nil {
		return e
	}
	switch {
	case keys == nil:
		return s.resolveInDatabase(dbKey)
	case chosen:
		return s.resolveInKeychain(dbKey, keys)
	}
	return s.resolveDefault(dbKey, keys)
}

// resolveDefault finds the key of a profile that keeps it in the database. 2.0.0-rc3 moved every
// profile's key to the keychain without asking: such a key comes back to the database, once.
func (s *Store) resolveDefault(dbKey []byte, keys KeyStore) error {
	id, known, e := s.setting("profile_id")
	if e != nil {
		return e
	}
	if dbKey != nil || !known {
		return s.resolveInDatabase(dbKey) // no profile ID: its key never went to the keychain
	}
	has, e := s.hasSecrets()
	if e != nil {
		return e
	}
	kcKey, found, e := keys.Load(id)
	switch {
	case e != nil && has:
		return fmt.Errorf("无法从系统钥匙串读取设备密钥（%v）。为保留已保存的密码，NextShell 没有新建密钥。请解锁钥匙串后重试", e)
	case e != nil || !found && !has:
		return s.resolveInDatabase(nil) // no secrets: nothing a new key could lose
	case !found:
		return ErrNoKeyForSecrets
	case len(kcKey) != 32:
		return errors.New("钥匙串里的设备密钥长度无效，NextShell 未使用也未替换它")
	}
	if e = s.saveDatabaseKey(kcKey); e != nil {
		return e
	}
	if back, e := s.databaseKey(); e != nil || !bytes.Equal(back, kcKey) {
		return errors.New("无法把设备密钥写回配置文件")
	}
	s.key, s.keyIn = kcKey, KeyInDatabase
	if e = keys.Delete(id); e != nil {
		log.Printf("device key: the keychain item stays: %v", e)
	}
	return nil
}

// resolveInKeychain finds the key of a profile whose user chose the keychain.
func (s *Store) resolveInKeychain(dbKey []byte, keys KeyStore) error {
	_, known, e := s.setting("profile_id")
	if e != nil {
		return e
	}
	id, e := s.profileID()
	if e != nil {
		return e
	}
	kcKey, found, e := keys.Load(id)
	switch {
	case e != nil && dbKey != nil:
		// The keychain did not answer: keep using the database's key, move it another time.
		s.key, s.keyIn = dbKey, KeyInDatabase
		return nil
	case e != nil && !known:
		// A profile made just now: the keychain cannot hold a key for an ID it never saw, so a key
		// in the database loses nothing. It moves to the keychain on a start when that answers.
		return s.resolveInDatabase(nil)
	case e != nil:
		return fmt.Errorf("无法从系统钥匙串读取设备密钥（%v）。为保留已保存的密码，NextShell 没有新建密钥。请解锁钥匙串后重试", e)
	case found && len(kcKey) != 32:
		return errors.New("钥匙串里的设备密钥长度无效，NextShell 未使用也未替换它")
	case found && dbKey != nil && !bytes.Equal(kcKey, dbKey):
		return errors.New("钥匙串与配置文件里的设备密钥不一致，NextShell 没有选用其中任何一个")
	case found:
		s.key, s.keyIn = kcKey, KeyInKeychain
		if dbKey != nil {
			s.dropDatabaseKeyLater() // a move that stopped before its last step
		}
		return nil
	}
	// Certainly no key in the keychain: move the database's there, or make one.
	k := dbKey
	if k == nil {
		if has, e := s.hasSecrets(); e != nil || has {
			if e == nil {
				e = ErrNoKeyForSecrets
			}
			return e
		}
		if k, e = security.Random(32); e != nil {
			return e
		}
	}
	if e := keys.Save(id, k); e == nil {
		if back, ok, e := keys.Load(id); e == nil && ok && bytes.Equal(back, k) {
			s.key, s.keyIn = k, KeyInKeychain
			if dbKey != nil {
				s.dropDatabaseKeyLater()
			}
			return nil
		}
	}
	// The keychain would not keep it: nothing there to lose, so the database keeps the key.
	if dbKey == nil {
		if e := s.saveDatabaseKey(k); e != nil {
			return e
		}
	}
	s.key, s.keyIn = k, KeyInDatabase
	return nil
}

func (s *Store) resolveInDatabase(k []byte) error {
	if k == nil {
		has, e := s.hasSecrets()
		if e != nil {
			return e
		}
		if has {
			return ErrNoKeyForSecrets
		}
		if k, e = security.Random(32); e != nil {
			return e
		}
		if e = s.saveDatabaseKey(k); e != nil {
			return e
		}
	}
	s.key, s.keyIn = k, KeyInDatabase
	return nil
}

// UseKeychain moves the device key into the system keychain (on) or back into the database (off).
// Each step keeps a copy that opens the profile should it stop halfway; the next start finishes it.
func (s *Store) UseKeychain(on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		return errors.New("本机没有可用的系统钥匙串")
	}
	if (s.keyIn == KeyInKeychain) == on {
		return nil
	}
	id, e := s.profileID()
	if e != nil {
		return e
	}
	if !on {
		// The choice first: a start after it finds the key in the keychain and brings it back.
		if e = s.setSetting(keyStoreSetting, KeyInDatabase); e != nil {
			return e
		}
		if db, e := s.databaseKey(); e != nil {
			return e
		} else if db == nil {
			if e = s.saveDatabaseKey(s.key); e != nil {
				return e
			}
		}
		s.keyIn = KeyInDatabase
		s.removeBackups() // their key is the keychain's, which goes
		if e = s.keys.Delete(id); e != nil {
			log.Printf("device key: the keychain item stays: %v", e)
		}
		return nil
	}
	if e = s.keys.Save(id, s.key); e != nil {
		return e
	}
	if back, ok, e := s.keys.Load(id); e != nil || !ok || !bytes.Equal(back, s.key) {
		return errors.New("钥匙串没有保存设备密钥，请解锁钥匙串后重试")
	}
	if e = s.setSetting(keyStoreSetting, KeyInKeychain); e != nil {
		return e
	}
	s.keyIn = KeyInKeychain
	s.dropDatabaseKeyLater()
	return nil
}
