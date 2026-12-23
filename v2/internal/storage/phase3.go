package storage

// Records going from one scope (this device's own list, or a sync space) to another: hosts and folders
// moved or copied, and the personal space kept as local records at sign-out.
//
// What arrives always has a new ID. Records are keyed by kind:id here, across scopes, and so are the
// tombstones a space still has to push: a moved record that kept its ID would make the space it left
// unable to take that ID again (ErrOtherScope) or to push its deletion, and one moved out and back in
// would meet its own tombstone on the server as a conflict. With new IDs the space left sees plain
// deletions and the one entered plain creations, whatever a sync in progress, another device or a
// restored backup does with the old IDs.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

// refusal is an error whose whole text is for the user.
type refusal string

func (r refusal) Error() string { return string(r) }

const (
	errMoveStale  = refusal("所选内容刚刚有变动，请重新选择")
	errMoveTarget = refusal("目标位置已不存在，请重新选择")
	errMoveDepth  = refusal("文件夹最多嵌套 30 层")
)

// failure is an error said in the user's words; the cause, in the system's, goes to the log.
type failure struct {
	text  string
	cause error
}

func (f failure) Error() string { return f.text }
func (f failure) Unwrap() error { return f.cause }

// failed says text for e, unless e is in the user's words already.
func failed(text string, e error) error {
	var r refusal
	if e == nil || errors.As(e, &r) {
		return e
	}
	log.Printf("%s: %v", text, e)
	return failure{text, e}
}

// Exists reports whether a record of any kind a host can refer to, or a host, has this ID.
func (s *Store) Exists(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	return s.db.QueryRow("SELECT count(*) FROM resources WHERE kind IN ('connection','folder','key','proxy','credential') AND id=? AND deleted_at=''", id).Scan(&n) == nil && n > 0
}

// Moved says what MoveToScope, or keeping a space at sign-out, did.
type Moved struct {
	Hosts, Folders int
	// Merged of the hosts were already at the destination, the same in every field, and were not doubled.
	Merged int
	// IDs maps the old ID of each record that moved to the one it has now.
	IDs map[string]string
}

// MoveToScope moves hosts, and folders with all that is in them, into folder into ("" for the top) of
// scope to, in one transaction and after a backup of the database. Folders merge into those of the same
// name there. The keys, credentials and proxies the hosts use go along; one that something left behind
// still uses stays, and the destination gets a copy of it. Hosts in the recycle bin stay where they are.
func (s *Store) MoveToScope(to, into string, hosts, folders []string) (Moved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.backup(); e != nil {
		return Moved{}, e
	}
	var out Moved
	e := s.inTx(func(tx *sql.Tx) error {
		g, e := s.newGraft(tx, to, into)
		if e != nil {
			return e
		}
		if e = g.matchHosts(); e != nil {
			return e
		}
		given := map[string]bool{}
		for _, id := range folders {
			if g.from[ref{"folder", id}] == nil {
				return errMoveStale
			}
			given[id] = true
		}
		for _, id := range hosts {
			r := g.from[ref{"connection", id}]
			if r == nil || r.deleted() {
				return errMoveStale
			}
		}
		for _, id := range folders {
			if g.inside(id, given) {
				continue // goes with the folder around it
			}
			if e = g.tree(g.from[ref{"folder", id}], into, false); e != nil {
				return e
			}
		}
		for _, id := range hosts {
			if e = g.host(g.from[ref{"connection", id}], into); e != nil {
				return e
			}
		}
		if e = g.remove(); e != nil {
			return e
		}
		out = g.moved()
		return bumpGeneration(tx, to)
	})
	if e != nil {
		return Moved{}, failed("移动失败，没有移动任何内容", e)
	}
	return out, nil
}

// MoveCommand moves a saved command to scope to as MoveToScope does hosts, and returns the ID it has there:
// that of the same command, if to had it already.
func (s *Store) MoveCommand(to, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.backup(); e != nil {
		return "", e
	}
	now := ""
	e := s.inTx(func(tx *sql.Tx) error {
		g, e := s.newGraft(tx, to, "")
		if e != nil {
			return e
		}
		if now, e = g.shared(ref{"command", id}); e != nil {
			return e
		}
		if now == "" {
			return errMoveStale
		}
		if e = g.remove(); e != nil {
			return e
		}
		return bumpGeneration(tx, to)
	})
	if e != nil {
		return "", failed("移动失败，没有移动任何内容", e)
	}
	return now, nil
}

// CopyHosts copies hosts into scope to with what they use. Their folders are made there, or found by name;
// the originals stay, and the copies are independent of them.
func (s *Store) CopyHosts(to string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return failed("复制失败，没有复制任何内容", s.inTx(func(tx *sql.Tx) error {
		g, e := s.newGraft(tx, to, "")
		if e != nil {
			return e
		}
		var path func(id string, depth int) (string, error)
		path = func(id string, depth int) (string, error) {
			f := g.from[ref{"folder", id}]
			if f == nil {
				return "", nil
			}
			if depth > 64 { // a cycle a sync left
				return "", errMoveDepth
			}
			parent, e := path(f.str("parentId"), depth+1)
			if e != nil {
				return "", e
			}
			return g.folder(f, parent)
		}
		for _, id := range ids {
			r := g.from[ref{"connection", id}]
			if r == nil || r.deleted() {
				return errMoveStale
			}
			folder, e := path(r.str("folderId"), 0)
			if e != nil {
				return e
			}
			if e = g.host(r, folder); e != nil {
				return e
			}
		}
		return bumpGeneration(tx, to)
	}))
}

// keepSpaceTx copies all that space holds, its recycle bin included, into this device's own list. What is
// already there, the same in every field, is not doubled: signing out and in again does not pile up copies.
func (s *Store) keepSpaceTx(tx *sql.Tx, space string) (Moved, error) {
	g, e := s.newGraft(tx, model.LocalScope, "")
	if e != nil {
		return Moved{}, e
	}
	if e = g.matchHosts(); e != nil {
		return Moved{}, e
	}
	maps.DeleteFunc(g.from, func(_ ref, r *record) bool { return r.scope != space })
	for _, orphans := range []bool{false, true} { // then folders a sync put in a cycle, which no top leads to
		for k, r := range g.from {
			if k.kind != "folder" || g.ids[k] != "" || !orphans && g.from[ref{"folder", r.str("parentId")}] != nil {
				continue
			}
			if e = g.tree(r, "", true); e != nil {
				return Moved{}, e
			}
		}
	}
	for k, r := range g.from {
		switch k.kind {
		case "folder":
		case "connection":
			e = g.host(r, "") // those in folders went with them
		default:
			_, e = g.shared(k)
		}
		if e != nil {
			return Moved{}, e
		}
	}
	return g.moved(), bumpGeneration(tx, model.LocalScope)
}

type ref struct{ kind, id string }

// record is a stored record by its JSON, so that fields this version does not know go along.
type record struct {
	ref
	scope string
	v     map[string]any
}

func (r *record) str(field string) string { s, _ := r.v[field].(string); return s }
func (r *record) deleted() bool           { b, _ := r.v["deleted"].(bool); return b }

// graft puts records of other scopes into scope to.
type graft struct {
	s  *Store
	tx *sql.Tx
	to string
	// from is every record outside to, and kids the folders and hosts in each folder of them.
	from map[ref]*record
	kids map[string][]*record
	// ids is what each record taken is in to.
	ids map[ref]string
	// folders is the folders of to by parent and name, above how many folders each is in.
	folders map[[2]string]string
	above   map[string]int
	// same finds the keys, proxies, credentials and commands of to by what they hold (see signature), and
	// hosts, when matchHosts filled it, its hosts; each of those stands for one host taken.
	same         map[string]string
	hosts        map[string][]string
	there        []*record
	nh, nf, dups int
}

func (s *Store) newGraft(tx *sql.Tx, to, into string) (*graft, error) {
	if to != model.LocalScope {
		var n int
		if e := tx.QueryRow("SELECT count(*) FROM workspaces WHERE id=?", to).Scan(&n); e != nil {
			return nil, e
		}
		if n != 1 {
			return nil, errMoveTarget
		}
	}
	if e := writableTx(tx, to); e != nil {
		return nil, e
	}
	all, e := queryAll(tx, func(r *sql.Rows) (*record, error) {
		v := &record{}
		var raw []byte
		if e := r.Scan(&v.kind, &v.id, &v.scope, &raw); e != nil {
			return nil, e
		}
		return v, json.Unmarshal(raw, &v.v)
	}, "SELECT kind,id,scope,data FROM resources ORDER BY kind,id")
	if e != nil {
		return nil, e
	}
	g := &graft{s: s, tx: tx, to: to, from: map[ref]*record{}, kids: map[string][]*record{}, ids: map[ref]string{},
		folders: map[[2]string]string{}, above: map[string]int{}, same: map[string]string{}}
	parents := map[string]string{}
	for _, r := range all {
		if r.scope != to {
			g.from[r.ref] = r
			switch r.kind {
			case "folder":
				g.kids[r.str("parentId")] = append(g.kids[r.str("parentId")], r)
			case "connection":
				g.kids[r.str("folderId")] = append(g.kids[r.str("folderId")], r)
			}
			continue
		}
		g.there = append(g.there, r)
		switch r.kind {
		case "folder":
			parents[r.id] = r.str("parentId")
			if k := [2]string{r.str("parentId"), r.str("name")}; g.folders[k] == "" {
				g.folders[k] = r.id
			}
		case "connection":
		default:
			sig, e := g.signature(r.kind, r.id, r.v)
			if e != nil {
				return nil, e
			}
			if g.same[sig] == "" {
				g.same[sig] = r.id
			}
		}
	}
	for id := range parents {
		for p := parents[id]; p != "" && g.above[id] < 64; p = parents[p] {
			g.above[id]++
		}
	}
	if _, ok := parents[into]; !ok && into != "" {
		return nil, errMoveTarget
	}
	return g, nil
}

// matchHosts makes the hosts already in to stand for identical ones taken into the same folder.
func (g *graft) matchHosts() error {
	g.hosts = map[string][]string{}
	for _, r := range g.there {
		if r.kind == "connection" {
			sig, e := g.signature(r.kind, r.id, r.v)
			if e != nil {
				return e
			}
			g.hosts[sig] = append(g.hosts[sig], r.id)
		}
	}
	return nil
}

// signature is the same for two records that differ in nothing but their ID and bookkeeping; v may be
// what record kind:id, whose secret counts too, is about to become. A key is its private half: an app
// list has each once, whatever its name.
func (g *graft) signature(kind, id string, v map[string]any) (string, error) {
	p, e := g.s.readSecret(g.tx, kind, id)
	if e != nil {
		return "", e
	}
	secret := ""
	if p != nil {
		secret = *p
	}
	if kind == "key" && secret != "" {
		return kind + "\x00" + secret, nil
	}
	plain := map[string]any{}
	for k, x := range v {
		switch k {
		case "id", "scope", "createdAt", "updatedAt", "revision", "deletedAt":
			continue
		}
		if a, ok := x.([]any); x != nil && x != "" && (!ok || len(a) > 0) {
			plain[k] = x
		}
	}
	raw, e := json.Marshal(plain)
	return kind + "\x00" + string(raw) + "\x00" + secret, e
}

// inside reports whether folder id is in one of folders, at any depth.
func (g *graft) inside(id string, folders map[string]bool) bool {
	seen := map[string]bool{id: true}
	for r := g.from[ref{"folder", id}]; r != nil; r = g.from[ref{"folder", r.str("parentId")}] {
		up := r.str("parentId")
		if seen[up] {
			return false
		}
		if folders[up] {
			return true
		}
		seen[up] = true
	}
	return false
}

// tree takes folder r, with all that is in it, into folder parent. Hosts in the recycle bin only when
// trashed says so.
func (g *graft) tree(r *record, parent string, trashed bool) error {
	if g.ids[r.ref] != "" {
		return nil // a cycle
	}
	id, e := g.folder(r, parent)
	if e != nil {
		return e
	}
	for _, k := range g.kids[r.id] {
		switch {
		case k.scope != r.scope:
		case k.kind == "folder":
			e = g.tree(k, id, trashed)
		case trashed || !k.deleted():
			e = g.host(k, id)
		}
		if e != nil {
			return e
		}
	}
	return nil
}

// folder is folder r in folder parent of to: the one of its name there, or a new one.
func (g *graft) folder(r *record, parent string) (string, error) {
	if id := g.ids[r.ref]; id != "" {
		return id, nil
	}
	g.nf++
	at := [2]string{parent, r.str("name")}
	if id := g.folders[at]; id != "" {
		g.ids[r.ref] = id
		return id, nil
	}
	above := 0
	if parent != "" {
		if above = g.above[parent] + 1; above > 30 {
			return "", errMoveDepth
		}
	}
	id, e := g.insert(r, with(r.v, "parentId", parent))
	if e != nil {
		return "", e
	}
	g.folders[at], g.above[id] = id, above
	return id, nil
}

// host takes host r into folder of to.
func (g *graft) host(r *record, folder string) error {
	if g.ids[r.ref] != "" {
		return nil
	}
	v := with(r.v, "folderId", folder)
	for _, field := range []string{"keyId", "proxyId", "credentialId"} {
		id, e := g.shared(ref{syncapi.RefFields[field], r.str(field)})
		if e != nil {
			return e
		}
		v = with(v, field, id)
	}
	g.nh++
	if g.hosts != nil {
		sig, e := g.signature(r.kind, r.id, v)
		if e != nil {
			return e
		}
		if same := g.hosts[sig]; len(same) > 0 {
			g.ids[r.ref], g.hosts[sig] = same[0], same[1:]
			g.dups++
			return nil
		}
	}
	_, e := g.insert(r, v)
	return e
}

// shared is the key, proxy, credential or command k in to: an identical one there, or a new one. It is ""
// for a record that is gone: a host must not refer to nothing.
func (g *graft) shared(k ref) (string, error) {
	r := g.from[k]
	if r == nil || g.ids[k] != "" {
		return g.ids[k], nil
	}
	v := r.v
	if id := r.str("keyId"); id != "" {
		key, e := g.shared(ref{"key", id})
		if e != nil {
			return "", e
		}
		v = with(v, "keyId", key)
	}
	sig, e := g.signature(k.kind, k.id, v)
	if e != nil {
		return "", e
	}
	if id := g.same[sig]; id != "" {
		g.ids[k] = id
		return id, nil
	}
	id, e := g.insert(r, v)
	g.same[sig] = id
	return id, e
}

// with is v with field set to id, or without it when id is "".
func with(v map[string]any, field, id string) map[string]any {
	v = maps.Clone(v)
	if v[field] = id; id == "" {
		delete(v, field)
	}
	return v
}

// insert saves v, what record r becomes in to, under a new ID and with r's secret.
func (g *graft) insert(r *record, v map[string]any) (string, error) {
	secret, e := g.s.readSecret(g.tx, r.kind, r.id)
	if e != nil {
		return "", e
	}
	m := model.Meta{Scope: g.to, CreatedAt: r.str("createdAt"), UpdatedAt: timestamp(), Revision: 1, DeletedAt: r.str("deletedAt")}
	if m.CreatedAt == "" {
		m.CreatedAt = m.UpdatedAt
	}
	id, e := g.s.insertNewTx(g.tx, r.kind, maps.Clone(v), secret, m, g.to != model.LocalScope)
	if e != nil {
		return "", e
	}
	g.ids[r.ref] = id
	return id, nil
}

// remove deletes what was taken from where it was, as deletions a space pushes. What a record left behind
// still uses stays there; a host of the recycle bin left without its folder goes to the top.
func (g *graft) remove() error {
	// Credentials before keys: one that stays keeps its key.
	for _, kinds := range [][2]string{{"connection", "credential"}, {"connection", "proxy"}, {"connection", "key"}, {"credential", "key"}} {
		for k, r := range g.from {
			if k.kind != kinds[0] || g.ids[k] != "" {
				continue
			}
			for field, kind := range syncapi.RefFields {
				if kind == kinds[1] {
					delete(g.ids, ref{kind, r.str(field)})
				}
			}
		}
	}
	for k := range g.ids {
		if k.kind != "folder" {
			continue
		}
		for _, r := range g.kids[k.id] {
			if g.ids[r.ref] == "" && r.kind == "connection" {
				v := with(r.v, "folderId", "")
				for field, kind := range syncapi.RefFields { // nor refer to what is gone, which putTx refuses
					if g.from[ref{kind, r.str(field)}] == nil {
						v = with(v, field, "")
					}
				}
				if e := g.s.putTx(g.tx, r.kind, r.id, v, nil); e != nil {
					return e
				}
			}
		}
	}
	// What refers to others first, and folders before those they are in: a device that pulls a deletion
	// while something there still uses the record writes it back (ApplySyncRecord).
	inner := func(k ref) (n int) {
		for r := g.from[k]; k.kind == "folder" && r != nil && n < 64; n++ {
			r = g.from[ref{"folder", r.str("parentId")}]
		}
		return n
	}
	gone := slices.SortedFunc(maps.Keys(g.ids), func(a, b ref) int {
		return cmp.Or(cmp.Compare(kindOrder[b.kind], kindOrder[a.kind]), cmp.Compare(inner(b), inner(a)), cmp.Compare(a.id, b.id))
	})
	for _, k := range gone {
		if e := g.s.tombstoneTx(g.tx, k.kind, k.id); e != nil {
			return e
		}
		if _, e := g.tx.Exec("DELETE FROM resources WHERE kind=? AND id=?", k.kind, k.id); e != nil {
			return e
		}
		if _, e := g.tx.Exec("DELETE FROM secrets WHERE id=?", k.kind+":"+k.id); e != nil {
			return e
		}
	}
	return nil
}

func (g *graft) moved() Moved {
	m := Moved{Hosts: g.nh, Folders: g.nf, Merged: g.dups, IDs: map[string]string{}}
	for k, id := range g.ids {
		m.IDs[k.id] = id
	}
	return m
}
