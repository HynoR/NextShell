package storage

// A device key backup lets a profile whose key is in the keychain open on another Mac, or after the
// login keychain was reset. It is a small JSON file; whoever has it and a copy of the profile can open
// the saved passwords, so the user is told to keep it apart from the profile.

import (
	"encoding/hex"
	"encoding/json"
	"errors"

	"nextshell.dev/v2/internal/security"
)

const backupFormat = "nextshell-device-key/1"

type keyBackup struct {
	Format  string `json:"format"`
	Profile string `json:"profile,omitempty"`
	Key     string `json:"key"`
}

// DeviceKeyBackup is the backup file of this profile's device key.
func (s *Store) DeviceKeyBackup() ([]byte, error) {
	id, e := s.profileID()
	if e != nil {
		return nil, e
	}
	return json.MarshalIndent(keyBackup{Format: backupFormat, Profile: id, Key: hex.EncodeToString(s.key)}, "", "  ")
}

// RestoreDeviceKey puts the key of a backup back for the profile at path: into keys (the keychain)
// when the profile keeps its key there, otherwise into the database. The backup must open the profile's saved secrets; its
// profile ID may differ (a profile copied before the backup was made), the key is what counts.
func RestoreDeviceKey(path string, keys KeyStore, backup []byte) error {
	var b keyBackup
	if json.Unmarshal(backup, &b) != nil || b.Format != backupFormat {
		return errors.New("这不是 NextShell 的设备密钥备份文件")
	}
	k, e := hex.DecodeString(b.Key)
	if e != nil || len(k) != 32 {
		return errors.New("设备密钥备份已损坏")
	}
	s, e := openDB(path)
	if e != nil {
		return e
	}
	defer s.Close()
	if e = s.keyOpensSecrets(k); e != nil {
		return e
	}
	dbKey, e := s.databaseKey()
	if e != nil {
		return e
	}
	chosen, e := s.keychainChosen()
	if e != nil {
		return e
	}
	if keys == nil || !chosen {
		if dbKey == nil {
			return s.saveDatabaseKey(k)
		}
		return nil
	}
	id, e := s.profileID()
	if e != nil {
		return e
	}
	if e = keys.Save(id, k); e != nil {
		return e
	}
	if back, ok, e := keys.Load(id); e != nil || !ok || string(back) != string(k) {
		return errors.New("钥匙串没有保存设备密钥，请解锁钥匙串后重试")
	}
	return nil
}

// keyOpensSecrets reports whether k is the key of the profile's saved secrets: a wrong key fails on
// the first one already (AES-GCM), so one is enough.
func (s *Store) keyOpensSecrets(k []byte) error {
	rows, e := s.db.Query("SELECT id,envelope FROM secrets")
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var env []byte
		if e = rows.Scan(&id, &env); e != nil {
			return e
		}
		if _, e = security.Unseal(env, k, secretAAD(id)); e != nil {
			return errors.New("这份备份不是此配置文件的设备密钥，无法解密已保存的密码")
		}
		return nil
	}
	return rows.Err()
}

// secretAAD is what a row of the secrets table was sealed for.
func secretAAD(id string) string {
	switch id {
	case syncAccountID:
		return syncAccountAAD
	case "service:mcp":
		return "nextshell-service:mcp"
	}
	return "nextshell-secret:" + id
}
