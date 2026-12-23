package storage

// Sync API v1 state (docs/v2/SYNC-PROTOCOL.md): the server account, the spaces it shows this device,
// and per record the server revision and the data last agreed with the server (the merge base).
// A space is a scope: its records carry the space's ID in Meta.Scope, as workspaces' did.

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/security"
	"nextshell.dev/v2/syncapi"
)

// schemaSyncSent keeps what an edit was sent as, and at which revision, until it is acknowledged
// (SyncSending), on records and on their deletions.
func schemaSyncSent(ctx context.Context, tx *sql.Tx) error {
	for _, t := range []string{"resources", "deletions"} {
		for _, col := range []string{"sync_sent BLOB", "sync_sent_secret TEXT NOT NULL DEFAULT ''", "sync_sent_rev INTEGER NOT NULL DEFAULT 0"} {
			if _, e := tx.ExecContext(ctx, "ALTER TABLE "+t+" ADD COLUMN "+col); e != nil {
				return e
			}
		}
	}
	return nil
}

func schemaSyncV1(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		"ALTER TABLE resources ADD COLUMN sync_rev INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE resources ADD COLUMN sync_dirty INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE resources ADD COLUMN sync_base BLOB",
		"ALTER TABLE resources ADD COLUMN sync_base_secret TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE deletions ADD COLUMN sync_rev INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE deletions ADD COLUMN sync_dirty INTEGER NOT NULL DEFAULT 0",
		"CREATE TABLE IF NOT EXISTS sync_spaces(id TEXT PRIMARY KEY,personal INTEGER NOT NULL,writable INTEGER NOT NULL,cursor TEXT NOT NULL DEFAULT '')",
	} {
		if _, e := tx.ExecContext(ctx, stmt); e != nil {
			return e
		}
	}
	return nil
}

// SyncAccount is the server this device signed in to. The device token is kept apart, sealed.
type SyncAccount struct {
	Server    string `json:"server"`
	Pin       string `json:"pin,omitempty"`
	AccountID string `json:"accountId"`
	User      string `json:"user"`
	Role      string `json:"role"`
	DeviceID  string `json:"deviceId"`
}

type syncAccountSealed struct {
	SyncAccount
	Token string `json:"token"`
}

const syncAccountID, syncAccountAAD = "sync:account", "nextshell-sync-account"

// SaveSyncAccount keeps the account and its token, sealed with the device key: nothing in plain text.
func (s *Store) SaveSyncAccount(a SyncAccount, token string) error {
	raw, e := json.Marshal(syncAccountSealed{a, token})
	if e != nil {
		return e
	}
	env, e := security.Seal(raw, s.key, syncAccountAAD)
	if e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, e = s.db.Exec("INSERT INTO secrets(id,envelope) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET envelope=excluded.envelope", syncAccountID, env)
	return e
}

// SyncAccount returns the signed-in account and token; ok is false when there is none.
func (s *Store) SyncAccount() (a SyncAccount, token string, ok bool, err error) {
	plain, ok, e := s.openSealed(s.db.QueryRow(selectSecret, syncAccountID), syncAccountAAD)
	if !ok || e != nil {
		return a, "", false, e
	}
	var v syncAccountSealed
	if e = json.Unmarshal(plain, &v); e != nil {
		return a, "", false, e
	}
	return v.SyncAccount, v.Token, true, nil
}

// SignOutSync forgets the account and every synced space's records and secrets on this device. With keep,
// what the personal space holds first becomes this device's own (see keepSpaceTx), in the same transaction.
// Shared spaces are never kept: they are the team's.
func (s *Store) SignOutSync(keep bool) (kept Moved, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	err = s.inTx(func(tx *sql.Tx) error {
		var e error
		if ids, e = syncSpaceIDsTx(tx); e != nil {
			return e
		}
		for _, id := range ids {
			var personal bool
			if e = tx.QueryRow("SELECT personal FROM sync_spaces WHERE id=?", id).Scan(&personal); e != nil {
				return e
			}
			if keep && personal {
				if kept, e = s.keepSpaceTx(tx, id); e != nil {
					return e
				}
			}
			if _, e = s.dropSpaceTx(tx, id, false); e != nil {
				return e
			}
		}
		_, e = tx.Exec("DELETE FROM secrets WHERE id=?", syncAccountID)
		return e
	})
	if err != nil {
		return Moved{}, failed("退出登录失败，本机上的数据没有改动", err)
	}
	s.dropFromBackups(ids, true)
	return kept, nil
}

// ForgetRevokedSync is SignOutSync for a device revoked on the panel (not for a token the server
// merely does not know): the account, its token and every synced space's records and secrets
// go, so a lost or handed-back computer keeps no shared hosts or passwords. Unpushed edits of the
// personal space are this user's own and stay as local copies ("（未同步副本）"); a shared space's
// do not, since they hold other people's hosts. kept is how many were kept.
func (s *Store) ForgetRevokedSync() (kept int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	err = s.inTx(func(tx *sql.Tx) error {
		spaces, e := queryAll(tx, func(r *sql.Rows) (sp [2]any, e error) {
			var id string
			var personal bool
			e = r.Scan(&id, &personal)
			return [2]any{id, personal}, e
		}, "SELECT id,personal FROM sync_spaces")
		if e != nil {
			return e
		}
		for _, sp := range spaces {
			ids = append(ids, sp[0].(string))
			n, e := s.dropSpaceTx(tx, sp[0].(string), sp[1].(bool))
			if e != nil {
				return e
			}
			kept += n
		}
		_, e = tx.Exec("DELETE FROM secrets WHERE id=?", syncAccountID)
		return e
	})
	if err == nil {
		s.dropFromBackups(ids, true)
	}
	return kept, err
}

// SyncSpace is a space as this device knows it.
type SyncSpace struct {
	ID       string
	Name     string
	Personal bool
	Writable bool
	Cursor   string
}

func (s *Store) SyncSpaces() ([]SyncSpace, error) {
	return queryAll(s.db, func(r *sql.Rows) (sp SyncSpace, e error) {
		e = r.Scan(&sp.ID, &sp.Name, &sp.Personal, &sp.Writable, &sp.Cursor)
		return sp, e
	}, "SELECT s.id,w.name,s.personal,s.writable,s.cursor FROM sync_spaces s JOIN workspaces w ON w.id=s.id ORDER BY s.personal DESC,w.name")
}

func syncSpaceIDsTx(tx *sql.Tx) ([]string, error) {
	return queryAll(tx, func(r *sql.Rows) (id string, e error) {
		e = r.Scan(&id)
		return id, e
	}, "SELECT id FROM sync_spaces")
}

// scanKindID reads a row of (kind, id).
func scanKindID(r *sql.Rows) (k [2]string, e error) {
	e = r.Scan(&k[0], &k[1])
	return k, e
}

// dropSpaceQueries remove all of a space, given its ID.
var dropSpaceQueries = []string{
	"DELETE FROM secrets WHERE id IN (SELECT kind||':'||id FROM resources WHERE scope=?)",
	"DELETE FROM resources WHERE scope=?",
	"DELETE FROM deletions WHERE scope=?",
	"DELETE FROM scope_state WHERE scope=?",
	"DELETE FROM sync_spaces WHERE id=?",
	"DELETE FROM workspaces WHERE id=?",
}

// dropSpaceTx removes a space with its records and secrets. With keep, its records the server never
// got (unpushed edits) first move to this device's own list as copies, so dropping a space never
// loses the user's work; kept is how many.
func (s *Store) dropSpaceTx(tx *sql.Tx, id string, keep bool) (kept int, err error) {
	if keep {
		if kept, err = s.keepDirtyTx(tx, id); err != nil {
			return 0, err
		}
	}
	for _, q := range dropSpaceQueries {
		if _, e := tx.Exec(q, id); e != nil {
			return 0, e
		}
	}
	return kept, bumpGeneration(tx, model.LocalScope)
}

// keepDirtyTx copies the space's records with unpushed changes into the local scope (see
// keepLocalCopyTx) and returns how many.
func (s *Store) keepDirtyTx(tx *sql.Tx, space string) (int, error) {
	dirty, e := queryAll(tx, scanKindID, "SELECT kind,id FROM resources WHERE scope=? AND sync_dirty=1 AND deleted_at=''", space)
	if e != nil {
		return 0, e
	}
	for _, d := range dirty {
		if e = s.keepLocalCopyTx(tx, d[0], d[1]); e != nil {
			return 0, e
		}
	}
	if len(dirty) > 0 {
		if e = bumpGeneration(tx, model.LocalScope); e != nil {
			return 0, e
		}
	}
	return len(dirty), nil
}

// keepLocalCopyTx copies a record, its secret included, into the local scope under a new ID and a
// name marked "（未同步副本）". A new ID, because the original may still come from the server. Its
// references go: they name records of the space, and a local record may not refer across scopes.
func (s *Store) keepLocalCopyTx(tx *sql.Tx, kind, id string) error {
	var raw []byte
	if e := tx.QueryRow("SELECT data FROM resources WHERE kind=? AND id=?", kind, id).Scan(&raw); e != nil {
		return e
	}
	v, e := wireData(raw)
	if e != nil {
		return e
	}
	secret, e := s.readSecret(tx, kind, id)
	if e != nil {
		return e
	}
	for field := range syncapi.RefFields {
		delete(v, field)
	}
	_, e = s.copyRecordTx(tx, kind, v, secret, model.LocalScope, "（未同步副本）", false)
	return e
}

// copyRecordTx saves v, with secret, as a new record of scope: a new ID, revision 1, and the name
// marked with suffix. dirty leaves it to be pushed.
func (s *Store) copyRecordTx(tx *sql.Tx, kind string, v map[string]any, secret *string, scope, suffix string, dirty bool) (string, error) {
	if n, ok := v["name"].(string); ok {
		v["name"] = n + suffix
	}
	now := timestamp()
	return s.insertNewTx(tx, kind, v, secret, model.Meta{Scope: scope, CreatedAt: now, UpdatedAt: now, Revision: 1}, dirty)
}

// insertNewTx saves v, with secret and m, as a new record and returns its new ID.
func (s *Store) insertNewTx(tx *sql.Tx, kind string, v map[string]any, secret *string, m model.Meta, dirty bool) (string, error) {
	id := ID()
	v["id"] = id
	data, e := withMeta(v, m)
	if e != nil {
		return "", e
	}
	if _, e = tx.Exec("INSERT INTO resources(kind,id,data,scope,created_at,updated_at,deleted_at,revision,sync_dirty) VALUES(?,?,?,?,?,?,?,?,?)", kind, id, data, m.Scope, m.CreatedAt, m.UpdatedAt, m.DeletedAt, m.Revision, dirty); e != nil {
		return "", e
	}
	if secret != nil {
		if e = s.writeSecret(tx, kind, id, *secret); e != nil {
			return "", e
		}
	}
	return id, nil
}

// SetSyncSpaces is ApplySyncSpaces without the count.
func (s *Store) SetSyncSpaces(spaces []syncapi.Space) error {
	_, e := s.ApplySyncSpaces(spaces)
	return e
}

// ApplySyncSpaces makes the device's spaces those the server lists. A space no longer listed (deleted,
// or this account was taken off it) goes with all its records and secrets. In a space this account
// may only read, the server's version is the only one: local changes it will never take are undone
// and the space is read again in full. Either way the user's unpushed edits are kept as local copies;
// kept is how many, so the caller can say so.
func (s *Store) ApplySyncSpaces(spaces []syncapi.Space) (kept int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	have, e := syncSpaceIDsTx(tx)
	if e != nil {
		return 0, e
	}
	var dropped []string
	keep := map[string]bool{}
	for _, sp := range spaces {
		if sp.ID == "" || sp.ID == model.LocalScope {
			return 0, errors.New("invalid space id")
		}
		keep[sp.ID] = true
		name := sp.Name
		if name == "" {
			name = sp.ID
		}
		if _, e = tx.Exec("INSERT INTO workspaces(id,name) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name", sp.ID, name); e != nil {
			return 0, e
		}
		if _, e = tx.Exec("INSERT INTO sync_spaces(id,personal,writable) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET personal=excluded.personal,writable=excluded.writable", sp.ID, sp.Personal, sp.Writable); e != nil {
			return 0, e
		}
		if !sp.Writable {
			n, e := s.undoReadOnlyTx(tx, sp.ID)
			if e != nil {
				return 0, e
			}
			kept += n
		}
	}
	for _, id := range have {
		if !keep[id] {
			n, e := s.dropSpaceTx(tx, id, true)
			if e != nil {
				return 0, e
			}
			kept += n
			dropped = append(dropped, id)
		}
	}
	if e = tx.Commit(); e == nil && len(dropped) > 0 {
		s.dropFromBackups(dropped, false)
	}
	return kept, e
}

// undoReadOnlyTx drops the local changes of a read-only space (made while this account could still
// write): edited and new records are kept as local copies and removed from the space, local
// deletions are forgotten, and the cursor is reset so the next pull brings the server's versions back.
func (s *Store) undoReadOnlyTx(tx *sql.Tx, space string) (int, error) {
	var n int
	if e := tx.QueryRow("SELECT (SELECT count(*) FROM resources WHERE scope=? AND sync_dirty=1)+(SELECT count(*) FROM deletions WHERE scope=? AND sync_dirty=1)", space, space).Scan(&n); e != nil || n == 0 {
		return 0, e
	}
	kept, e := s.keepDirtyTx(tx, space)
	if e != nil {
		return 0, e
	}
	for _, q := range []string{
		"DELETE FROM secrets WHERE id IN (SELECT kind||':'||id FROM resources WHERE scope=? AND sync_dirty=1)",
		"DELETE FROM resources WHERE scope=? AND sync_dirty=1",
		"DELETE FROM deletions WHERE scope=? AND sync_dirty=1",
		"UPDATE sync_spaces SET cursor='' WHERE id=?",
	} {
		if _, e = tx.Exec(q, space); e != nil {
			return 0, e
		}
	}
	return kept, bumpGeneration(tx, space)
}

// DropSyncSpace forgets one space (403 not_member), keeping its unpushed edits as local copies.
func (s *Store) DropSyncSpace(id string) (kept int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.inTx(func(tx *sql.Tx) (e error) {
		if kept, e = s.dropSpaceTx(tx, id, true); e != nil {
			kept = 0 // as before: a failed drop reports nothing kept
		}
		return e
	})
	if err == nil {
		s.dropFromBackups([]string{id}, false)
	}
	return kept, err
}

func (s *Store) SetSyncCursor(space, cursor string) error {
	_, e := s.db.Exec("UPDATE sync_spaces SET cursor=? WHERE id=?", cursor, space)
	return e
}

// writableTx refuses a local write into a space this account may only read.
func writableTx(tx *sql.Tx, scope string) error {
	var w bool
	e := tx.QueryRow("SELECT writable FROM sync_spaces WHERE id=?", scope).Scan(&w)
	if errors.Is(e, sql.ErrNoRows) || e == nil && w {
		return nil
	}
	if e != nil {
		return e
	}
	return refusal("此空间只读，只有管理员可以新增、修改或删除记录")
}

func markDirtyTx(tx *sql.Tx, kind, id, scope string) error {
	if scope == model.LocalScope {
		return nil
	}
	_, e := tx.Exec("UPDATE resources SET sync_dirty=1 WHERE kind=? AND id=?", kind, id)
	return e
}

// wireData is a record's data as it travels: the local bookkeeping fields are not the server's.
func wireData(raw []byte) (map[string]any, error) {
	var v map[string]any
	if e := json.Unmarshal(raw, &v); e != nil {
		return nil, e
	}
	for _, k := range []string{"scope", "revision", "updatedAt", "deletedAt"} {
		delete(v, k)
	}
	return v, nil
}

func (s *Store) secretMAC(kind, id string, secret *string) string {
	if secret == nil {
		return "-"
	}
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte("nextshell-sync-base:" + kind + ":" + id + "\x00" + *secret))
	return hex.EncodeToString(m.Sum(nil))
}

// SyncPending is one local change the server has not got: Revision is the local revision it was read
// at, so an acknowledgement does not clear a change made while the push was in flight.
type SyncPending struct {
	syncapi.Change
	Revision int64
}

// kindOrder puts what others refer to first.
var kindOrder = map[string]int{"folder": 0, "key": 1, "proxy": 2, "credential": 3, "connection": 4, "command": 5}

// SyncPendingChanges lists a space's local changes in an order the server accepts: writes with what
// they refer to first (parent folders before children), then deletions, referrers first.
func (s *Store) SyncPendingChanges(space string) ([]SyncPending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	// A deletion of a record the server never had needs nothing from it. sync_rev -1 is a create sent
	// but not acknowledged (SyncSending): the server may have it, so its deletion stays pending.
	if _, e = tx.Exec("UPDATE deletions SET sync_dirty=0 WHERE scope=? AND sync_dirty=1 AND sync_rev=0", space); e != nil {
		return nil, e
	}
	rows, e := tx.Query("SELECT kind,id,data,max(sync_rev,0),revision FROM resources WHERE scope=? AND sync_dirty=1", space)
	if e != nil {
		return nil, e
	}
	var writes []SyncPending
	parents := map[string]string{}
	for rows.Next() {
		var p SyncPending
		var raw []byte
		if e = rows.Scan(&p.Kind, &p.ID, &raw, &p.BaseRevision, &p.Revision); e != nil {
			rows.Close()
			return nil, e
		}
		v, e := wireData(raw)
		if e != nil {
			rows.Close()
			return nil, e
		}
		if p.Kind == "folder" {
			parents[p.ID], _ = v["parentId"].(string)
		}
		if p.Data, e = json.Marshal(v); e != nil {
			rows.Close()
			return nil, e
		}
		writes = append(writes, p)
	}
	rows.Close()
	for i := range writes {
		if syncapi.HasSecret(writes[i].Kind) {
			if writes[i].Secret, e = s.readSecret(tx, writes[i].Kind, writes[i].ID); e != nil {
				return nil, e
			}
		}
	}
	depth := func(id string) int {
		n := 0
		for p := parents[id]; p != "" && n < 64; p = parents[p] {
			n++
		}
		return n
	}
	slices.SortStableFunc(writes, func(a, b SyncPending) int {
		if c := cmp.Compare(kindOrder[a.Kind], kindOrder[b.Kind]); c != 0 || a.Kind != "folder" {
			return c
		}
		return cmp.Compare(depth(a.ID), depth(b.ID))
	})
	// A create the server may have got is at revision 1 there if it is at all: deleting at 1 either
	// works, or conflicts with no record (nothing to do) or with a later edit (which wins).
	dels, e := queryAll(tx, func(r *sql.Rows) (p SyncPending, e error) {
		p.Deleted = true
		e = r.Scan(&p.Kind, &p.ID, &p.BaseRevision)
		return p, e
	}, "SELECT kind,id,CASE WHEN sync_rev<0 THEN 1 ELSE sync_rev END FROM deletions WHERE scope=? AND sync_dirty=1 ORDER BY rowid", space) // in the order made: folders inside others first
	if e != nil {
		return nil, e
	}
	slices.SortStableFunc(dels, func(a, b SyncPending) int { return cmp.Compare(kindOrder[b.Kind], kindOrder[a.Kind]) })
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return append(writes, dels...), nil
}

// SyncSending marks the new records among pending as sent (sync_rev -1) before a push: if its reply
// is lost the server may hold them, and a deletion made meanwhile must not be dropped as needless.
// What was sent is kept in sync_base: a deletion on the server then removes the record unless it was
// edited here since (ApplySyncRecord). It is not a merge base yet; SyncAccepted makes it one.
// An edit's is kept in sync_sent with its base revision, sync_base staying the merge base: the server's
// next revision with that data is then known as this device's own (ApplySyncRecord). A record deleted
// since pending was read is still sent: its deletion is marked instead.
func (s *Store) SyncSending(space string, pending []SyncPending) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inTx(func(tx *sql.Tx) error {
		for _, p := range pending {
			if p.Deleted {
				continue
			}
			set, args := "sync_rev=-1,sync_base=?,sync_base_secret=?", []any{[]byte(p.Data), s.secretMAC(p.Kind, p.ID, p.Secret)}
			if p.BaseRevision > 0 {
				set = "sync_sent=?,sync_sent_secret=?,sync_sent_rev=sync_rev"
			}
			args = append(args, p.Kind, p.ID, space, p.BaseRevision)
			res, e := tx.Exec("UPDATE resources SET "+set+" WHERE kind=? AND id=? AND scope=? AND sync_rev=?", args...)
			if e != nil {
				return e
			}
			if n, e := res.RowsAffected(); e != nil {
				return e
			} else if n > 0 {
				continue
			}
			if p.BaseRevision > 0 {
				_, e = tx.Exec("UPDATE deletions SET "+set+" WHERE kind=? AND id=? AND scope=? AND sync_rev=? AND sync_dirty=1", args...)
			} else {
				_, e = tx.Exec("UPDATE deletions SET sync_rev=-1 WHERE kind=? AND id=? AND scope=? AND sync_rev=0 AND sync_dirty=1", p.Kind, p.ID, space)
			}
			if e != nil {
				return e
			}
		}
		return nil
	})
}

// SyncAccepted records that the server took p at revision rev.
func (s *Store) SyncAccepted(space string, p SyncPending, rev int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Deleted {
		_, e := s.db.Exec("UPDATE deletions SET sync_rev=?,sync_dirty=0,"+clearSent+" WHERE kind=? AND id=? AND scope=?", rev, p.Kind, p.ID, space)
		return e
	}
	_, e := s.db.Exec("UPDATE resources SET sync_rev=?,sync_base=?,sync_base_secret=?,"+clearSent+",sync_dirty=CASE WHEN revision=? THEN 0 ELSE 1 END WHERE kind=? AND id=? AND scope=?",
		rev, []byte(p.Data), s.secretMAC(p.Kind, p.ID, p.Secret), p.Revision, p.Kind, p.ID, space)
	return e
}

const clearSent = "sync_sent=NULL,sync_sent_secret='',sync_sent_rev=0"

// SyncResult tells what applying a server record did locally.
type SyncResult struct {
	Changed      bool   // local data changed
	ConflictCopy string // the ID of a copy made of a local edit the server's overrode
	KeptLocal    bool   // a local edit in a read-only space was kept as a local copy
	// Resync: an unpushed local deletion was withdrawn because this record refers to it; the space
	// must be read again in full to bring the deleted record back.
	Resync bool
}

// ErrOtherScope means a server record's kind:id is held here by another scope. Records are keyed per
// space on the server, so another space may reuse an ID; taking it would move that space's record.
var ErrOtherScope = errors.New("record belongs to another scope")

// ApplySyncRecord takes a record from the server into space. A record with no local change is
// replaced (or removed); a local change is merged field by field with the server's against the
// last agreed version. When both changed the same field the server's value stays and the local
// version is kept as a "（冲突副本）" record. Between a deletion and an edit the edit wins.
func (s *Store) ApplySyncRecord(space string, r syncapi.Record) (SyncResult, error) {
	var res SyncResult
	if !syncapi.ValidKind(r.Kind) || r.ID == "" {
		return res, errors.New("invalid record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.inTx(func(tx *sql.Tx) (e error) {
		var raw, base, sent []byte
		var scope, baseSecret, sentSecret string
		var dirty bool
		var syncRev, sentRev int64
		e = tx.QueryRow("SELECT data,scope,sync_dirty,sync_base,sync_base_secret,sync_rev,sync_sent,sync_sent_secret,sync_sent_rev FROM resources WHERE kind=? AND id=?", r.Kind, r.ID).
			Scan(&raw, &scope, &dirty, &base, &baseSecret, &syncRev, &sent, &sentSecret, &sentRev)
		exists := e == nil
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if exists && scope != space {
			return fmt.Errorf("record %s:%s: %w", r.Kind, r.ID, ErrOtherScope)
		}
		if !exists {
			// A deletion still to be pushed is that scope's record too: taking this one would cancel it.
			var n int
			if e = tx.QueryRow("SELECT count(*) FROM deletions WHERE kind=? AND id=? AND scope<>? AND sync_dirty=1", r.Kind, r.ID, space).Scan(&n); e != nil {
				return e
			}
			if n > 0 {
				return fmt.Errorf("record %s:%s: %w", r.Kind, r.ID, ErrOtherScope)
			}
		}
		if exists && !dirty && syncRev >= r.Revision {
			return nil // our own write coming back, or older news
		}
		writable := true
		if e = tx.QueryRow("SELECT writable FROM sync_spaces WHERE id=?", space).Scan(&writable); e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if exists && dirty && !writable {
			// A read-only space has only the server's version: a local edit (made while this account could
			// still write) would never be pushed. Keep it as a local copy; the server's record replaces it.
			if e = s.keepLocalCopyTx(tx, r.Kind, r.ID); e != nil {
				return e
			}
			if e = bumpGeneration(tx, model.LocalScope); e != nil {
				return e
			}
			res.KeptLocal, dirty = true, false
		}
		var delDirty bool
		if !exists {
			var delRev int64
			e = tx.QueryRow("SELECT sync_dirty,sync_rev,sync_sent,sync_sent_secret,sync_sent_rev FROM deletions WHERE kind=? AND id=? AND scope=?", r.Kind, r.ID, space).
				Scan(&delDirty, &delRev, &sent, &sentSecret, &sentRev)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if e == nil && delRev >= r.Revision && (delDirty || r.Deleted) {
				return nil // deleted here after seeing this revision: the deletion stands
			}
			// A deletion already on the server, then a live record at a revision not above it: the server
			// collected the tombstone and the record was created again (revisions restart at 1). Take it.
			if e == nil && delDirty && delRev < 0 && !r.Deleted && r.Revision == 1 {
				// Our own create whose acknowledgement was lost, deleted here since: push the deletion at
				// the revision the server has instead of bringing the record back.
				_, e = tx.Exec("UPDATE deletions SET sync_rev=? WHERE kind=? AND id=? AND scope=?", r.Revision, r.Kind, r.ID, space)
				return e
			}
			if e == nil && delDirty && delRev == sentRev {
				own, e := s.ownEdit(r, sent, sentSecret, sentRev)
				if e != nil || own {
					// Our own edit whose acknowledgement was lost, deleted here since: likewise.
					if own {
						_, e = tx.Exec("UPDATE deletions SET sync_rev=?,"+clearSent+" WHERE kind=? AND id=? AND scope=?", r.Revision, r.Kind, r.ID, space)
					}
					return e
				}
			}
			// Never deleted here either (no row is no failure): a first pull brings the server's tombstones of
			// records this device never had. NextShell 2.0 rc3 returned that ErrNoRows, so a device signing in
			// to a space where anything had been deleted could not sync at all.
			e = nil
		}
		if r.Deleted && exists && dirty && syncRev < 0 {
			// Our create whose acknowledgement was lost, deleted on the server since. Unless it was edited
			// after it was sent, there is no local edit to win over that deletion.
			same, e := s.sameAsBaseTx(tx, r.Kind, r.ID, raw, base, baseSecret)
			if e != nil {
				return e
			}
			dirty = dirty && !same
		}
		inUse := false
		if r.Deleted && exists && !dirty && writable {
			if inUse, e = referencedTx(tx, r.Kind, r.ID); e != nil {
				return e
			}
		}
		switch {
		case r.Deleted && exists && dirty:
			// Edited here, deleted there: the edit wins and will be written over the tombstone.
			_, e = tx.Exec("UPDATE resources SET sync_rev=?,sync_base=NULL,sync_base_secret='',"+clearSent+" WHERE kind=? AND id=?", r.Revision, r.Kind, r.ID)
		case inUse:
			// Deleted there while records here still use it (the other device had not seen them): removing
			// it would leave them pointing at nothing, rejected by the server and with their key material
			// gone. It stays and is written back over the tombstone, as an edit would be: losing the
			// deletion costs less than losing the key, password or folder.
			_, e = tx.Exec("UPDATE resources SET sync_rev=?,sync_base=NULL,sync_base_secret='',"+clearSent+",sync_dirty=1 WHERE kind=? AND id=?", r.Revision, r.Kind, r.ID)
		case r.Deleted:
			if exists {
				res.Changed = true
				if _, e = tx.Exec("DELETE FROM resources WHERE kind=? AND id=?", r.Kind, r.ID); e == nil {
					_, e = tx.Exec("DELETE FROM secrets WHERE id=?", r.Kind+":"+r.ID)
				}
			}
			if e == nil {
				_, e = tx.Exec("INSERT INTO deletions(kind,id,scope,data,sync_rev,sync_dirty) VALUES(?,?,?,'{}',?,0) ON CONFLICT(kind,id) DO UPDATE SET scope=excluded.scope,sync_rev=excluded.sync_rev,sync_dirty=0,"+clearSent, r.Kind, r.ID, space, r.Revision)
			}
		case exists && dirty:
			if syncRev < 0 {
				// An unacknowledged create has agreed nothing with the server yet: merge it as new. (Its
				// sync_base holds what was sent, for the deletion check above only.)
				base, baseSecret = nil, ""
			} else if own, e := s.ownEdit(r, sent, sentSecret, sentRev); e != nil {
				return e
			} else if own {
				// Our own edit whose acknowledgement was lost: what was sent is the agreed version now.
				base, baseSecret = sent, sentSecret
			}
			res, e = s.mergeTx(tx, space, r, raw, base, baseSecret)
		default:
			// No local change, or a local deletion the server's edit overrides.
			if delDirty || !exists {
				if _, e = tx.Exec("DELETE FROM deletions WHERE kind=? AND id=?", r.Kind, r.ID); e != nil {
					return e
				}
			}
			res.Changed = true
			e = s.writeRemoteTx(tx, space, r.Kind, r.ID, r.Data, r.Secret, r, false)
		}
		if e != nil {
			return e
		}
		if !r.Deleted {
			if res.Resync, e = reviveReferencedTx(tx, space, r.Kind, r.ID); e != nil {
				return e
			}
		}
		if res.Changed {
			if e = bumpGeneration(tx, space); e != nil {
				return e
			}
		}
		return nil
	})
	return res, err
}

// reviveReferencedTx withdraws this space's unpushed deletions of records that kind:id, as now
// stored, refers to: another device has put a record in a folder (or on a key, proxy, credential)
// deleted here, and pushing the deletion would leave it pointing at nothing, here and on the server.
// As with an edit against a deletion, the use wins. It reports whether a deletion was withdrawn: the
// record is gone here, so the space must be read again in full to bring it back.
func reviveReferencedTx(tx *sql.Tx, space, kind, id string) (bool, error) {
	var raw []byte
	if e := tx.QueryRow("SELECT data FROM resources WHERE kind=? AND id=? AND scope=? AND deleted_at=''", kind, id, space).Scan(&raw); errors.Is(e, sql.ErrNoRows) {
		return false, nil
	} else if e != nil {
		return false, e
	}
	var v map[string]any
	if e := json.Unmarshal(raw, &v); e != nil {
		return false, e
	}
	revived := false
	for field, target := range syncapi.RefFields {
		ref, _ := v[field].(string)
		if ref == "" {
			continue
		}
		r, e := tx.Exec("DELETE FROM deletions WHERE kind=? AND id=? AND scope=? AND sync_dirty=1 AND NOT EXISTS (SELECT 1 FROM resources WHERE kind=? AND id=?)", target, ref, space, target, ref)
		if e != nil {
			return false, e
		}
		if n, _ := r.RowsAffected(); n > 0 {
			revived = true
		}
	}
	return revived, nil
}

// ownEdit reports whether r is this device's edit sent at revision sentRev (SyncSending): the next
// revision, live, with the data and secret sent. Another device's write differs in one or the other,
// unless it wrote the very same at that revision (this device's request lost): records carry no
// device, and taking it for ours then costs nothing, as the data is what this device sent.
func (s *Store) ownEdit(r syncapi.Record, sent []byte, sentSecret string, sentRev int64) (bool, error) {
	if r.Deleted || sent == nil || sentRev <= 0 || r.Revision != sentRev+1 || s.secretMAC(r.Kind, r.ID, r.Secret) != sentSecret {
		return false, nil
	}
	a, e := wireData(sent)
	if e != nil {
		return false, e
	}
	b, e := wireData(r.Data)
	if e != nil {
		return false, e
	}
	return reflect.DeepEqual(a, b), nil
}

// sameAsBaseTx reports whether a record's data and secret are still the merge base's.
func (s *Store) sameAsBaseTx(tx *sql.Tx, kind, id string, raw, base []byte, baseSecret string) (bool, error) {
	if base == nil {
		return false, nil
	}
	local, e := wireData(raw)
	if e != nil {
		return false, e
	}
	baseV, e := wireData(base)
	if e != nil {
		return false, e
	}
	secret, e := s.readSecret(tx, kind, id)
	if e != nil {
		return false, e
	}
	return reflect.DeepEqual(local, baseV) && s.secretMAC(kind, id, secret) == baseSecret, nil
}

// referencedTx reports whether a live local record refers to kind:id.
func referencedTx(tx *sql.Tx, kind, id string) (bool, error) {
	for field, target := range syncapi.RefFields {
		if target != kind {
			continue
		}
		var n int
		if e := tx.QueryRow("SELECT count(*) FROM resources WHERE deleted_at='' AND json_extract(data,'$."+field+"')=? AND NOT (kind=? AND id=?)", id, kind, id).Scan(&n); e != nil {
			return false, e
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

// writeRemoteTx stores data as the record's local version. When dirty, the record still differs from
// the server's r (a merge kept local fields) and stays pending; otherwise it is clean.
func (s *Store) writeRemoteTx(tx *sql.Tx, space, kind, id string, data json.RawMessage, secret *string, r syncapi.Record, dirty bool) error {
	v, e := wireData(data)
	if e != nil {
		return e
	}
	var m model.Meta
	var localRev int64
	e = tx.QueryRow("SELECT created_at,revision FROM resources WHERE kind=? AND id=?", kind, id).Scan(&m.CreatedAt, &localRev)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	if c, _ := v["createdAt"].(string); c != "" {
		m.CreatedAt = c
	}
	if m.CreatedAt == "" {
		m.CreatedAt = r.UpdatedAt
	}
	v["id"] = id
	m.Scope, m.UpdatedAt, m.Revision = space, r.UpdatedAt, localRev+1
	raw, e := withMeta(v, m)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO resources(kind,id,data,scope,created_at,updated_at,deleted_at,revision,sync_rev,sync_dirty,sync_base,sync_base_secret) VALUES(?,?,?,?,?,?,'',?,?,?,?,?)
ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data,scope=excluded.scope,created_at=excluded.created_at,updated_at=excluded.updated_at,deleted_at='',revision=excluded.revision,sync_rev=excluded.sync_rev,sync_dirty=excluded.sync_dirty,sync_base=excluded.sync_base,sync_base_secret=excluded.sync_base_secret,`+clearSent,
		kind, id, raw, space, m.CreatedAt, m.UpdatedAt, m.Revision, r.Revision, dirty, []byte(r.Data), s.secretMAC(kind, id, r.Secret)); e != nil {
		return e
	}
	if secret == nil {
		_, e = tx.Exec("DELETE FROM secrets WHERE id=?", kind+":"+id)
		return e
	}
	return s.writeSecret(tx, kind, id, *secret)
}

func (s *Store) mergeTx(tx *sql.Tx, space string, r syncapi.Record, raw, base []byte, baseSecret string) (SyncResult, error) {
	res := SyncResult{Changed: true}
	local, e := wireData(raw)
	if e != nil {
		return res, e
	}
	remote, e := wireData(r.Data)
	if e != nil {
		return res, e
	}
	var baseV map[string]any
	if base != nil {
		if baseV, e = wireData(base); e != nil {
			return res, e
		}
	}
	localSecret, e := s.readSecret(tx, r.Kind, r.ID)
	if e != nil {
		return res, e
	}
	merged := map[string]any{}
	conflict := false
	keys := map[string]bool{}
	for k := range local {
		keys[k] = true
	}
	for k := range remote {
		keys[k] = true
	}
	for k := range keys {
		lv, lok := local[k]
		rv, rok := remote[k]
		bv, bok := baseV[k]
		localChanged := baseV == nil || lok != bok || !reflect.DeepEqual(lv, bv)
		remoteChanged := baseV == nil || rok != bok || !reflect.DeepEqual(rv, bv)
		switch {
		case lok == rok && reflect.DeepEqual(lv, rv):
			if rok {
				merged[k] = rv
			}
		case !localChanged:
			if rok {
				merged[k] = rv
			}
		case !remoteChanged:
			if lok {
				merged[k] = lv
			}
		case k == "tags":
			// Tags are a set: what either side added stays, what either side removed goes.
			merged[k] = mergeSet(bv, lv, rv)
		default:
			conflict = true
			if rok {
				merged[k] = rv
			}
		}
	}
	mergedSecret := r.Secret
	localSecretChanged := s.secretMAC(r.Kind, r.ID, localSecret) != baseSecret
	remoteSecretChanged := s.secretMAC(r.Kind, r.ID, r.Secret) != baseSecret
	sameSecret := s.secretMAC(r.Kind, r.ID, localSecret) == s.secretMAC(r.Kind, r.ID, r.Secret)
	if !sameSecret {
		if localSecretChanged && !remoteSecretChanged {
			mergedSecret = localSecret
		} else if localSecretChanged {
			conflict = true
		}
	}
	if conflict {
		cp := map[string]any{}
		maps.Copy(cp, local)
		id, e := s.conflictCopyTx(tx, space, r.Kind, cp, localSecret)
		if e != nil {
			return res, e
		}
		res.ConflictCopy = id
	}
	data, e := json.Marshal(merged)
	if e != nil {
		return res, e
	}
	dirty := !reflect.DeepEqual(merged, remote) || s.secretMAC(r.Kind, r.ID, mergedSecret) != s.secretMAC(r.Kind, r.ID, r.Secret)
	return res, s.writeRemoteTx(tx, space, r.Kind, r.ID, data, mergedSecret, r, dirty)
}

// PruneSyncSpace removes the space's clean records the server no longer has (after a full resync,
// when tombstones may have been collected). keep holds "kind:id" of every record the server sent.
func (s *Store) PruneSyncSpace(space string, keep map[string]bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	clean, e := queryAll(tx, scanKindID, "SELECT kind,id FROM resources WHERE scope=? AND sync_dirty=0 AND sync_rev>0", space)
	if e != nil {
		return 0, e
	}
	gone := slices.DeleteFunc(clean, func(g [2]string) bool { return keep[g[0]+":"+g[1]] })
	// What a record staying here refers to stays too (an unpushed host moved into a folder whose
	// tombstone was collected): removing it would leave the host pointing at nothing, rejected by the
	// server for good. As when a pulled tombstone meets a record in use, it is written back as new.
	// What a kept record refers to is kept in turn (the folder's parents, a credential's key).
	pruned := map[string]bool{}
	for _, g := range gone {
		pruned[g[0]+":"+g[1]] = true
	}
	if len(gone) > 0 {
		refs, e := referencesTx(tx)
		if e != nil {
			return 0, e
		}
		var keep func(k string)
		keep = func(k string) {
			for _, t := range refs[k] {
				if pruned[t] {
					pruned[t] = false
					keep(t)
				}
			}
		}
		for k, ts := range refs {
			if !pruned[k] {
				for _, t := range ts {
					if pruned[t] {
						pruned[t] = false
						keep(t)
					}
				}
			}
		}
	}
	n := 0
	for _, g := range gone {
		if !pruned[g[0]+":"+g[1]] {
			if _, e = tx.Exec("UPDATE resources SET sync_rev=0,sync_base=NULL,sync_base_secret='',"+clearSent+",sync_dirty=1 WHERE kind=? AND id=?", g[0], g[1]); e != nil {
				return 0, e
			}
			continue
		}
		n++
		if _, e = tx.Exec("DELETE FROM resources WHERE kind=? AND id=?", g[0], g[1]); e != nil {
			return 0, e
		}
		if _, e = tx.Exec("DELETE FROM secrets WHERE id=?", g[0]+":"+g[1]); e != nil {
			return 0, e
		}
	}
	if n > 0 {
		if e = bumpGeneration(tx, space); e != nil {
			return 0, e
		}
	}
	return n, tx.Commit()
}

// referencesTx maps every live local record ("kind:id") to the records it refers to.
func referencesTx(tx *sql.Tx) (map[string][]string, error) {
	rows, e := tx.Query("SELECT kind,id,data FROM resources WHERE deleted_at=''")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	refs := map[string][]string{}
	for rows.Next() {
		var k, id string
		var raw []byte
		if e = rows.Scan(&k, &id, &raw); e != nil {
			return nil, e
		}
		var v map[string]any
		if json.Unmarshal(raw, &v) != nil {
			continue
		}
		for field, target := range syncapi.RefFields {
			if ref, _ := v[field].(string); ref != "" && !(target == k && ref == id) {
				refs[k+":"+id] = append(refs[k+":"+id], target+":"+ref)
			}
		}
	}
	return refs, rows.Err()
}

// ResetSyncRevision makes a record new to the server again (the server has no record of it).
func (s *Store) ResetSyncRevision(kind, id string) error {
	_, e := s.db.Exec("UPDATE resources SET sync_rev=0,sync_base=NULL,sync_base_secret='',"+clearSent+",sync_dirty=1 WHERE kind=? AND id=?", kind, id)
	return e
}

// SecretCount is the number of sealed secrets on this device, the sync account included (tests).
func (s *Store) SecretCount() int {
	var n int
	s.db.QueryRow("SELECT count(*) FROM secrets WHERE id<>?", syncAccountID).Scan(&n)
	return n
}

// retireSnapshotSync ends the zero-knowledge snapshot sync of the first v2 builds. Records of its
// workspaces come back to this device's own (nothing of the user's is dropped); its workspace keys,
// tokens, heads and recovery snapshots go.
func retireSnapshotSync(ctx context.Context, tx *sql.Tx) error {
	const old = "(SELECT id FROM workspaces WHERE id NOT IN (SELECT id FROM sync_spaces))"
	for _, stmt := range []string{
		"UPDATE resources SET scope='local',data=json_set(data,'$.scope','local'),sync_rev=0,sync_dirty=0,sync_base=NULL,sync_base_secret='' WHERE scope IN " + old,
		"UPDATE deletions SET scope='local',data=json_set(data,'$.scope','local') WHERE scope IN " + old,
		"DELETE FROM scope_state WHERE scope IN " + old,
		"DELETE FROM secrets WHERE id LIKE 'workspace:%'",
		"DELETE FROM workspaces WHERE id NOT IN (SELECT id FROM sync_spaces)",
		"DROP TABLE IF EXISTS sync_state",
		"DROP TABLE IF EXISTS sync_recovery",
	} {
		if _, e := tx.ExecContext(ctx, stmt); e != nil {
			return e
		}
	}
	return nil
}

// RevertSyncFolderParent puts a folder of space back under the parent the server last agreed on
// (sync_base), keeping its other unpushed changes: the server refused its move as a cycle, made by
// another device's move of the folder's new parent under it. If that parent is gone or would make a
// cycle here too, the folder goes to the top of the space.
func (s *Store) RevertSyncFolderParent(space, id string) error {
	f, e := get[model.Folder](s, "folder", id)
	if errors.Is(e, sql.ErrNoRows) {
		return nil // deleted or moved out while its push was in flight
	}
	if e != nil {
		return e
	}
	if f.ScopeID() != space {
		return ErrOtherScope
	}
	var base []byte
	if e = s.db.QueryRow("SELECT sync_base FROM resources WHERE kind='folder' AND id=?", id).Scan(&base); e != nil {
		return e
	}
	parent := ""
	if base != nil {
		v, e := wireData(base)
		if e != nil {
			return e
		}
		parent, _ = v["parentId"].(string)
	}
	f.ParentID = parent
	if e = s.SaveFolder(f); e != nil && parent != "" {
		f.ParentID = ""
		e = s.SaveFolder(f)
	}
	return e
}

// RenameSyncFolderUnique renames a folder of space to the first of "name (2)", "name (3)", … that no
// other folder of its parent has: the server refused its name, which another device's folder took
// first.
func (s *Store) RenameSyncFolderUnique(space, id string) error {
	f, e := get[model.Folder](s, "folder", id)
	if errors.Is(e, sql.ErrNoRows) {
		return nil // deleted or moved out while its push was in flight
	}
	if e != nil {
		return e
	}
	if f.ScopeID() != space {
		return ErrOtherScope
	}
	folders, e := s.Folders()
	if e != nil {
		return e
	}
	taken := map[string]bool{}
	for _, o := range folders {
		if o.ID != id && o.ParentID == f.ParentID && o.ScopeID() == space {
			taken[o.Name] = true
		}
	}
	base := f.Name
	for n := 2; ; n++ {
		f.Name = fmt.Sprintf("%s (%d)", base, n)
		if !taken[f.Name] {
			break
		}
	}
	return s.SaveFolder(f)
}

// mergeSet merges a set-valued field (tags) three ways: the server's members, plus what this device
// added since base, less what it removed. Members are strings; anything else keeps the server's.
func mergeSet(base, local, remote any) any {
	strs := func(v any) ([]string, bool) {
		if v == nil {
			return nil, true
		}
		a, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]string, 0, len(a))
		for _, x := range a {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	b, ok1 := strs(base)
	l, ok2 := strs(local)
	r, ok3 := strs(remote)
	if !ok1 || !ok2 || !ok3 {
		return remote
	}
	out := []any{}
	have := map[string]bool{}
	add := func(x string) {
		if !have[x] {
			have[x] = true
			out = append(out, x)
		}
	}
	for _, x := range r {
		if slices.Contains(b, x) && !slices.Contains(l, x) {
			continue // removed here
		}
		add(x)
	}
	for _, x := range l {
		if !slices.Contains(b, x) {
			add(x) // added here
		}
	}
	return out
}

// ConflictMark is what the name of every conflict copy holds, and what to search for to find them.
const ConflictMark = "冲突副本"

// conflictSuffix opens the name mark of a conflict copy: "（冲突副本 12-14 19:20）".
const conflictSuffix = "（" + ConflictMark

// ConflictCopy is a conflict copy still there, under its marked name.
type ConflictCopy struct{ Kind, Name string }

// ConflictCopies lists the conflict copies nobody has deleted or renamed yet. They sync like any record; those
// in a space this account may only read are for others to settle and are left out.
func (s *Store) ConflictCopies() ([]ConflictCopy, error) {
	return queryAll(s.db, func(r *sql.Rows) (c ConflictCopy, e error) {
		e = r.Scan(&c.Kind, &c.Name)
		return c, e
	}, "SELECT r.kind,json_extract(r.data,'$.name') n FROM resources r JOIN sync_spaces s ON s.id=r.scope WHERE s.writable=1 AND r.deleted_at='' AND instr(r.data,?)>0 AND instr(n,?)>1 ORDER BY r.kind,n", conflictSuffix, conflictSuffix)
}

// conflictCopyTx keeps the local version v of a record the server's overrode as a copy in space,
// pushed like any edit. Its name says when ("web-1（冲突副本 12-14 19:20）", "… #2）" for another in
// the same minute) and loses the mark of an earlier conflict, so repeated conflicts do not grow it or
// leave a row of identical names. A copy
// that would be the same as one already there (same fields and secret) is not made again: its ID is
// returned instead.
func (s *Store) conflictCopyTx(tx *sql.Tx, space, kind string, v map[string]any, secret *string) (string, error) {
	name, _ := v["name"].(string)
	if i := strings.Index(name, conflictSuffix); i > 0 {
		name = name[:i]
	}
	rows, e := queryAll(tx, func(r *sql.Rows) (row [2]string, e error) {
		var raw []byte
		e = r.Scan(&row[0], &raw)
		row[1] = string(raw)
		return row, e
	}, "SELECT id,data FROM resources WHERE kind=? AND scope=? AND deleted_at=''", kind, space)
	if e != nil {
		return "", e
	}
	strip := func(m map[string]any) map[string]any {
		out := map[string]any{}
		for k, x := range m {
			if k != "id" && k != "name" {
				out[k] = x
			}
		}
		return out
	}
	want := strip(v)
	taken := map[string]bool{}
	for _, row := range rows {
		o, e := wireData([]byte(row[1]))
		if e != nil {
			continue
		}
		on, _ := o["name"].(string)
		taken[on] = true
		if !strings.HasPrefix(on, name+conflictSuffix) || !reflect.DeepEqual(strip(o), want) {
			continue
		}
		have, e := s.readSecret(tx, kind, row[0])
		if e != nil {
			return "", e
		}
		if s.secretMAC(kind, "", have) == s.secretMAC(kind, "", secret) {
			return row[0], nil
		}
	}
	stamp := conflictSuffix + " " + time.Now().Format("01-02 15:04")
	suffix := stamp + "）"
	for n := 2; taken[name+suffix]; n++ {
		suffix = fmt.Sprintf("%s #%d）", stamp, n)
	}
	v["name"] = name
	return s.copyRecordTx(tx, kind, v, secret, space, suffix, true)
}
