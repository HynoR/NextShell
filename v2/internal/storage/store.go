// Package storage owns the new schema. It never opens or mutates a 1.x database.
package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/security"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type Store struct {
	db    *sql.DB
	path  string // "" for a database in memory
	key   []byte
	keyIn string   // KeyInKeychain or KeyInDatabase
	keys  KeyStore // the system keychain, nil where there is none
	mu    sync.Mutex
	pins  atomic.Uint64 // see HostPinsRevision
}

// Open opens a profile whose device key is kept in the database (tests, and systems with no keychain).
func Open(path string) (*Store, error) { return OpenWith(path, nil) }

// OpenWith opens a profile whose device key lives in keys, moving it there from the database once.
// keys nil keeps it in the database.
func OpenWith(path string, keys KeyStore) (*Store, error) {
	s, e := openDB(path)
	if e != nil {
		return nil, e
	}
	if e = s.resolveKey(keys); e != nil {
		s.db.Close()
		return nil, e
	}
	return s, nil
}

// openDB opens and upgrades a profile's database; its device key is not resolved yet.
func openDB(path string) (*Store, error) {
	if path != ":memory:" {
		if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return nil, e
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if e != nil {
			return nil, e
		}
		f.Close()
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if path != ":memory:" {
		s.path = path
	}
	// Reject an unrelated/legacy SQLite database before any schema writes.
	var appID, tables, version int
	if e = db.QueryRow("PRAGMA application_id").Scan(&appID); e != nil {
		db.Close()
		return nil, e
	}
	if e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); e != nil {
		db.Close()
		return nil, e
	}
	if e = db.QueryRow("PRAGMA user_version").Scan(&version); e != nil {
		db.Close()
		return nil, e
	}
	if appID == 0x4e534832 && version > 3 {
		db.Close()
		return nil, ErrNewerProfile
	}
	if (tables > 0 && appID != 0x4e534832) || (appID != 0 && appID != 0x4e534832) || version > 3 {
		db.Close()
		return nil, errors.New("not a supported NextShell v2 profile; refusing to modify legacy/foreign database")
	}
	schema, e := s.schema()
	if e == nil {
		e = notNewer(db, schema)
	}
	if e != nil {
		db.Close()
		return nil, e
	}
	if path != ":memory:" {
		if e = os.Chmod(path, 0600); e != nil {
			db.Close()
			return nil, e
		}
	}
	_, e = db.Exec(`PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000; PRAGMA application_id=1314080818;`)
	if e != nil {
		db.Close()
		return nil, e
	}
	if _, e = schema.Up(context.Background()); e != nil {
		db.Close()
		return nil, e
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func ID() string              { return uuid.NewString() }
func (s *Store) put(kind, id string, v any, secret *string) error {
	return s.inTx(func(tx *sql.Tx) error { return s.putTx(tx, kind, id, v, secret) })
}

// inTx runs f in one transaction, committed when f succeeds.
func (s *Store) inTx(f func(tx *sql.Tx) error) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = f(tx); e != nil {
		return e
	}
	return tx.Commit()
}

// querier is *sql.DB or *sql.Tx.
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// queryAll runs query and returns every row, read with scan.
func queryAll[T any](q querier, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, e := q.Query(query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func list[T any](s *Store, kind string) ([]T, error) {
	return queryAll(s.db, func(r *sql.Rows) (v T, e error) {
		var b []byte
		if e = r.Scan(&b); e == nil {
			e = json.Unmarshal(b, &v)
		}
		return v, e
	}, "SELECT data FROM resources WHERE kind=? ORDER BY id", kind)
}
func get[T any](s *Store, kind, id string) (T, error) {
	var v T
	var b []byte
	e := s.db.QueryRow("SELECT data FROM resources WHERE kind=? AND id=?", kind, id).Scan(&b)
	if e != nil {
		return v, e
	}
	return v, json.Unmarshal(b, &v)
}

const selectSecret = "SELECT envelope FROM secrets WHERE id=?"

// openSealed opens the secret envelope that row (of selectSecret) holds, sealed for aad; ok is false
// when there is none.
func (s *Store) openSealed(row *sql.Row, aad string) (plain []byte, ok bool, err error) {
	var env []byte
	e := row.Scan(&env)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, false, nil
	}
	if e != nil {
		return nil, false, e
	}
	plain, e = security.Unseal(env, s.key, aad)
	return plain, true, e
}

// readSecret is the secret of record kind:id, nil when it has none.
func (s *Store) readSecret(tx *sql.Tx, kind, id string) (*string, error) {
	p, ok, e := s.openSealed(tx.QueryRow(selectSecret, kind+":"+id), "nextshell-secret:"+kind+":"+id)
	if !ok || e != nil {
		return nil, e
	}
	v := string(p)
	return &v, nil
}

func (s *Store) writeSecret(tx *sql.Tx, kind, id, secret string) error {
	env, e := security.Seal([]byte(secret), s.key, "nextshell-secret:"+kind+":"+id)
	if e != nil {
		return e
	}
	_, e = tx.Exec("INSERT INTO secrets(id,envelope) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET envelope=excluded.envelope", kind+":"+id, env)
	return e
}

func (s *Store) secret(kind, id string) (string, error) {
	p, _, e := s.openSealed(s.db.QueryRow(selectSecret, kind+":"+id), "nextshell-secret:"+kind+":"+id)
	return string(p), e
}

// SavedPasswords are the hosts, proxies and credentials, as "kind:id", that have a password saved. An empty
// one, as a new record without a password has, is none; one that cannot be opened is there all the same.
func (s *Store) SavedPasswords() (map[string]bool, error) {
	type row struct {
		id  string
		env []byte
	}
	rows, e := queryAll(s.db, func(r *sql.Rows) (v row, e error) { return v, r.Scan(&v.id, &v.env) },
		"SELECT id,envelope FROM secrets WHERE id LIKE 'connection:%' OR id LIKE 'proxy:%' OR id LIKE 'credential:%'")
	if e != nil {
		return nil, e
	}
	out := map[string]bool{}
	for _, r := range rows {
		if plain, e := security.Unseal(r.env, s.key, secretAAD(r.id)); e != nil || len(plain) > 0 {
			out[r.id] = true
		}
	}
	return out, nil
}
func (s *Store) Connections() ([]model.Connection, error) {
	return list[model.Connection](s, "connection")
}
func (s *Store) Connection(id string) (model.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connectionUnlocked(id)
}

// connectionUnlocked requires Store.mu; used by atomic compound operations.
func (s *Store) connectionUnlocked(id string) (model.Connection, error) {
	c, e := get[model.Connection](s, "connection", id)
	if e != nil {
		return c, e
	}
	c.Secret, e = s.secret("connection", id)
	return c, e
}
func (s *Store) SaveConnection(c model.Connection, secret *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.checkConnection(c); e != nil {
		return e
	}
	return s.put("connection", c.ID, c, secret)
}

// SaveConnections saves cs in one transaction, all or none; secret is their password, nil to keep each its
// own. An error names the host that stopped it.
func (s *Store) SaveConnections(cs []model.Connection, secret *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range cs { // before the transaction, which holds the database's one connection
		if e := s.checkConnection(c); e != nil {
			return fmt.Errorf("%s：%w", c.Name, e)
		}
	}
	return s.inTx(func(tx *sql.Tx) error {
		for _, c := range cs {
			if e := s.putTx(tx, "connection", c.ID, c, secret); e != nil {
				return fmt.Errorf("%s：%w", c.Name, e)
			}
		}
		return nil
	})
}

// checkConnection says why c cannot be saved, if it cannot. It requires Store.mu.
func (s *Store) checkConnection(c model.Connection) error {
	if c.ID == "" {
		return errors.New("missing id")
	}
	if e := c.Validate(); e != nil {
		return e
	}
	if c.FolderID != "" {
		if _, e := get[model.Folder](s, "folder", c.FolderID); e != nil {
			return fmt.Errorf("folder: %w", e)
		}
	}
	if c.KeyID != "" {
		if _, e := get[model.Key](s, "key", c.KeyID); e != nil {
			return e
		}
	}
	if c.ProxyID != "" {
		if _, e := get[model.Proxy](s, "proxy", c.ProxyID); e != nil {
			return e
		}
	}
	if c.CredentialID != "" {
		if _, e := get[model.Credential](s, "credential", c.CredentialID); e != nil {
			return e
		}
	}
	return nil
}
func (s *Store) Folders() ([]model.Folder, error) { return list[model.Folder](s, "folder") }
func (s *Store) SaveFolder(f model.Folder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	name, err := model.NormalizeFolderName(f.Name)
	if err != nil {
		return err
	}
	f.Name = name
	if f.ID == "" {
		return errors.New("invalid folder")
	}
	folders, e := s.Folders()
	if e != nil {
		return e
	}
	if e := checkFolder(folders, f); e != nil {
		return e
	}
	return s.put("folder", f.ID, f, nil)
}

// checkFolder says why f, saved among folders, would break the tree: a second folder of its name in its
// parent, a folder under itself, or one nested too deep. f need not be among folders yet.
func checkFolder(folders []model.Folder, f model.Folder) error {
	// A save that keeps the folder's name and parent is not refused for what is already there: two
	// devices can create the same name at once, and an older server let a sync build a cycle. Refusing
	// would leave the folder impossible to edit, the very edit (rename, move) that mends it included.
	renamed, moved := true, true
	for _, other := range folders {
		if other.ID == f.ID {
			renamed, moved = other.Name != f.Name, other.ParentID != f.ParentID
		}
	}
	for _, other := range folders {
		if (renamed || moved) && other.ID != f.ID && other.Name == f.Name && other.ParentID == f.ParentID && other.ScopeID() == f.ScopeID() {
			return errors.New("duplicate folder name in the same parent")
		}
	}
	seen := map[string]bool{f.ID: true}
	for p := f.ParentID; p != "" && moved; {
		if seen[p] {
			return errors.New("folder cycle")
		}
		seen[p] = true
		if len(seen) > 31 {
			return errors.New("folder nesting exceeds 30 levels")
		}
		i := slices.IndexFunc(folders, func(o model.Folder) bool { return o.ID == p })
		if i < 0 {
			return errors.New("missing parent folder")
		}
		p = folders[i].ParentID
	}
	// A folder that already has subfolders takes them along when it moves: the deepest of them must
	// stay within the limit too, not only the folder itself. A save that does not move it (a rename)
	// makes nothing deeper and is not refused for a tree that is already too deep (older versions and
	// other devices could build one).
	children := map[string][]string{}
	for _, o := range folders {
		if o.ID != f.ID && o.ParentID != "" {
			children[o.ParentID] = append(children[o.ParentID], o.ID)
		}
	}
	if !moved {
		return nil
	}
	below, level := 0, []string{f.ID}
	for visited := map[string]bool{f.ID: true}; len(level) > 0; below++ {
		var next []string
		for _, id := range level {
			for _, c := range children[id] {
				if !visited[c] {
					visited[c] = true
					next = append(next, c)
				}
			}
		}
		level = next
	}
	if len(seen)-1+below-1 > 30 {
		return errors.New("folder nesting exceeds 30 levels")
	}
	return nil
}
func (s *Store) Keys() ([]model.Key, error) { return list[model.Key](s, "key") }
func (s *Store) Key(id string) (model.Key, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyUnlocked(id)
}

// keyUnlocked requires Store.mu; used by atomic compound operations.
func (s *Store) keyUnlocked(id string) (model.Key, error) {
	k, e := get[model.Key](s, "key", id)
	if e != nil {
		return k, e
	}
	v, e := s.secret("key", id)
	if e != nil {
		return k, e
	}
	var sec struct{ Private, Passphrase string }
	e = json.Unmarshal([]byte(v), &sec)
	k.Private = sec.Private
	k.Passphrase = sec.Passphrase
	return k, e
}
func (s *Store) SaveKey(k model.Key) error {
	keyMetadata(&k)
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.ID == "" || k.Name == "" || k.Private == "" {
		return errors.New("invalid key")
	}
	if e := s.duplicateKey(k); e != nil {
		return e
	}
	b, e := json.Marshal(struct{ Private, Passphrase string }{k.Private, k.Passphrase})
	if e != nil {
		return e
	}
	secret := string(b)
	return s.put("key", k.ID, k, &secret)
}

// duplicateKey refuses a second copy of a private key: the same fingerprint in the same scope.
func (s *Store) duplicateKey(k model.Key) error {
	if k.Fingerprint == "" {
		return nil
	}
	keys, e := s.Keys()
	if e != nil {
		return e
	}
	for _, other := range keys {
		if other.ID != k.ID && other.Fingerprint == k.Fingerprint && other.ScopeID() == k.ScopeID() {
			return &model.KeyExistsError{Key: other}
		}
	}
	return nil
}

func (s *Store) Credentials() ([]model.Credential, error) {
	return list[model.Credential](s, "credential")
}
func (s *Store) Credential(id string) (model.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credentialUnlocked(id)
}

// credentialUnlocked requires Store.mu; used by atomic compound operations.
func (s *Store) credentialUnlocked(id string) (model.Credential, error) {
	c, e := get[model.Credential](s, "credential", id)
	if e != nil {
		return c, e
	}
	c.Secret, e = s.secret("credential", id)
	return c, e
}

// SaveCredential saves cr; a nil secret keeps the saved password (none for a new credential).
func (s *Store) SaveCredential(cr model.Credential, secret *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cr.ID == "" {
		return errors.New("missing id")
	}
	if e := cr.Validate(); e != nil {
		return e
	}
	if cr.Auth != "key" {
		cr.KeyID = ""
	}
	if secret == nil {
		if _, e := get[model.Credential](s, "credential", cr.ID); e != nil {
			empty := ""
			secret = &empty // every credential has a secret row, as cloud sync expects
		}
	}
	return s.put("credential", cr.ID, cr, secret)
}
func (s *Store) Proxies() ([]model.Proxy, error) { return list[model.Proxy](s, "proxy") }
func (s *Store) Proxy(id string) (model.Proxy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proxyUnlocked(id)
}

// proxyUnlocked requires Store.mu; used by atomic compound operations.
func (s *Store) proxyUnlocked(id string) (model.Proxy, error) {
	p, e := get[model.Proxy](s, "proxy", id)
	if e != nil {
		return p, e
	}
	p.Password, e = s.secret("proxy", id)
	return p, e
}
func (s *Store) SaveProxy(p model.Proxy, secret *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.ID == "" {
		return errors.New("missing id")
	}
	if e := p.Validate(); e != nil {
		return e
	}
	return s.put("proxy", p.ID, p, secret)
}
func (s *Store) Delete(kind, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind != "connection" && kind != "folder" && kind != "key" && kind != "proxy" && kind != "command" && kind != "credential" {
		return errors.New("invalid resource kind")
	}
	cs, e := s.Connections()
	if e != nil {
		return e
	}
	var trashed []model.Connection // hosts in the recycle bin do not hold a folder that looks empty
	for _, c := range cs {
		if kind == "folder" && c.FolderID == id && c.Deleted {
			trashed = append(trashed, c)
			continue
		}
		if kind == "folder" && c.FolderID == id || kind == "key" && c.KeyID == id || kind == "proxy" && c.ProxyID == id {
			return errors.New("resource is in use")
		}
	}
	if kind == "key" {
		crs, e := s.Credentials()
		if e != nil {
			return e
		}
		for _, cr := range crs {
			if cr.KeyID == id {
				return errors.New("resource is in use")
			}
		}
	}
	if kind == "folder" {
		fs, e := s.Folders()
		if e != nil {
			return e
		}
		for _, f := range fs {
			if f.ParentID == id {
				return errors.New("folder has children")
			}
		}
	}
	var cr model.Credential
	if kind == "credential" {
		if cr, e = s.credentialUnlocked(id); e != nil {
			return e
		}
	}
	return s.inTx(func(tx *sql.Tx) error {
		if kind == "credential" {
			if e := s.releaseCredentialTx(tx, cr, cs); e != nil {
				return e
			}
		}
		for _, c := range trashed {
			c.FolderID = ""
			if e := s.putTx(tx, "connection", c.ID, c, nil); e != nil {
				return e
			}
		}
		return s.deleteTx(tx, kind, id)
	})
}

// DeleteConnections deletes the hosts ids with their secrets, as Delete does each, in one transaction: all or
// none. Nothing refers to a host, so there is no use of one to check, which is what costs Delete its reads.
func (s *Store) DeleteConnections(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inTx(func(tx *sql.Tx) error {
		for _, id := range ids {
			if e := s.deleteTx(tx, "connection", id); e != nil {
				return e
			}
		}
		return nil
	})
}

// deleteTx removes record kind:id and its secret, leaving the tombstone a space pushes.
func (s *Store) deleteTx(tx *sql.Tx, kind, id string) error {
	if e := s.tombstoneTx(tx, kind, id); e != nil {
		return e
	}
	if _, e := tx.Exec("DELETE FROM resources WHERE kind=? AND id=?", kind, id); e != nil {
		return e
	}
	_, e := tx.Exec("DELETE FROM secrets WHERE id=?", kind+":"+id)
	return e
}

// releaseCredentialTx returns the hosts using credential id to their own authentication. A host
// that never had its own (no user) keeps a copy of the credential's.
func (s *Store) releaseCredentialTx(tx *sql.Tx, cr model.Credential, cs []model.Connection) error {
	for _, c := range cs {
		if c.CredentialID != cr.ID {
			continue
		}
		c.CredentialID = ""
		var secret *string
		if strings.TrimSpace(c.User) == "" {
			c = c.WithCredential(cr)
			secret = &c.Secret
		}
		if e := s.putTx(tx, "connection", c.ID, c, secret); e != nil {
			return e
		}
	}
	return nil
}

// PinHost inserts a first-use pin atomically, or rejects a changed pin.
func (s *Store) PinHost(address, fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, e := s.db.Exec("INSERT INTO app_settings(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING", "host:"+address, fp)
	if e != nil {
		return e
	}
	s.pins.Add(1)
	var got string
	e = s.db.QueryRow("SELECT value FROM app_settings WHERE key=?", "host:"+address).Scan(&got)
	if e != nil {
		return e
	}
	if got != fp {
		return errors.New("host key changed")
	}
	return nil
}

// ReplaceHostPin overwrites a pin after the user confirmed a changed host key.
func (s *Store) ReplaceHostPin(address, fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.pins.Add(1)
	return s.setSetting("host:"+address, fp)
}
func (s *Store) HostPin(address string) (string, error) {
	fp, _, e := s.setting("host:" + address)
	return fp, e
}

// HostPinsRevision changes after every write of a trusted host key, so that a list of them can tell without a
// query whether it is out of date. Read it before HostPins: a write in between then shows as a newer revision.
func (s *Store) HostPinsRevision() uint64 { return s.pins.Load() }

// HostPins lists the trusted host keys, by address.
func (s *Store) HostPins() ([]model.HostKey, error) {
	rows, e := s.db.Query("SELECT key, value FROM app_settings WHERE key LIKE 'host:%' ORDER BY key")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []model.HostKey
	for rows.Next() {
		var k model.HostKey
		if e = rows.Scan(&k.Address, &k.Fingerprint); e != nil {
			return nil, e
		}
		k.Address = strings.TrimPrefix(k.Address, "host:")
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteHostPins forgets the host keys of addresses, all or none: the next connection asks to trust them again.
func (s *Store) DeleteHostPins(addresses ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	del, e := tx.Prepare("DELETE FROM app_settings WHERE key=?")
	if e != nil {
		return e
	}
	defer del.Close()
	for _, address := range addresses {
		if _, e = del.Exec("host:" + address); e != nil {
			return e
		}
	}
	defer s.pins.Add(1)
	return tx.Commit()
}

// UIState is a small value the UI keeps between runs ("" when unset).
func (s *Store) UIState(key string) (string, error) {
	v, _, e := s.setting("ui:" + key)
	return v, e
}
func (s *Store) SaveUIState(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setSetting("ui:"+key, value)
}

// DuplicateConnection copies encrypted credentials via the vault, never via UI plaintext.
func (s *Store) DuplicateConnection(id string) (model.Connection, error) {
	c, e := s.Connection(id)
	if e != nil {
		return c, e
	}
	c.ID = ID()
	c.Name += " 副本"
	c.Deleted = false
	sec := c.Secret
	if e = s.SaveConnection(c, &sec); e != nil {
		return c, e
	}
	c.Secret = ""
	return c, nil
}
func (s *Store) RenameKey(id, name string) error {
	k, e := s.Key(id)
	if e != nil {
		return e
	}
	k.Name = name
	return s.SaveKey(k)
}
func (s *Store) History() ([]string, error) {
	b, ok, e := s.setting("command_history")
	if e != nil {
		return nil, e
	}
	if !ok {
		return []string{}, nil
	}
	var out []string
	e = json.Unmarshal([]byte(b), &out)
	return out, e
}
func (s *Store) SaveHistory(history []string) error {
	if len(history) > 100 {
		history = history[len(history)-100:]
	}
	b, e := json.Marshal(history)
	if e != nil {
		return e
	}
	return s.setSetting("command_history", string(b))
}
