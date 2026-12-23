package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pressly/goose/v3"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
	"slices"
	"time"
)

// Goose owns ordering, version records and transaction boundaries. JSON backfill
// remains a Go migration because resource payloads are application-specific.
func (s *Store) schema() (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectSQLite3, s.db, nil, goose.WithDisableGlobalRegistry(true), goose.WithGoMigrations(
		goose.NewGoMigration(1, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS app_settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);CREATE TABLE IF NOT EXISTS resources(kind TEXT NOT NULL,id TEXT NOT NULL,data BLOB NOT NULL,PRIMARY KEY(kind,id));CREATE TABLE IF NOT EXISTS secrets(id TEXT PRIMARY KEY,envelope BLOB NOT NULL);`)
			return e
		}}, nil),
		goose.NewGoMigration(2, &goose.GoFunc{RunTx: s.schemaV3}, nil),
		goose.NewGoMigration(3, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS sync_recovery(id TEXT PRIMARY KEY,workspace TEXT NOT NULL,envelope BLOB NOT NULL);`)
			return e
		}}, nil),
		goose.NewGoMigration(4, &goose.GoFunc{RunTx: schemaSyncV1}, nil),
		goose.NewGoMigration(5, &goose.GoFunc{RunTx: retireSnapshotSync}, nil),
		goose.NewGoMigration(6, &goose.GoFunc{RunTx: schemaSyncSent}, nil),
	))
}

// ErrNewerProfile is the refusal of a profile that a later NextShell has changed: goose itself runs on one,
// and this version would write it by its own older rules.
var ErrNewerProfile = errors.New("这个配置由更新版本的 NextShell 创建")

// notNewer fails with ErrNewerProfile when db has a migration after the last of schema. It only reads.
func notNewer(db *sql.DB, schema *goose.Provider) error {
	var n int
	if e := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", goose.DefaultTablename).Scan(&n); e != nil || n == 0 {
		return e // n is 0 in a new profile, and in one from before goose
	}
	sources := schema.ListSources() // by version
	if e := db.QueryRow("SELECT count(*) FROM "+goose.DefaultTablename+" WHERE version_id>?", sources[len(sources)-1].Version).Scan(&n); e != nil {
		return e
	}
	if n > 0 {
		return ErrNewerProfile
	}
	return nil
}
func (s *Store) schemaV3(_ context.Context, tx *sql.Tx) error {
	columns, e := queryAll(tx, func(r *sql.Rows) (name string, e error) {
		var cid, notnull, pk int
		var typ string
		var def any
		e = r.Scan(&cid, &name, &typ, &notnull, &def, &pk)
		return name, e
	}, "PRAGMA table_info(resources)")
	if e != nil {
		return e
	}
	for _, col := range []struct{ name, typ string }{{"scope", "TEXT NOT NULL DEFAULT 'local'"}, {"created_at", "TEXT NOT NULL DEFAULT ''"}, {"updated_at", "TEXT NOT NULL DEFAULT ''"}, {"deleted_at", "TEXT NOT NULL DEFAULT ''"}, {"revision", "INTEGER NOT NULL DEFAULT 0"}} {
		if !slices.Contains(columns, col.name) {
			if _, e = tx.Exec("ALTER TABLE resources ADD COLUMN " + col.name + " " + col.typ); e != nil {
				return e
			}
		}
	}
	_, e = tx.Exec(`CREATE INDEX IF NOT EXISTS resources_scope ON resources(scope,kind);
CREATE TABLE IF NOT EXISTS profile_state(singleton INTEGER PRIMARY KEY CHECK(singleton=1),generation INTEGER NOT NULL); INSERT OR IGNORE INTO profile_state VALUES(1,0);
CREATE TABLE IF NOT EXISTS deletions(kind TEXT NOT NULL,id TEXT NOT NULL,scope TEXT NOT NULL,data BLOB NOT NULL,PRIMARY KEY(kind,id));
CREATE TABLE IF NOT EXISTS workspaces(id TEXT PRIMARY KEY,name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS scope_state(scope TEXT PRIMARY KEY,generation INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sync_state(workspace TEXT PRIMARY KEY,head TEXT NOT NULL,baseline INTEGER NOT NULL);
PRAGMA user_version=3;`)
	if e != nil {
		return e
	}
	type row struct {
		kind, id string
		data     []byte
	}
	old, e := queryAll(tx, func(rows *sql.Rows) (r row, e error) {
		e = rows.Scan(&r.kind, &r.id, &r.data)
		return r, e
	}, "SELECT kind,id,data FROM resources WHERE created_at=''")
	if e != nil {
		return e
	}
	now := timestamp()
	for _, r := range old {
		var value map[string]any
		if e = json.Unmarshal(r.data, &value); e != nil {
			return e
		}
		if r.kind == "connection" {
			if _, present := value["keepAliveEnabled"]; !present {
				if interval, ok := value["keepalive"].(float64); ok {
					value["keepAliveEnabled"] = interval > 0
					if interval > 0 {
						value["keepAliveIntervalSec"] = interval
					}
				}
			}
			if _, ok := value["strictHostKeyChecking"]; !ok {
				value["strictHostKeyChecking"] = false
			}
		}
		m := model.Meta{Scope: model.LocalScope, CreatedAt: now, UpdatedAt: now, Revision: 1}
		raw, e := withMeta(value, m)
		if e != nil {
			return e
		}
		if _, e = tx.Exec("UPDATE resources SET data=?,scope=?,created_at=?,updated_at=?,revision=1 WHERE kind=? AND id=?", raw, m.Scope, m.CreatedAt, m.UpdatedAt, r.kind, r.id); e != nil {
			return e
		}
	}
	return nil
}
func timestamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
func withMeta(v map[string]any, m model.Meta) ([]byte, error) {
	v["scope"] = m.Scope
	v["createdAt"] = m.CreatedAt
	v["updatedAt"] = m.UpdatedAt
	v["revision"] = m.Revision
	if m.DeletedAt != "" {
		v["deletedAt"] = m.DeletedAt
	} else {
		delete(v, "deletedAt")
	}
	return json.Marshal(v)
}
func content(v map[string]any) string {
	copy := map[string]any{}
	for k, x := range v {
		if k != "createdAt" && k != "updatedAt" && k != "revision" && k != "deletedAt" {
			copy[k] = x
		}
	}
	b, _ := json.Marshal(copy)
	return string(b)
}
func (s *Store) Generation() (int64, error) {
	var n int64
	e := s.db.QueryRow("SELECT generation FROM profile_state WHERE singleton=1").Scan(&n)
	return n, e
}
func (s *Store) putTx(tx *sql.Tx, kind, id string, value any, secret *string) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return e
	}
	var v map[string]any
	if e = json.Unmarshal(raw, &v); e != nil {
		return e
	}
	var old []byte
	var m model.Meta
	e = tx.QueryRow("SELECT data,scope,created_at,updated_at,deleted_at,revision FROM resources WHERE kind=? AND id=?", kind, id).Scan(&old, &m.Scope, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.Revision)
	exists := e == nil
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	scope, _ := v["scope"].(string)
	if scope == "" {
		scope = m.Scope
	}
	if scope == "" {
		scope = model.LocalScope
	}
	if e = writableTx(tx, scope); e != nil {
		return e
	}
	if exists && scope != m.Scope {
		return errors.New("scope move requires an explicit new copy")
	}
	if scope != model.LocalScope {
		var n int
		if e = tx.QueryRow("SELECT count(*) FROM workspaces WHERE id=?", scope).Scan(&n); e != nil {
			return e
		}
		if n != 1 {
			return errors.New("unknown workspace scope")
		}
	}
	v["scope"] = scope
	if !exists {
		var deleted int
		if e = tx.QueryRow("SELECT count(*) FROM deletions WHERE kind=? AND id=?", kind, id).Scan(&deleted); e != nil {
			return e
		}
		if deleted > 0 {
			return errors.New("deleted ID cannot be reused; create a new UUID")
		}
	}
	for field, target := range syncapi.RefFields {
		if ref, ok := v[field].(string); ok && ref != "" {
			var refScope string
			if e = tx.QueryRow("SELECT scope FROM resources WHERE kind=? AND id=?", target, ref).Scan(&refScope); e != nil {
				return fmt.Errorf("missing %s reference: %w", field, e)
			}
			if refScope != scope {
				return errors.New("cross-scope reference forbidden")
			}
		}
	}
	if exists {
		var before map[string]any
		json.Unmarshal(old, &before)
		sameSecret := secret == nil
		if secret != nil {
			saved, ok, e := s.openSealed(tx.QueryRow(selectSecret, kind+":"+id), "nextshell-secret:"+kind+":"+id)
			if e != nil {
				return e
			}
			sameSecret = ok && string(saved) == *secret
		}
		if content(before) == content(v) && sameSecret {
			return nil
		}
	}
	now := timestamp()
	if exists && now <= m.UpdatedAt {
		if prev, e := time.Parse(time.RFC3339Nano, m.UpdatedAt); e == nil {
			now = prev.Add(time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	if !exists {
		m.CreatedAt = now
	}
	m.Scope = scope
	m.UpdatedAt = now
	m.Revision++
	if deleted, _ := v["deleted"].(bool); deleted {
		if m.DeletedAt == "" {
			m.DeletedAt = now
		}
	} else {
		m.DeletedAt = ""
	}
	raw, e = withMeta(v, m)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO resources(kind,id,data,scope,created_at,updated_at,deleted_at,revision) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data,scope=excluded.scope,created_at=excluded.created_at,updated_at=excluded.updated_at,deleted_at=excluded.deleted_at,revision=excluded.revision`, kind, id, raw, m.Scope, m.CreatedAt, m.UpdatedAt, m.DeletedAt, m.Revision); e != nil {
		return e
	}
	if e = markDirtyTx(tx, kind, id, m.Scope); e != nil {
		return e
	}
	if secret != nil {
		if e = s.writeSecret(tx, kind, id, *secret); e != nil {
			return e
		}
	}
	if _, e = tx.Exec("DELETE FROM deletions WHERE kind=? AND id=?", kind, id); e != nil {
		return e
	}
	return bumpGeneration(tx, m.Scope)
}
func (s *Store) tombstoneTx(tx *sql.Tx, kind, id string) error {
	var m model.Meta
	e := tx.QueryRow("SELECT scope,created_at,updated_at,revision FROM resources WHERE kind=? AND id=?", kind, id).Scan(&m.Scope, &m.CreatedAt, &m.UpdatedAt, &m.Revision)
	if errors.Is(e, sql.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	now := timestamp()
	if now <= m.UpdatedAt {
		prev, e := time.Parse(time.RFC3339Nano, m.UpdatedAt)
		if e != nil {
			return e
		}
		now = prev.Add(time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	m.UpdatedAt = now
	m.DeletedAt = m.UpdatedAt
	m.Revision++
	if e = writableTx(tx, m.Scope); e != nil {
		return e
	}
	b, _ := json.Marshal(m)
	// The sync state goes with it: an edit sent with its reply lost is still recognised (ApplySyncRecord).
	if _, e = tx.Exec(`INSERT INTO deletions(kind,id,scope,data,sync_rev,sync_dirty,sync_sent,sync_sent_secret,sync_sent_rev)
SELECT kind,id,?,?,sync_rev,1,sync_sent,sync_sent_secret,sync_sent_rev FROM resources WHERE kind=? AND id=?
ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data,sync_rev=excluded.sync_rev,sync_dirty=1,sync_sent=excluded.sync_sent,sync_sent_secret=excluded.sync_sent_secret,sync_sent_rev=excluded.sync_sent_rev`, m.Scope, b, kind, id); e != nil {
		return e
	}
	return bumpGeneration(tx, m.Scope)
}

func bumpGeneration(tx *sql.Tx, scope string) error {
	if _, e := tx.Exec("UPDATE profile_state SET generation=generation+1 WHERE singleton=1"); e != nil {
		return e
	}
	_, e := tx.Exec("INSERT INTO scope_state(scope,generation) VALUES(?,1) ON CONFLICT(scope) DO UPDATE SET generation=generation+1", scope)
	return e
}
