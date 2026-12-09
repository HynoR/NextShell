package storage

// The device key seals every secret of a profile. It is kept in the system keychain when there is one,
// so that a copy of the database alone does not carry it; otherwise in the database.
//
// What NextShell 1.x learned the hard way, and what resolveKey keeps to:
//   - Only an answer of "no such item" lets it make or move a key. A keychain that fails to answer
//     (locked, unreachable) never leads to a new key: that would leave every stored secret sealed
//     with a key nobody has.
//   - The database's copy goes only after the keychain's copy was written and read back equal.
//   - A keychain key and a database key that differ are not guessed between.

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"nextshell.dev/v2/internal/security"
)

// KeyStore is where a device key lives outside the database (the system keychain). Load reports
// found=false only when there is certainly no key for account.
type KeyStore interface {
	Load(account string) (key []byte, found bool, err error)
	Save(account string, key []byte) error
}

const (
	KeyInKeychain = "keychain"
	KeyInDatabase = "database"
)

// KeyLocation says where this profile's device key is kept.
func (s *Store) KeyLocation() string { return s.keyIn }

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
	if _, e := s.db.Exec("PRAGMA secure_delete=ON"); e != nil {
		return e
	}
	if _, e := s.db.Exec("DELETE FROM app_settings WHERE key='device_key'"); e != nil {
		return e
	}
	_, e := s.db.Exec("VACUUM")
	return e
}

var errNoKeyForSecrets = errors.New("这个配置的设备密钥不在本机钥匙串里，已保存的密码无法解开；拒绝新建密钥以免覆盖它们")

func (s *Store) resolveKey(keys KeyStore) error {
	dbKey, e := s.databaseKey()
	if e != nil {
		return e
	}
	if keys == nil {
		return s.resolveInDatabase(dbKey)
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
	case e != nil:
		return fmt.Errorf("无法从系统钥匙串读取设备密钥（%v）；为避免已保存的密码失效，没有新建密钥。请解锁钥匙串后重试", e)
	case found && len(kcKey) != 32:
		return errors.New("钥匙串里的设备密钥长度不对；拒绝替换")
	case found && dbKey != nil && !bytes.Equal(kcKey, dbKey):
		return errors.New("钥匙串与数据库里的设备密钥不一致；拒绝猜测")
	case found:
		s.key, s.keyIn = kcKey, KeyInKeychain
		if dbKey != nil {
			return s.dropDatabaseKey() // a move that stopped before its last step
		}
		return nil
	}
	// Certainly no key in the keychain: move the database's there, or make one.
	k := dbKey
	if k == nil {
		if has, e := s.hasSecrets(); e != nil || has {
			if e == nil {
				e = errNoKeyForSecrets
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
				return s.dropDatabaseKey()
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
			return errors.New("device key missing with existing secrets; refusing replacement")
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
