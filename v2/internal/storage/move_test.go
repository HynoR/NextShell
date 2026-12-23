package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

func fileStore(t *testing.T) *Store {
	t.Helper()
	s, e := Open(filepath.Join(t.TempDir(), "p.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must(t *testing.T, es ...error) {
	t.Helper()
	for _, e := range es {
		if e != nil {
			t.Fatal(e)
		}
	}
}

func saveHostIn(t *testing.T, s *Store, c model.Connection, secret string) model.Connection {
	t.Helper()
	c.ID = ID()
	if c.Host == "" {
		c.Host = "10.0.0.1"
	}
	c.Port, c.User = 22, "root"
	if c.Auth == "" {
		c.Auth = "password"
	}
	must(t, s.SaveConnection(c, &secret))
	return c
}

func inScope(t *testing.T, s *Store, scope string) (hosts map[string]model.Connection, folders map[string]model.Folder) {
	t.Helper()
	cs, e := s.Connections()
	must(t, e)
	fs, e := s.Folders()
	must(t, e)
	hosts, folders = map[string]model.Connection{}, map[string]model.Folder{}
	for _, c := range cs {
		if c.ScopeID() == scope {
			hosts[c.Name] = c
		}
	}
	for _, f := range fs {
		if f.ScopeID() == scope {
			folders[f.Name] = f
		}
	}
	return hosts, folders
}

// The size of the profile this was written for: one transaction, every field kept.
func TestMoveToScopeTakesALargeTreeWhole(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	b := Bundle{}
	for i := range 379 {
		f := model.Folder{ID: ID(), Name: fmt.Sprintf("f%03d", i), SortIndex: 379 - i}
		if i%5 == 4 {
			f.ParentID = b.Folders[i-1].ID
		}
		b.Folders = append(b.Folders, f)
	}
	key := model.Key{ID: ID(), Name: "k", Private: "PRIVATE", Passphrase: "pp"}
	b.Keys = []model.Key{key}
	for i := range 1097 {
		c := model.Connection{ID: ID(), Name: fmt.Sprintf("h%04d", i), Host: "10.0.0.1", Port: 22, User: "root", Auth: "password", Encoding: "gbk",
			Secret: fmt.Sprintf("pw%d", i), FolderID: b.Folders[i%378].ID, Favorite: i%7 == 0, Fingerprint: fmt.Sprintf("SHA256:%d", i), Notes: "备注"}
		if i%10 == 0 {
			c.Auth, c.KeyID = "key", key.ID
		}
		b.Connections = append(b.Connections, c)
	}
	must(t, s.ApplyBundle(b))
	before, foldersBefore := inScope(t, s, model.LocalScope)
	var tops []string
	for _, f := range b.Folders {
		if f.ParentID == "" {
			tops = append(tops, f.ID)
		}
	}
	m, e := s.MoveToScope(space, "", nil, tops)
	must(t, e)
	if m.Hosts != 1097 || m.Folders != 379 || m.Merged != 0 || len(m.IDs) != 1097+379+1 {
		t.Fatalf("%d hosts, %d folders, %d merged, %d ids", m.Hosts, m.Folders, m.Merged, len(m.IDs))
	}
	if hosts, folders := inScope(t, s, model.LocalScope); len(hosts)+len(folders) != 0 {
		t.Fatal("left behind", len(hosts), len(folders))
	}
	hosts, folders := inScope(t, s, space)
	for name, f := range foldersBefore {
		got := folders[name]
		if got.ID != m.IDs[f.ID] || got.ID == f.ID || got.ParentID != m.IDs[f.ParentID] || got.SortIndex != f.SortIndex {
			t.Fatalf("folder %+v became %+v", f, got)
		}
	}
	for name, c := range before {
		got, e := s.Connection(m.IDs[c.ID])
		must(t, e)
		want := c
		want.ID, want.FolderID, want.KeyID, want.Meta, want.Secret = got.ID, m.IDs[c.FolderID], m.IDs[c.KeyID], got.Meta, got.Secret
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) || got.CreatedAt != c.CreatedAt || hosts[name].ID != got.ID {
			t.Fatalf("host\n%+v became\n%+v", want, got)
		}
		if got.Secret != "pw"+strings.TrimLeft(name[1:4], "0")+name[4:] {
			t.Fatal("password", name, got.Secret)
		}
	}
	if k, e := s.Key(m.IDs[key.ID]); e != nil || k.Private != "PRIVATE" || k.Passphrase != "pp" {
		t.Fatal("key", k, e)
	}
	if _, e := s.Key(key.ID); e == nil {
		t.Fatal("the key stayed though all its hosts moved")
	}
	// 1097 + 379 + 1 writes; nothing in the space was deleted.
	if p, e := s.SyncPendingChanges(space); e != nil || len(p) != 1477 {
		t.Fatal("pending", len(p), e)
	}
}

// A key, credential or proxy something left behind still uses stays, and the destination gets one copy
// however many moves need it. The last move takes the rest along.
func TestMoveToScopeSplitsWhatHostsShare(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	key := model.Key{ID: ID(), Name: "k", Private: "PRIVATE"}
	must(t, s.SaveKey(key))
	cr := model.Credential{ID: ID(), Name: "ops", User: "ops", Auth: "key", KeyID: key.ID}
	must(t, s.SaveCredential(cr, nil))
	proxy := model.Proxy{ID: ID(), Name: "p", Kind: "socks5", Host: "127.0.0.1", Port: 1080}
	pw := "proxy-pw"
	must(t, s.SaveProxy(proxy, &pw))
	var hosts []model.Connection
	for i := range 3 {
		hosts = append(hosts, saveHostIn(t, s, model.Connection{Name: fmt.Sprint("h", i), CredentialID: cr.ID, ProxyID: proxy.ID}, "x"))
	}
	count := func(scope string) (n [3]int) {
		ks, _ := s.Keys()
		crs, _ := s.Credentials()
		ps, _ := s.Proxies()
		for _, v := range ks {
			if v.ScopeID() == scope {
				n[0]++
			}
		}
		for _, v := range crs {
			if v.ScopeID() == scope {
				n[1]++
			}
		}
		for _, v := range ps {
			if v.ScopeID() == scope {
				n[2]++
			}
		}
		return n
	}
	for i, h := range hosts {
		m, e := s.MoveToScope(space, "", []string{h.ID}, nil)
		must(t, e)
		left := [3]int{1, 1, 1}
		if i == 2 {
			left = [3]int{}
		}
		if count(model.LocalScope) != left || count(space) != [3]int{1, 1, 1} {
			t.Fatalf("after move %d: %v here, %v in the space", i, count(model.LocalScope), count(space))
		}
		if _, gone := m.IDs[key.ID]; gone != (i == 2) {
			t.Fatal("the key's new ID is told only when it moved")
		}
		got, e := s.Connection(m.IDs[h.ID])
		must(t, e)
		c, e := s.Credential(got.CredentialID)
		must(t, e)
		k, e := s.Key(c.KeyID)
		must(t, e)
		p, e := s.Proxy(got.ProxyID)
		must(t, e)
		if c.ScopeID() != space || k.ScopeID() != space || k.Private != "PRIVATE" || p.ScopeID() != space || p.Password != pw {
			t.Fatalf("%+v %+v %+v", c, k, p)
		}
	}
}

// A folder whose name is taken merges with the one there, at every level; hosts dropped alone land where
// they were dropped; a host in the recycle bin stays with what it needs.
func TestMoveToScopeMergesFoldersAndLeavesTheRecycleBin(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	meta := model.Meta{Scope: space}
	there := model.Folder{ID: ID(), Name: "生产", Meta: meta}
	thereSub := model.Folder{ID: ID(), Name: "web", ParentID: there.ID, Meta: meta}
	here := model.Folder{ID: ID(), Name: "生产"}
	hereSub := model.Folder{ID: ID(), Name: "web", ParentID: here.ID}
	empty := model.Folder{ID: ID(), Name: "空", ParentID: here.ID}
	must(t, s.SaveFolder(there), s.SaveFolder(thereSub), s.SaveFolder(here), s.SaveFolder(hereSub), s.SaveFolder(empty))
	key := model.Key{ID: ID(), Name: "k", Private: "PRIVATE"}
	must(t, s.SaveKey(key))
	saveHostIn(t, s, model.Connection{Name: "a", FolderID: thereSub.ID, Meta: meta}, "")
	b := saveHostIn(t, s, model.Connection{Name: "b", FolderID: hereSub.ID, Auth: "key", KeyID: key.ID}, "")
	trashed := saveHostIn(t, s, model.Connection{Name: "t", FolderID: hereSub.ID, Auth: "key", KeyID: key.ID, Deleted: true}, "")
	m, e := s.MoveToScope(space, "", nil, []string{hereSub.ID, here.ID}) // a folder inside another given goes with it
	must(t, e)
	hosts, folders := inScope(t, s, space)
	if len(folders) != 3 || m.IDs[here.ID] != there.ID || m.IDs[hereSub.ID] != thereSub.ID || hosts["b"].FolderID != thereSub.ID || folders["空"].ParentID != there.ID || m.Hosts != 1 {
		t.Fatalf("%+v %+v %+v", folders, hosts, m)
	}
	local, left := inScope(t, s, model.LocalScope)
	if t2 := local["t"]; len(left) != 0 || t2.ID != trashed.ID || t2.FolderID != "" || !t2.Deleted || t2.KeyID != key.ID {
		t.Fatalf("recycle bin: %+v, folders %+v", t2, left)
	}
	// A host alone, into a folder of this device.
	dst := model.Folder{ID: ID(), Name: "dst"}
	must(t, s.SaveFolder(dst))
	if _, e = s.MoveToScope(model.LocalScope, dst.ID, []string{m.IDs[b.ID]}, nil); e != nil {
		t.Fatal(e)
	}
	local, left = inScope(t, s, model.LocalScope)
	if local["b"].FolderID != dst.ID || len(left) != 1 || local["b"].KeyID != key.ID {
		t.Fatalf("%+v %+v", local["b"], left)
	}
	// The same host at both ends is one host, and says so.
	c := saveHostIn(t, s, model.Connection{Name: "same"}, "pw")
	must(t, s.CopyHosts(space, []string{c.ID}))
	m, e = s.MoveToScope(space, "", []string{c.ID}, nil)
	if hosts, _ = inScope(t, s, space); e != nil || m.Merged != 1 || hosts["same"].ID != m.IDs[c.ID] {
		t.Fatalf("%+v %v", m, e)
	}
}

// Whatever fails, nothing moved; and the reasons are in Chinese.
func TestMoveToScopeIsAllOrNothing(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	f := model.Folder{ID: ID(), Name: "f"}
	must(t, s.SaveFolder(f))
	a := saveHostIn(t, s, model.Connection{Name: "a", FolderID: f.ID}, "pw")
	b := saveHostIn(t, s, model.Connection{Name: "b", FolderID: f.ID}, "pw")
	dump := func() string {
		var out string
		for _, table := range []string{"resources", "deletions"} {
			rows, e := queryAll(s.db, func(r *sql.Rows) (string, error) {
				var k, id, v string
				e := r.Scan(&k, &id, &v)
				return k + id + v, e
			}, "SELECT kind,id,data FROM "+table+" ORDER BY kind,id")
			must(t, e)
			out += strings.Join(rows, "\n")
		}
		return out
	}
	before := dump()
	refused := func(what string, e error) {
		t.Helper()
		if e == nil || !strings.ContainsAny(e.Error()[:3], "移所目文此复") {
			t.Fatal(what, e)
		}
		if dump() != before {
			t.Fatal(what, "changed something")
		}
	}
	_, e := s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON resources WHEN json_extract(NEW.data,'$.name')='b' BEGIN SELECT RAISE(ABORT,'boom'); END")
	must(t, e)
	_, e = s.MoveToScope(space, "", nil, []string{f.ID})
	refused("a failed write", e)
	refused("a failed copy", s.CopyHosts(space, []string{a.ID, b.ID}))
	s.db.Exec("DROP TRIGGER fail")
	s.db.Exec("CREATE TRIGGER fail BEFORE DELETE ON resources BEGIN SELECT RAISE(ABORT,'boom'); END")
	_, e = s.MoveToScope(space, "", nil, []string{f.ID})
	refused("a failed removal", e)
	s.db.Exec("DROP TRIGGER fail")
	_, e = s.MoveToScope(space, "", []string{a.ID, ID()}, nil)
	refused("a host that is gone", e)
	_, e = s.MoveToScope(space, ID(), []string{a.ID}, nil)
	refused("a folder that is gone", e)
	_, e = s.MoveToScope(ID(), "", []string{a.ID}, nil)
	refused("a space that is gone", e)
	// No backup, no move.
	dir := filepath.Dir(s.path)
	must(t, os.Mkdir(s.path+backupMark+"tmp", 0700), os.WriteFile(s.path+backupMark+"tmp/x", nil, 0600))
	_, e = s.MoveToScope(space, "", []string{a.ID}, nil)
	refused("a failed backup", e)
	must(t, os.RemoveAll(s.path+backupMark+"tmp"))
	// Read-only spaces neither take nor give.
	must(t, s.SetSyncSpaces([]syncapi.Space{{ID: space, Name: "s"}}))
	before = dump()
	_, e = s.MoveToScope(space, "", []string{a.ID}, nil)
	refused("into a read-only space", e)
	must(t, s.SetSyncSpaces([]syncapi.Space{{ID: space, Name: "s", Writable: true}}))
	m, e := s.MoveToScope(space, "", []string{a.ID}, nil)
	must(t, e)
	_, e = s.db.Exec("UPDATE resources SET sync_dirty=0; UPDATE sync_spaces SET writable=0")
	must(t, e)
	before = dump()
	_, e = s.MoveToScope(model.LocalScope, "", []string{m.IDs[a.ID]}, nil)
	refused("out of a read-only space", e)
	if files, _ := os.ReadDir(dir); len(files) == 0 {
		t.Fatal("no files")
	}
}

func TestMoveBacksUpAndKeepsThree(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	must(t, s.SaveSyncAccount(SyncAccount{Server: "https://x"}, "TOKEN"))
	h := saveHostIn(t, s, model.Connection{Name: "h"}, "pw")
	id, to := h.ID, space
	for i := range 5 {
		m, e := s.MoveToScope(to, "", []string{id}, nil)
		must(t, e)
		id = m.IDs[id]
		if to = model.LocalScope; i%2 == 1 {
			to = space
		}
	}
	names := s.backups()
	if len(names) != keepBackups {
		t.Fatal(names)
	}
	last := names[2]
	if fi, e := os.Stat(last); e != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatal(fi, e)
	}
	// Each opens as the profile it was; the last is from before the fifth move, with the host here.
	open := func(name string) *Store {
		b, e := Open(name)
		must(t, e)
		t.Cleanup(func() { b.Close() })
		return b
	}
	b := open(last)
	hosts, _ := inScope(t, b, model.LocalScope)
	if c, e := b.Connection(hosts["h"].ID); e != nil || c.Secret != "pw" {
		t.Fatal(c, e)
	}
	// Signed out, no backup holds what the profile gave up.
	if _, e := s.SignOutSync(false); e != nil {
		t.Fatal(e)
	}
	for _, name := range s.backups() {
		b := open(name)
		if _, _, ok, _ := b.SyncAccount(); ok {
			t.Fatal("the account is still in", name)
		}
		if sp, _ := b.SyncSpaces(); len(sp) != 0 {
			t.Fatal("a space is still in", name)
		}
		cs, _ := b.Connections()
		for _, c := range cs {
			if c.ScopeID() != model.LocalScope {
				t.Fatal("a space's host is still in", name)
			}
		}
		if b.SecretCount() != len(cs) {
			t.Fatal("secrets", b.SecretCount())
		}
	}
	m, _ := Open(":memory:")
	defer m.Close()
	if e := m.backup(); e != nil || m.backups() != nil {
		t.Fatal("a database in memory was backed up", e)
	}
}

// Signing out with a copy turns the personal space into local records, merged with those here, and
// nothing else; what is already here is not doubled.
func TestSignOutKeepsThePersonalSpace(t *testing.T) {
	s := fileStore(t)
	personal, shared := ID(), ID()
	signIn := func() {
		must(t, s.SetSyncSpaces([]syncapi.Space{{ID: personal, Name: "p", Personal: true, Writable: true}, {ID: shared, Name: "运维", Writable: true}}),
			s.SaveSyncAccount(SyncAccount{Server: "https://x"}, "TOKEN"))
	}
	signIn()
	here := model.Folder{ID: ID(), Name: "生产"}
	must(t, s.SaveFolder(here))
	fill := func() {
		meta := model.Meta{Scope: personal}
		f := model.Folder{ID: ID(), Name: "生产", Meta: meta}
		k := model.Key{ID: ID(), Name: "k", Private: "PRIVATE", Meta: meta}
		must(t, s.SaveFolder(f), s.SaveKey(k), s.SaveCommand(model.Command{ID: ID(), Name: "片段", Text: "ls", Meta: meta}))
		saveHostIn(t, s, model.Connection{Name: "a", FolderID: f.ID, Auth: "key", KeyID: k.ID, Meta: meta}, "")
		saveHostIn(t, s, model.Connection{Name: "t", FolderID: f.ID, Deleted: true, Meta: meta}, "pw")
		saveHostIn(t, s, model.Connection{Name: "theirs", Meta: model.Meta{Scope: shared}}, "pw")
	}
	for range 2 {
		fill()
		m, e := s.SignOutSync(true)
		must(t, e)
		if m.Hosts != 2 {
			t.Fatal(m)
		}
		all, _ := s.Connections()
		hosts, folders := inScope(t, s, model.LocalScope)
		cmds, _ := s.Commands()
		keys, _ := s.Keys()
		if len(all) != 2 || len(folders) != 1 || hosts["a"].FolderID != here.ID || !hosts["t"].Deleted || len(cmds) != 1 || len(keys) != 1 || hosts["a"].KeyID != keys[0].ID {
			t.Fatalf("%+v\n%+v\n%+v %+v", all, folders, cmds, keys)
		}
		if _, _, ok, _ := s.SyncAccount(); ok {
			t.Fatal("still signed in")
		}
		signIn()
	}
}

// A command moves as a host does: a new ID, pushed as a creation where it goes and a deletion where it was.
func TestMoveCommand(t *testing.T) {
	s := fileStore(t)
	space := makeSpace(t, s)
	cr := false
	c := model.Command{ID: ID(), Name: "重启", Group: "Web", Description: "d", Text: "systemctl restart nginx", AppendCR: &cr}
	must(t, s.SaveCommand(c))
	one := func(id, scope string) {
		t.Helper()
		cs, e := s.Commands()
		must(t, e)
		if len(cs) != 1 || cs[0].ID != id || cs[0].ScopeID() != scope || cs[0].Text != c.Text || cs[0].Group != c.Group || cs[0].Description != c.Description || cs[0].AppendCR == nil || *cs[0].AppendCR {
			t.Fatalf("%+v", cs)
		}
	}
	in, e := s.MoveCommand(space, c.ID)
	must(t, e)
	if in == c.ID || len(s.backups()) != 1 {
		t.Fatal("the ID was kept, or no backup made", in, s.backups())
	}
	one(in, space)
	if p, e := s.SyncPendingChanges(space); e != nil || len(p) != 1 || p[0].Kind != "command" || p[0].ID != in || p[0].Deleted {
		t.Fatalf("%+v %v", p, e)
	}
	_, e = s.db.Exec("UPDATE resources SET sync_dirty=0,sync_rev=1") // the server has it
	must(t, e)

	// Read-only spaces do not give, and nothing is left half done.
	_, e = s.db.Exec("UPDATE sync_spaces SET writable=0")
	must(t, e)
	if id, e := s.MoveCommand(model.LocalScope, in); e == nil || id != "" {
		t.Fatal("moved out of a read-only space", id)
	}
	one(in, space)
	_, e = s.db.Exec("UPDATE sync_spaces SET writable=1")
	must(t, e)

	out, e := s.MoveCommand(model.LocalScope, in)
	must(t, e)
	one(out, model.LocalScope)
	if p, e := s.SyncPendingChanges(space); e != nil || len(p) != 1 || p[0].ID != in || !p[0].Deleted {
		t.Fatalf("%+v %v", p, e)
	}
	if id, e := s.MoveCommand(space, in); e != errMoveStale || id != "" {
		t.Fatal("moved a command that is gone", id, e)
	}
}
