package storage

// Property tests for the store: folder invariants under random operations and concurrency, secret
// snapshots under concurrency, tombstones of records never held, foreign databases left untouched,
// and the device key never lost whatever the keychain does.

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

// ---------------------------------------------------------------------------------------------
// Folders.

type folderRef struct{ name, parent string }

// folderModelOK is what SaveFolder must answer for f given the folders saved so far.
func folderModelOK(have map[string]folderRef, id, name, parent string) (string, bool) {
	n := strings.TrimSpace(name)
	if id == "" || n == "" || strings.ContainsAny(n, "/\\\x00") {
		return n, false
	}
	for oid, o := range have {
		if oid != id && o.name == n && o.parent == parent {
			return n, false
		}
	}
	ancestors := 0
	for p := parent; p != ""; {
		if p == id {
			return n, false // cycle
		}
		ancestors++
		if ancestors > 30 {
			return n, false
		}
		o, ok := have[p]
		if !ok {
			return n, false
		}
		p = o.parent
	}
	// The folder's own subfolders move with it: the deepest of them must stay within the limit.
	var height func(string) int
	height = func(id string) int {
		h := 0
		for oid, o := range have {
			if o.parent == id {
				h = max(h, 1+height(oid))
			}
		}
		return h
	}
	return n, ancestors+height(id) <= 30
}

// checkFolderInvariants: names unique per (scope, parent), no cycle, at most 30 ancestors.
func checkFolderInvariants(t *testing.T, s *Store) {
	t.Helper()
	fs, e := s.Folders()
	if e != nil {
		t.Fatal(e)
	}
	byID := map[string]model.Folder{}
	seen := map[string]string{}
	for _, f := range fs {
		byID[f.ID] = f
		k := f.ScopeID() + "\x00" + f.ParentID + "\x00" + f.Name
		if other, dup := seen[k]; dup {
			t.Fatalf("folders %s and %s share a name in one parent", other, f.ID)
		}
		seen[k] = f.ID
	}
	for _, f := range fs {
		n := 0
		for p := f.ParentID; p != ""; p = byID[p].ParentID {
			if p == f.ID {
				t.Fatalf("folder %s is its own ancestor", f.ID)
			}
			if n++; n > 30 {
				t.Fatalf("folder %s has more than 30 ancestors", f.ID)
			}
		}
	}
}

// SaveFolder accepts exactly what the reference model accepts (a trimmed, non-empty name free of
// path characters, unique in its parent, an existing parent, no cycle, at most 30 ancestors), and the
// stored folders always satisfy those invariants. Fix aeb5000 (duplicate names, nesting limit).
func TestPropFolderSavesMatchModel(t *testing.T) {
	t.Parallel()
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	rnd := rand.New(rand.NewPCG(21, 22))
	have := map[string]folderRef{}
	var ids []string
	names := []string{"a", "b", " a ", "a/b", "", "  ", "c\\d", "x"}
	pick := func() string {
		if len(ids) == 0 || rnd.IntN(8) == 0 {
			return ""
		}
		return ids[rnd.IntN(len(ids))]
	}
	deepest := func() string {
		best, depth := "", -1
		for _, id := range ids {
			n := 0
			for p := have[id].parent; p != ""; p = have[p].parent {
				n++
			}
			if n > depth {
				best, depth = id, n
			}
		}
		return best
	}
	for step := range 1500 {
		var id, name, parent string
		switch r := rnd.IntN(10); {
		case r < 4: // new folder
			id, name, parent = ID(), names[rnd.IntN(len(names))], pick()
		case r < 6: // deep chain
			id, name, parent = ID(), fmt.Sprint("d", step), deepest()
		case r < 8 && len(ids) > 0: // move or rename an existing one
			id = ids[rnd.IntN(len(ids))]
			name, parent = have[id].name, pick()
			if rnd.IntN(2) == 0 {
				name = names[rnd.IntN(len(names))]
			}
			// Moving a folder with children under a deep one breaks the nesting limit for them
			// (TestPropFolderMoveKeepsNestingLimit, a counterexample): only leaves move here.
			for _, o := range have {
				if o.parent == id {
					parent = have[id].parent
					break
				}
			}
		case r < 9 && len(ids) > 0: // delete
			id = ids[rnd.IntN(len(ids))]
			hasChild := false
			for _, o := range have {
				hasChild = hasChild || o.parent == id
			}
			err := s.Delete("folder", id)
			if (err == nil) == hasChild {
				t.Fatalf("step %d: delete with children=%v: %v", step, hasChild, err)
			}
			if err == nil {
				delete(have, id)
				for i, x := range ids {
					if x == id {
						ids = append(ids[:i], ids[i+1:]...)
						break
					}
				}
			}
			checkFolderInvariants(t, s)
			continue
		default:
			id, name, parent = ID(), "missing-parent", ID()
		}
		n, want := folderModelOK(have, id, name, parent)
		err := s.SaveFolder(model.Folder{ID: id, Name: name, ParentID: parent})
		if (err == nil) != want {
			t.Fatalf("step %d: SaveFolder(%q, parent %q) = %v, model says ok=%v", step, name, parent, err, want)
		}
		if err == nil {
			if _, ok := have[id]; !ok {
				ids = append(ids, id)
			}
			have[id] = folderRef{n, parent}
		}
		checkFolderInvariants(t, s)
	}
}

// A tree already deeper than the limit (built by an older version, which checked only the moved
// folder, or pulled from another device) does not block renaming its folders: the subtree check is
// for moves, which can make it deeper.
func TestFolderRenameInATreeAlreadyTooDeep(t *testing.T) {
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	var chain []string
	parent := ""
	for i := range 34 {
		id := ID()
		if e := s.put("folder", id, model.Folder{ID: id, Name: fmt.Sprint("c", i), ParentID: parent}, nil); e != nil {
			t.Fatal(e)
		}
		chain, parent = append(chain, id), id
	}
	if e := s.SaveFolder(model.Folder{ID: chain[0], Name: "renamed"}); e != nil {
		t.Errorf("renaming the top of a too-deep tree: %v", e)
	}
	if e := s.SaveFolder(model.Folder{ID: chain[1], Name: "renamed", ParentID: chain[0]}); e != nil {
		t.Errorf("renaming a folder of a too-deep tree in place: %v", e)
	}
	other := ID()
	if e := s.SaveFolder(model.Folder{ID: other, Name: "other"}); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveFolder(model.Folder{ID: chain[0], Name: "renamed", ParentID: other}); e == nil {
		t.Errorf("moving a too-deep tree one level deeper was accepted")
	}
}

// No folder ever has more than 30 ancestors, moves included: a folder moved with its subfolders is
// refused when the deepest of them would go past the limit (where CopyHosts would then refuse them,
// "folder depth"), and accepted otherwise. Every target depth and subtree height around the limit.
func TestPropFolderMoveKeepsNestingLimit(t *testing.T) {
	rnd := rand.New(rand.NewPCG(31, 32))
	for range 40 {
		s, e := Open(":memory:")
		if e != nil {
			t.Fatal(e)
		}
		chain := make([]string, 31) // chain[i] has i ancestors
		parent := ""
		for i := range chain {
			id := ID()
			if e := s.SaveFolder(model.Folder{ID: id, Name: fmt.Sprint("c", i), ParentID: parent}); e != nil {
				t.Fatal(i, e)
			}
			chain[i], parent = id, id
		}
		height := rnd.IntN(8) // a separate subtree, height levels below its top, with a side branch
		top, p := "", ""
		for i := range height + 1 {
			id := ID()
			if e := s.SaveFolder(model.Folder{ID: id, Name: fmt.Sprint("s", i), ParentID: p}); e != nil {
				t.Fatal(e)
			}
			if top == "" {
				top = id
			} else if e := s.SaveFolder(model.Folder{ID: ID(), Name: "side", ParentID: p}); e != nil {
				t.Fatal(e)
			}
			p = id
		}
		at := 30 - height + rnd.IntN(5) - 2 // the target's ancestors, around the limit
		at = max(0, min(30, at))
		e = s.SaveFolder(model.Folder{ID: top, Name: "s0", ParentID: chain[at]})
		if want := at+1+height <= 30; (e == nil) != want {
			t.Fatalf("move of a subtree %d high under a folder with %d ancestors: %v, want ok=%v", height, at, e, want)
		}
		checkFolderInvariants(t, s)
		// A rename in place is never refused for depth.
		if e := s.SaveFolder(model.Folder{ID: chain[0], Name: "renamed"}); e != nil {
			t.Fatalf("renaming the top of a 30-deep chain: %v", e)
		}
		s.Close()
	}
}

// Concurrent saves of same-named folders in one parent: exactly one wins, every round. Fix aeb5000
// (the check and the write under one lock).
func TestPropConcurrentSameNameFoldersOneWins(t *testing.T) {
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	parent := ID()
	if e := s.SaveFolder(model.Folder{ID: parent, Name: "root"}); e != nil {
		t.Fatal(e)
	}
	for round := range 60 {
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := 0
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if s.SaveFolder(model.Folder{ID: ID(), Name: fmt.Sprint("n", round), ParentID: parent}) == nil {
					mu.Lock()
					won++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if won != 1 {
			t.Fatalf("round %d: %d same-named folders saved", round, won)
		}
	}
	checkFolderInvariants(t, s)
}

// A connection read while others write it always pairs its data with that same write's secret.
// Fix aeb5000 (secret snapshots: the record and its secret read under one lock).
func TestPropConnectionSecretSnapshot(t *testing.T) {
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	id := ID()
	write := func(i int) error {
		pw := fmt.Sprint("secret-", i)
		return s.SaveConnection(model.Connection{ID: id, Name: fmt.Sprint("v-", i), Host: "10.0.0.1", Port: 22, User: "u", Auth: "password"}, &pw)
	}
	if e := write(0); e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 1; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				write(w*1_000_000 + i)
			}
		}()
	}
	bad := ""
	for range 400 {
		c, e := s.Connection(id)
		if e != nil {
			bad = e.Error()
			break
		}
		if "secret-"+strings.TrimPrefix(c.Name, "v-") != c.Secret {
			bad = fmt.Sprintf("record %q with secret %q", c.Name, c.Secret)
			break
		}
	}
	close(stop)
	wg.Wait()
	if bad != "" {
		t.Fatal(bad)
	}
}

// ---------------------------------------------------------------------------------------------
// Sync records.

// tombstoneStore is a store holding a synced space with live records (with secrets) and a local
// host, so that "a tombstone of nothing changes nothing" is not checked against an empty store.
func tombstoneStore(tb testing.TB) (*Store, string) {
	s, e := Open(":memory:")
	if e != nil {
		tb.Fatal(e)
	}
	tb.Cleanup(func() { s.Close() })
	space := ID()
	if e := s.SetSyncSpaces([]syncapi.Space{{ID: space, Name: "space", Writable: true}}); e != nil {
		tb.Fatal(e)
	}
	fid := ID()
	if _, e := s.ApplySyncRecord(space, syncapi.Record{Kind: "folder", ID: fid, Revision: 3, Data: []byte(`{"id":"` + fid + `","name":"f"}`)}); e != nil {
		tb.Fatal(e)
	}
	for i := range 3 {
		id, pw := ID(), fmt.Sprint("pw", i)
		data := fmt.Sprintf(`{"id":%q,"name":"h%d","host":"10.0.0.1","port":22,"user":"root","auth":"password","folderId":%q}`, id, i, fid)
		if _, e := s.ApplySyncRecord(space, syncapi.Record{Kind: "connection", ID: id, Revision: int64(1 + i), Data: []byte(data), Secret: &pw}); e != nil {
			tb.Fatal(e)
		}
	}
	pw := "local"
	if e := s.SaveConnection(model.Connection{ID: ID(), Name: "l", Host: "10.0.0.2", Port: 22, User: "u", Auth: "password"}, &pw); e != nil {
		tb.Fatal(e)
	}
	return s, space
}

func storeState(s *Store) string {
	cs, _ := s.Connections()
	fs, _ := s.Folders()
	var b strings.Builder
	for _, c := range cs {
		full, e := s.Connection(c.ID)
		fmt.Fprintf(&b, "c %s %s %s %q %v\n", c.ID, c.Scope, c.Name, full.Secret, e)
	}
	for _, f := range fs {
		fmt.Fprintf(&b, "f %s %s %s\n", f.ID, f.Scope, f.Name)
	}
	fmt.Fprintf(&b, "secrets %d", s.SecretCount())
	return b.String()
}

// checkTombstoneOfUnknown: a tombstone of a record this device never held is taken without an error
// and changes nothing, leaves nothing pending, and the same tombstone again is still a no-op.
func checkTombstoneOfUnknown(t *testing.T, s *Store, space, kind string, rev int64) {
	t.Helper()
	before := storeState(s)
	r := syncapi.Record{Kind: kind, ID: ID(), Revision: rev, Deleted: true}
	for range 2 {
		res, e := s.ApplySyncRecord(space, r)
		if e != nil || res.Changed || res.ConflictCopy != "" || res.KeptLocal {
			t.Fatalf("tombstone of an unknown %s at revision %d: %+v %v", kind, rev, res, e)
		}
	}
	if after := storeState(s); after != before {
		t.Fatalf("a tombstone of nothing (%s, revision %d) changed the store:\n%s\n--- was ---\n%s", kind, rev, after, before)
	}
	if p, _ := s.SyncPendingChanges(space); len(p) != 0 {
		t.Fatalf("pending after a tombstone of nothing: %+v", p)
	}
}

// For every record kind and revisions 1 to 300, against a store holding records. Fix 9c273f0 (2.0
// rc3 failed every first sync of a space where anything had been deleted).
func TestPropTombstoneOfUnknownRecord(t *testing.T) {
	t.Parallel()
	s, space := tombstoneStore(t)
	for _, kind := range syncapi.Kinds {
		for rev := int64(1); rev <= 300; rev++ {
			checkTombstoneOfUnknown(t, s, space, kind, rev)
		}
	}
}

// The same, fuzzed over kinds and revisions (go test -fuzz=FuzzTombstoneOfUnknownRecord).
func FuzzTombstoneOfUnknownRecord(f *testing.F) {
	f.Add("connection", int64(1))
	f.Add("folder", int64(7))
	f.Add("key", int64(1<<40))
	s, space := tombstoneStore(f)
	f.Fuzz(func(t *testing.T, kind string, rev int64) {
		if !syncapi.ValidKind(kind) || rev < 1 {
			return
		}
		checkTombstoneOfUnknown(t, s, space, kind, rev)
	})
}

// ---------------------------------------------------------------------------------------------
// Opening databases.

// Open never changes a database that is not a NextShell 2 profile, and opens one that is (or an
// empty file). Over random application IDs, table counts and user versions.
func TestPropOpenLeavesForeignDatabasesAlone(t *testing.T) {
	rnd := rand.New(rand.NewPCG(23, 24))
	dir := t.TempDir()
	for i := range 30 {
		path := filepath.Join(dir, fmt.Sprint(i, ".db"))
		appID := []int{0, 0x4e534832, 0x1234, 1}[rnd.IntN(4)]
		tables := rnd.IntN(3)
		version := rnd.IntN(6)
		db, e := sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		db.SetMaxOpenConns(1)
		stmts := []string{fmt.Sprintf("PRAGMA application_id=%d", appID), fmt.Sprintf("PRAGMA user_version=%d", version)}
		for k := range tables {
			stmts = append(stmts, fmt.Sprintf("CREATE TABLE t%d(x)", k), fmt.Sprintf("INSERT INTO t%d VALUES(%d)", k, k))
		}
		for _, q := range stmts {
			if _, e := db.Exec(q); e != nil {
				t.Fatal(q, e)
			}
		}
		db.Close()
		raw, _ := os.ReadFile(path)
		sum := sha256.Sum256(raw)
		foreign := (tables > 0 && appID != 0x4e534832) || (appID != 0 && appID != 0x4e534832) || version > 3
		s, e := Open(path)
		if s != nil {
			s.Close()
		}
		if !foreign && e != nil {
			t.Fatalf("case %d (app %#x, %d tables, version %d): a NextShell profile or empty file refused: %v", i, appID, tables, version, e)
		}
		if foreign {
			if e == nil {
				t.Fatalf("case %d (app %#x, %d tables, version %d) opened", i, appID, tables, version)
			}
			raw2, _ := os.ReadFile(path)
			if sha256.Sum256(raw2) != sum {
				t.Fatalf("case %d (app %#x, %d tables, version %d): refused, but the file changed", i, appID, tables, version)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The device key.

type keyModel struct {
	t        *testing.T
	rnd      *rand.Rand
	path     string
	kc       *fakeKeys // this Mac's keychain
	st       *Store    // nil while closed
	secrets  map[string]string
	backups  [][]byte
	foreign  []byte
	wiped    bool // the keychain was lost (another Mac, a reset) and no backup restored since
	tried    bool // UseKeychain(true) was asked for at least once
	kcCalls0 int
}

// probe opens copies of the profile and the keychain: a healthy keychain, and one whose removal of
// the database copy fails, must both open it unless the keychain was lost.
func (m *keyModel) probe(why string) {
	t := m.t
	if m.wiped {
		return
	}
	for _, dropFails := range []bool{false, true} {
		dir := t.TempDir()
		cp := filepath.Join(dir, "p.db")
		raw, e := os.ReadFile(m.path)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(cp, raw, 0600); e != nil {
			t.Fatal(e)
		}
		kc := newKeys()
		for k, v := range m.kc.items {
			kc.items[k] = append([]byte(nil), v...)
		}
		if dropFails {
			dropKeyCopy = func(*Store) error { return errors.New("disk full") }
		}
		s, e := OpenWith(cp, kc)
		dropKeyCopy = (*Store).dropDatabaseKey
		if e != nil {
			t.Fatalf("after %s: the profile no longer opens (drop fails=%v): %v", why, dropFails, e)
		}
		m.checkSecrets(s, why+" (probe)")
		s.Close()
	}
}

func (m *keyModel) checkSecrets(s *Store, why string) {
	t := m.t
	for id, want := range m.secrets {
		c, e := s.Connection(id)
		if e != nil || c.Secret != want {
			t.Fatalf("after %s: secret of %s is %q (%v), want %q", why, id, c.Secret, e, want)
		}
	}
	switch s.KeyLocation() {
	case KeyInKeychain:
		fk, _ := s.keys.(*fakeKeys)
		if id, _, _ := s.setting("profile_id"); fk == nil || !bytes.Equal(fk.items[id], s.key) {
			t.Fatalf("after %s: key said to be in the keychain, which does not hold it", why)
		}
	case KeyInDatabase:
		if k, e := s.databaseKey(); e != nil || !bytes.Equal(k, s.key) {
			t.Fatalf("after %s: key said to be in the database, which does not hold it", why)
		}
	}
}

func (m *keyModel) open() {
	var keys KeyStore
	m.kc.loadErr, m.kc.saveErr, m.kc.saveDropsSilently = nil, nil, false
	switch m.rnd.IntN(6) {
	case 0:
		keys = nil // a system with no keychain
	case 1:
		m.kc.loadErr = errors.New("locked")
		keys = m.kc
	case 2:
		m.kc.saveErr = errors.New("denied")
		keys = m.kc
	case 3:
		m.kc.saveDropsSilently = true
		keys = m.kc
	default:
		keys = m.kc
	}
	if m.rnd.IntN(3) == 0 {
		dropKeyCopy = func(*Store) error { return errors.New("disk full") }
	}
	s, e := OpenWith(m.path, keys)
	dropKeyCopy = (*Store).dropDatabaseKey
	m.kc.loadErr, m.kc.saveErr, m.kc.saveDropsSilently = nil, nil, false
	if !m.tried && m.kc.calls != m.kcCalls0 {
		m.t.Fatalf("a profile that never chose the keychain called it (%d calls)", m.kc.calls-m.kcCalls0)
	}
	if e != nil {
		m.t.Logf("open refused: %v", e)
		return
	}
	m.st = s
	m.checkSecrets(s, "open")
}

func (m *keyModel) step(i int) {
	t := m.t
	if m.st != nil {
		switch r := m.rnd.IntN(10); {
		case r < 3:
			on := m.rnd.IntN(2) == 0
			if on {
				m.tried = true
			}
			m.kc.saveErr, m.kc.saveDropsSilently = nil, false
			switch m.rnd.IntN(4) {
			case 0:
				m.kc.saveErr = errors.New("denied")
			case 1:
				m.kc.saveDropsSilently = true
			}
			if m.rnd.IntN(3) == 0 {
				dropKeyCopy = func(*Store) error { return errors.New("disk full") }
			}
			e := m.st.UseKeychain(on)
			dropKeyCopy = (*Store).dropDatabaseKey
			m.kc.saveErr, m.kc.saveDropsSilently = nil, false
			t.Logf("%d: UseKeychain(%v): %v", i, on, e)
			if e == nil && m.st.keys != nil && (m.st.KeyLocation() == KeyInKeychain) != on {
				t.Fatalf("%d: UseKeychain(%v) succeeded, key in %s", i, on, m.st.KeyLocation())
			}
		case r < 5:
			id, pw := ID(), fmt.Sprint("pw-", i)
			if e := m.st.SaveConnection(model.Connection{ID: id, Name: "h", Host: "10.0.0.1", Port: 22, User: "u", Auth: "password"}, &pw); e != nil {
				t.Fatal(e)
			}
			m.secrets[id] = pw
		case r < 7:
			b, e := m.st.DeviceKeyBackup()
			if e != nil {
				t.Fatal(e)
			}
			m.backups = append(m.backups, b)
		default:
			m.st.Close()
			m.st = nil
			m.probe(fmt.Sprint("step ", i))
		}
		if m.st != nil {
			m.checkSecrets(m.st, fmt.Sprint("step ", i))
		}
		return
	}
	switch r := m.rnd.IntN(10); {
	case r < 6:
		m.open()
	case r < 7 && m.rnd.IntN(2) == 0:
		// What 2.0.0-rc3 left: the key in the keychain, no choice recorded.
		raw, e := openDB(m.path)
		if e != nil {
			t.Fatal(e)
		}
		if k, _ := raw.databaseKey(); k == nil {
			raw.db.Exec("DELETE FROM app_settings WHERE key=?", keyStoreSetting)
			t.Logf("%d: rc3 layout", i)
		}
		raw.Close()
		m.probe(fmt.Sprint("rc3 layout at step ", i))
	case r < 7:
		// Another Mac, or a reset login keychain.
		m.kc = newKeys()
		m.kcCalls0 = 0
		m.wiped = true
		t.Logf("%d: keychain lost", i)
	case r < 9:
		var keys KeyStore = m.kc
		if m.rnd.IntN(4) == 0 {
			keys = nil
		}
		before := len(m.kc.items)
		if e := RestoreDeviceKey(m.path, keys, m.foreign); e == nil {
			t.Fatalf("%d: another profile's backup was taken", i)
		}
		if len(m.kc.items) != before {
			t.Fatalf("%d: a refused backup changed the keychain", i)
		}
		if len(m.backups) > 0 {
			e := RestoreDeviceKey(m.path, keys, m.backups[m.rnd.IntN(len(m.backups))])
			t.Logf("%d: restore: %v", i, e)
			if e != nil {
				t.Fatalf("%d: this profile's own backup was refused: %v", i, e)
			}
			m.wiped = false // in the keychain, or in the database to move there on the next open
		}
		m.probe(fmt.Sprint("restore at step ", i))
	default:
		m.probe(fmt.Sprint("step ", i))
	}
}

// Whatever the user and the keychain do (moving the key in and out with a keychain that refuses,
// says yes and keeps nothing, or does not answer; removal of the database copy failing; another Mac;
// restoring backups, its own or another profile's), every open that succeeds reads every saved
// secret, the key is where KeyLocation says, a profile that never chose the keychain never calls it,
// another profile's backup is never taken, a profile rc3 moved comes back, and unless the keychain itself was lost (and no backup
// restored) the profile always opens with a healthy keychain. Fixes 7e4e000 (rc3 moved keys without
// asking; a failed removal of the database copy kept the profile closed; a backup must open the
// profile's secrets).
func TestPropDeviceKeyNeverLost(t *testing.T) {
	t.Cleanup(func() { dropKeyCopy = (*Store).dropDatabaseKey })
	other, _ := legacyProfile(t)
	o, e := Open(other)
	if e != nil {
		t.Fatal(e)
	}
	foreign, _ := o.DeviceKeyBackup()
	o.Close()
	for seed := uint64(1); seed <= 24; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			path, _ := legacyProfile(t)
			s, _ := Open(path)
			cs, _ := s.Connections()
			c, _ := s.Connection(cs[0].ID)
			s.Close()
			m := &keyModel{t: t, rnd: rand.New(rand.NewPCG(seed, 25)), path: path, kc: newKeys(),
				secrets: map[string]string{c.ID: c.Secret}, foreign: foreign}
			for i := range 50 {
				m.step(i)
			}
			if m.st != nil {
				m.st.Close()
				m.st = nil
			}
			m.probe("the end")
		})
	}
}
