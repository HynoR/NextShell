package syncengine_test

// Property tests: random operation sequences across several devices of one account (and an owner
// and a viewer of shared spaces), with the server losing replies, requests and pages, collecting
// tombstones and running a push concurrently with another device's sync. Each checks the general
// rule a past fix restored, against a small reference model, rather than the single case of its
// regression test.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncengine"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// faultServer serves syncref with faults switched on by the tests.
type faultServer struct {
	s       *syncref.Server
	url     string
	limit   int                    // forced /changes page size; 0 keeps the server's
	lose    atomic.Value           // "reply" or "request": what happens to the next push
	failNth atomic.Int32           // >0: the Nth /changes request from now answers 502
	hook    atomic.Pointer[func()] // runs once when the next push arrives, before it is served
	broken  atomic.Value           // a space ID whose every request answers 502
}

func newFaultServer(t *testing.T, limit int) *faultServer {
	t.Helper()
	f := &faultServer{s: syncref.New(), limit: limit}
	f.s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	f.s.AddAccount("bob", "bob-pw", syncapi.RoleAdmin)
	f.lose.Store("")
	f.broken.Store("")
	ts := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(ts.Close)
	f.url = ts.URL
	return f
}

func (f *faultServer) serve(w http.ResponseWriter, r *http.Request) {
	if id := f.broken.Load().(string); id != "" && strings.Contains(r.URL.Path, "/spaces/"+id+"/") {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/changes") {
		if f.failNth.Load() > 0 && f.failNth.Add(-1) == 0 {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if f.limit > 0 {
			q := r.URL.Query()
			q.Set("limit", strconv.Itoa(f.limit))
			r.URL.RawQuery = q.Encode()
		}
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/records") {
		if h := f.hook.Swap(nil); h != nil {
			(*h)()
		}
		switch f.lose.Swap("") {
		case "reply":
			f.s.ServeHTTP(httptest.NewRecorder(), r)
			fallthrough
		case "request":
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
	}
	f.s.ServeHTTP(w, r)
}

func (f *faultServer) disarm() {
	f.lose.Store("")
	f.failNth.Store(0)
	f.hook.Store(nil)
	f.broken.Store("")
}

// ---------------------------------------------------------------------------------------------
// Shared checks.

// danglingRefs lists the live records of st whose folder reference names nothing.
func danglingRefs(st *storage.Store) []string {
	folders, _ := st.Folders()
	have := map[string]bool{}
	for _, f := range folders {
		have[f.ID] = true
	}
	var bad []string
	cs, _ := st.Connections()
	for _, c := range cs {
		if c.FolderID != "" && !have[c.FolderID] {
			bad = append(bad, "connection "+c.ID+" -> folder "+c.FolderID)
		}
	}
	for _, f := range folders {
		if f.ParentID != "" && !have[f.ParentID] {
			bad = append(bad, "folder "+f.ID+" -> folder "+f.ParentID)
		}
	}
	return bad
}

// snapshot is every record of st's synced spaces, one line each, sorted.
func snapshot(st *storage.Store) []string {
	var out []string
	cs, _ := st.Connections()
	for _, c := range cs {
		if c.Scope != model.LocalScope {
			out = append(out, fmt.Sprintf("c %s %s %q %s %d %s", c.Scope, c.ID, c.Name, c.Host, c.Port, c.FolderID))
		}
	}
	fs, _ := st.Folders()
	for _, f := range fs {
		if f.Scope != model.LocalScope {
			out = append(out, fmt.Sprintf("f %s %s %q %s", f.Scope, f.ID, f.Name, f.ParentID))
		}
	}
	sort.Strings(out)
	return out
}

func totalPending(t *testing.T, st *storage.Store) int {
	t.Helper()
	ss, _ := st.SyncSpaces()
	n := 0
	for _, s := range ss {
		p, e := st.SyncPendingChanges(s.ID)
		if e != nil {
			t.Fatal(e)
		}
		n += len(p)
	}
	return n
}

// pendingNames maps each connection with a pending write to the name it writes.
func pendingNames(t *testing.T, st *storage.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	ss, _ := st.SyncSpaces()
	for _, s := range ss {
		p, e := st.SyncPendingChanges(s.ID)
		if e != nil {
			t.Fatal(e)
		}
		for _, c := range p {
			var v struct{ Name string }
			if c.Kind == "connection" && !c.Deleted && json.Unmarshal(c.Data, &v) == nil {
				out[c.ID] = v.Name
			}
		}
	}
	return out
}

func holds(st *storage.Store, kind, id string) bool {
	var e error
	if kind == "folder" {
		fs, _ := st.Folders()
		for _, f := range fs {
			if f.ID == id {
				return true
			}
		}
		return false
	}
	_, e = st.Connection(id)
	return e == nil
}

// ---------------------------------------------------------------------------------------------
// Model test 1: several devices of one account.

type acctModel struct {
	t     *testing.T
	f     *faultServer
	rnd   *rand.Rand
	devs  []*device
	clock int
	// Per device: when its last successful Sync started (-1: none), what it saved or deleted since
	// then ("kind:id"), when each of its saves last reached the server, when anything of it last
	// did, and its stored cursors.
	lastSync []int
	pending  []map[string]string // "kind:id" -> "save" or "delete"
	pub      []map[string]int
	pubAny   []int
	cursors  []map[string]int64
	// last is what last happened to a record anywhere: "save", "delete", or "delete!" for a deletion
	// no other device could have known to overrule (it had seen every write to it, none pending).
	last  map[string]string
	joins int
	// everDeleted holds every record deleted on any device at any time.
	everDeleted map[string]bool
	// ambiguous maps a record written in a push whose reply was lost to its device, until that device
	// syncs: a deletion elsewhere does not stand against an edit, nor against a create edited again
	// since it was sent. The writing device's own deletion does (TestPropLostEditReplyThenDeleted). A
	// create not edited since is no local edit: a deletion elsewhere removes it
	// (TestPropLostCreateReplyThenDeletedElsewhere).
	ambiguous map[string]ambiguity
	// wrote holds the names each device wrote itself (a pending record may carry a name a merge
	// took from the server, which a later server edit may replace).
	wrote []map[string]bool
	// collected are records deleted somewhere before a tombstone collection. The model never writes
	// them, or refers to them, afterwards: such a write re-creates the record at revision 1, which a
	// deletion still pending elsewhere at base revision 1 cannot tell from the original and removes
	// (revisions restart after collection; a protocol limit, not a client bug). The single re-creation
	// paths are covered by TestPropCollectedTombstoneOfAReferencedFolder and
	// TestPropRecreatedAfterCollectionIsIgnored.
	collected map[string]bool
}

type ambiguity struct {
	dev    int
	create bool
	name   string // the name sent
	edited bool   // written again on dev since
}

// sentCreate: k is a create dev sent, reply lost, not edited since.
func (m *acctModel) sentCreate(dev int, k string) bool {
	a, ok := m.ambiguous[k]
	return ok && a.dev == dev && a.create && !a.edited
}

func (m *acctModel) tick() int { m.clock++; return m.clock }

func (m *acctModel) addDevice() int {
	m.devs = append(m.devs, newDevice(m.t, m.f.url, "alice"))
	m.lastSync = append(m.lastSync, -1)
	m.pending = append(m.pending, map[string]string{})
	m.pub = append(m.pub, map[string]int{})
	m.pubAny = append(m.pubAny, -1)
	m.cursors = append(m.cursors, map[string]int64{})
	m.wrote = append(m.wrote, map[string]bool{})
	return len(m.devs) - 1
}

func (m *acctModel) syncSpaces(d int) []storage.SyncSpace {
	ss, _ := m.devs[d].st.SyncSpaces()
	return ss
}

// conns and folders are sorted by name (IDs are random UUIDs): a seed picks the same records each run.
func (m *acctModel) conns(d int) []model.Connection {
	cs, _ := m.devs[d].st.Connections()
	var out []model.Connection
	for _, c := range cs {
		if c.Scope != model.LocalScope && !m.collected[c.ID] {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *acctModel) folders(d int, scope string) []model.Folder {
	fs, _ := m.devs[d].st.Folders()
	var out []model.Folder
	for _, f := range fs {
		if f.Scope != model.LocalScope && (scope == "" || f.Scope == scope) && !m.collected[f.ID] {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *acctModel) saved(d int, kind, id, ref string) {
	// A write referring to a deleted folder keeps that folder (the in-use rule): it is a write of it.
	if fk := "folder:" + ref; ref != "" && m.last[fk] == "delete!" {
		m.last[fk] = "delete"
	}
	k := kind + ":" + id
	if a, ok := m.ambiguous[k]; ok && a.dev == d {
		a.edited = true
		m.ambiguous[k] = a
	}
	m.pending[d][k] = "save"
	m.last[k] = "save"
}

// certainDelete: no other device has an unacknowledged write of it, and d has synced since every
// acknowledged one. For a folder every record counts (a host moved into it keeps it).
func (m *acctModel) certainDelete(d int, kind, id string) bool {
	k := kind + ":" + id
	// The writing device deleting its own unacknowledged write: 9c273f0 fixed it for a create,
	// TestPropLostEditReplyThenDeleted for an edit.
	if a, ok := m.ambiguous[k]; ok && !(a.dev == d || a.create && !a.edited) {
		return false
	}
	for e := range m.devs {
		if e == d {
			continue
		}
		if kind == "folder" {
			if len(m.pending[e]) > 0 || m.pubAny[e] >= m.lastSync[d] {
				return false
			}
			continue
		}
		if m.pending[e][k] != "" && !m.sentCreate(e, k) {
			return false
		}

		if at, ok := m.pub[e][k]; ok && at >= m.lastSync[d] {
			return false
		}
	}
	return true
}

func (m *acctModel) deleted(d int, kind, id string) {
	k := kind + ":" + id
	if m.certainDelete(d, kind, id) {
		m.last[k] = "delete!"
	} else {
		m.last[k] = "delete"
	}
	m.pending[d][k] = "delete"
	m.everDeleted[k] = true
}

func (m *acctModel) opCreateConn(d int) {
	ss := m.syncSpaces(d)
	if len(ss) == 0 {
		return
	}
	sp := ss[m.rnd.IntN(len(ss))]
	name := fmt.Sprintf("n%d", m.tick())
	c := newConn(sp.ID, name)
	if fs := m.folders(d, sp.ID); len(fs) > 0 && m.rnd.IntN(2) == 0 {
		c.FolderID = fs[m.rnd.IntN(len(fs))].ID
	}
	if e := m.devs[d].st.SaveConnection(c, nil); e != nil {
		m.t.Errorf("create: %v", e)
		return
	}
	m.saved(d, "connection", c.ID, c.FolderID)
	m.wrote[d][name] = true
	m.t.Logf("%d: dev%d create %s %s folder=%s", m.clock, d, name, c.ID[:8], short(c.FolderID))
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (m *acctModel) opEditConn(d int) {
	cs := m.conns(d)
	if len(cs) == 0 {
		return
	}
	c := cs[m.rnd.IntN(len(cs))]
	name := fmt.Sprintf("n%d", m.tick())
	m.t.Logf("%d: dev%d edits %q", m.clock, d, c.Name)
	c.Name, c.Port = name, 1+m.rnd.IntN(60000)
	if m.rnd.IntN(3) == 0 || m.collected[c.FolderID] {
		c.FolderID = ""
		if fs := m.folders(d, c.Scope); len(fs) > 0 && m.rnd.IntN(2) == 0 {
			c.FolderID = fs[m.rnd.IntN(len(fs))].ID
		}
	}
	if e := m.devs[d].st.SaveConnection(c, nil); e != nil {
		m.t.Errorf("edit: %v", e)
		return
	}
	m.saved(d, "connection", c.ID, c.FolderID)
	m.wrote[d][name] = true
	m.t.Logf("%d: dev%d edit %s -> %s folder=%s", m.clock, d, c.ID[:8], name, short(c.FolderID))
}

func (m *acctModel) opDeleteConn(d int) {
	cs := m.conns(d)
	if len(cs) == 0 {
		return
	}
	c := cs[m.rnd.IntN(len(cs))]
	m.tick()
	if e := m.devs[d].st.Delete("connection", c.ID); e != nil {
		m.t.Errorf("delete: %v", e)
		return
	}
	m.deleted(d, "connection", c.ID)
	m.t.Logf("%d: dev%d delete %s %s", m.clock, d, c.ID[:8], m.last["connection:"+c.ID])
}

func (m *acctModel) opCreateFolder(d int) {
	ss := m.syncSpaces(d)
	if len(ss) == 0 {
		return
	}
	sp := ss[m.rnd.IntN(len(ss))]
	f := model.Folder{ID: storage.ID(), Name: fmt.Sprintf("f%d", m.tick()), Meta: model.Meta{Scope: sp.ID}}
	if fs := m.folders(d, sp.ID); len(fs) > 0 && m.rnd.IntN(3) == 0 {
		f.ParentID = fs[m.rnd.IntN(len(fs))].ID
	}
	if e := m.devs[d].st.SaveFolder(f); e != nil {
		m.t.Errorf("folder: %v", e)
		return
	}
	m.saved(d, "folder", f.ID, f.ParentID)
	m.t.Logf("%d: dev%d folder %s %s parent=%s", m.clock, d, f.Name, f.ID[:8], short(f.ParentID))
}

func (m *acctModel) opDeleteFolder(d int) {
	fs := m.folders(d, "")
	if len(fs) == 0 {
		return
	}
	f := fs[m.rnd.IntN(len(fs))]
	m.tick()
	// The deletion is pushed at once. A host on the server in that folder that this device has not
	// pulled yet withdraws it (TestPropFolderDeletedWhileAHostMovesIntoIt); unpushed moves into it on
	// other devices are the case the in-use fix handles.
	if m.devs[d].st.Delete("folder", f.ID) == nil { // in use or with children: refused, nothing changes
		m.deleted(d, "folder", f.ID)
		m.t.Logf("%d: dev%d delete folder %s %s", m.clock, d, f.ID[:8], m.last["folder:"+f.ID])
		m.sync(d, "")
	}
}

// sync runs one Sync of device d with a fault ("", "reply", "request", "page", "hook") and checks
// what must hold after any Sync, then what must hold after a successful one.
func (m *acctModel) sync(d int, fault string) (syncengine.Report, error) {
	t, dev := m.t, m.devs[d]
	start := m.tick()
	hadPending := len(m.pending[d]) > 0
	switch fault {
	case "reply", "request":
		m.f.lose.Store(fault)
	case "page":
		m.f.failNth.Store(int32(1 + m.rnd.IntN(3)))
	case "hook":
		others := []int{}
		for e := range m.devs {
			if e != d {
				others = append(others, e)
			}
		}
		if len(others) > 0 {
			e := others[m.rnd.IntN(len(others))]
			h := func() { // another device writes and syncs between this one's pull and push
				m.opEditConn(e)
				m.sync(e, "")
			}
			m.f.hook.Store(&h)
		}
	}
	unpushed := pendingNames(t, dev.st)
	m.t.Logf("%d: dev%d sync fault=%q", start, d, fault)
	rep, err := dev.g.Sync(context.Background())
	m.t.Logf("%d: dev%d sync done err=%v pushed=%d pulled=%d copies=%d", m.clock, d, err, rep.Pushed, rep.Pulled, len(rep.ConflictCopies))
	if fault != "hook" { // a hook may still be running a nested sync's faults: those are disarmed there
		m.f.disarm()
	} else {
		m.f.hook.Store(nil)
	}
	// No write that was pending when the Sync began is gone, whatever happened: it is a host's name
	// here, or in a conflict copy's.
	base := func(n string) string {
		if i := strings.Index(n, "（冲突副本"); i > 0 {
			n = n[:i]
		}
		return n
	}
	names, copies := map[string]bool{}, map[string]bool{}
	cs, _ := dev.st.Connections()
	for _, c := range cs {
		names[base(c.Name)] = true
		if b := base(c.Name); b != c.Name {
			copies[b] = true
		}
	}
	for id, n := range unpushed {
		// A create sent with its reply lost and not edited since is removed by a deletion elsewhere.
		if k := "connection:" + id; m.sentCreate(d, k) && m.ambiguous[k].name == n && m.everDeleted[k] {
			continue
		}
		if !names[base(n)] && m.wrote[d][base(n)] {
			t.Errorf("device %d: unpushed edit %q of %s lost (sync err %v)", d, n, id, err)
		}
		// Every field it changed was changed on the server too: the edit is a copy now, the record
		// keeps the server's version, and a deletion based on that version may remove it.
		if k := "connection:" + id; copies[base(n)] && m.last[k] == "save" {
			m.last[k] = "conflicted"
		}
	}
	// A stored cursor is a plain one, and never moves backwards.
	for _, sp := range m.syncSpaces(d) {
		if sp.Cursor == "" {
			continue
		}
		seq, scan, ok := syncapi.ParseCursor(sp.Cursor)
		if !ok || scan {
			t.Errorf("device %d stored cursor %q", d, sp.Cursor)
			continue
		}
		if prev, ok := m.cursors[d][sp.ID]; ok && seq < prev {
			t.Errorf("device %d: cursor of %s moved back %d -> %d", d, sp.Name, prev, seq)
		}
		m.cursors[d][sp.ID] = seq
	}
	if fault == "reply" && err != nil {
		ss, _ := dev.st.SyncSpaces()
		for _, sp := range ss {
			p, _ := dev.st.SyncPendingChanges(sp.ID)
			for _, c := range p {
				if !c.Deleted {
					k := c.Kind + ":" + c.ID
					if a, ok := m.ambiguous[k]; ok && a.dev == d && a.create && c.BaseRevision == 0 {
						continue // sent again: the server may hold the first one, still what the device compares with
					}
					var v struct{ Name string }
					json.Unmarshal(c.Data, &v)
					m.ambiguous[k] = ambiguity{dev: d, create: c.BaseRevision == 0, name: v.Name}
				}
			}
		}
	}
	if err != nil {
		if fault == "" {
			t.Errorf("device %d: sync without a fault failed: %v", d, err)
		}
		return rep, err
	}
	if len(rep.Rejected) > 0 || len(rep.Skipped) > 0 {
		t.Errorf("device %d: rejected %+v skipped %+v", d, rep.Rejected, rep.Skipped)
	}
	if n := totalPending(t, dev.st); n != 0 {
		t.Errorf("device %d: %d changes pending after a successful sync", d, n)
	}
	if bad := danglingRefs(dev.st); len(bad) > 0 {
		t.Errorf("device %d: dangling references after a sync: %v", d, bad)
	}
	now := m.tick()
	for k := range m.pending[d] {
		m.pub[d][k] = now
	}
	if hadPending || rep.Pushed > 0 {
		m.pubAny[d] = now
	}
	m.pending[d] = map[string]string{}
	for k, a := range m.ambiguous {
		if a.dev == d {
			delete(m.ambiguous, k)
		}
	}
	m.lastSync[d] = start
	return rep, nil
}

// unpushedWriteOfDeleted: some device may hold an unpushed write of a record deleted elsewhere, or
// one that refers to a deleted folder.
func (m *acctModel) unpushedWriteOfDeleted() bool {
	for k := range m.ambiguous {
		if m.everDeleted[k] {
			return true
		}
	}
	for d, p := range m.pending {
		for k, op := range p {
			if op != "save" {
				continue
			}
			if m.everDeleted[k] {
				return true
			}
			kind, id, _ := strings.Cut(k, ":")
			ref := ""
			if kind == "connection" {
				if c, e := m.devs[d].st.Connection(id); e == nil {
					ref = c.FolderID
				}
			} else {
				for _, f := range m.folders(d, "") {
					if f.ID == id {
						ref = f.ParentID
					}
				}
			}
			if ref != "" && m.everDeleted["folder:"+ref] {
				return true
			}
		}
	}
	return false
}

func (m *acctModel) quiesce() {
	for range 3 {
		for d := range m.devs {
			m.sync(d, "")
		}
	}
}

func (m *acctModel) checkConverged() {
	t := m.t
	want := snapshot(m.devs[0].st)
	for d, dev := range m.devs {
		if n := totalPending(t, dev.st); n != 0 {
			t.Errorf("device %d: %d pending at rest", d, n)
		}
		if got := snapshot(dev.st); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("device %d differs from device 0:\n%s\n--- vs ---\n%s", d, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if bad := danglingRefs(dev.st); len(bad) > 0 {
			t.Errorf("device %d: dangling references at rest: %v", d, bad)
		}
		for k, what := range m.last {
			kind, id, _ := strings.Cut(k, ":")
			has := holds(dev.st, kind, id)
			switch {
			case what == "save" && !has:
				t.Errorf("device %d: %s was last written, but is gone", d, k)
			case what == "delete!" && has:
				t.Errorf("device %d: %s was deleted with every write seen, but came back", d, k)
			}
		}
	}
}

func runAcctModel(t *testing.T, seed uint64, steps int, limit int) {
	f := newFaultServer(t, limit)
	m := &acctModel{t: t, f: f, rnd: rand.New(rand.NewPCG(seed, 7)), last: map[string]string{}, collected: map[string]bool{}, everDeleted: map[string]bool{}, ambiguous: map[string]ambiguity{}}
	m.addDevice()
	if _, e := m.devs[0].g.Client.CreateSpace(context.Background(), "team"); e != nil {
		t.Fatal(e)
	}
	m.addDevice()
	m.addDevice()
	for d := range m.devs {
		m.sync(d, "")
	}
	faults := []string{"", "", "", "", "", "", "reply", "request", "page", "hook"}
	for i := 0; i < steps && !t.Failed(); i++ {
		d := m.rnd.IntN(len(m.devs))
		switch r := m.rnd.IntN(100); {
		case r < 18:
			m.opCreateConn(d)
		case r < 38:
			m.opEditConn(d)
		case r < 48:
			m.opDeleteConn(d)
		case r < 54:
			m.opCreateFolder(d)
		case r < 60:
			m.opDeleteFolder(d)
		case r < 95:
			m.sync(d, faults[m.rnd.IntN(len(faults))])
		case r < 98:
			if m.unpushedWriteOfDeleted() {
				continue // such a write comes back at revision 1 (see collected)
			}
			m.tick()
			f.s.Collect(f.s.Now().Add(1e15))
			for k := range m.everDeleted {
				_, id, _ := strings.Cut(k, ":")
				m.collected[id] = true
			}
			t.Logf("%d: collect", m.clock)
		default:
			if m.joins < 2 {
				m.joins++
				m.sync(m.addDevice(), "")
			}
		}
	}
	if t.Failed() {
		return
	}
	f.disarm()
	m.quiesce()
	m.checkConverged()
}

// Devices of one account, random writes and syncs under lost replies, lost requests, failed pages,
// a concurrent writer, tombstone collection and devices joining late. Fixes covered: scan cursors
// for a first or full read past collected tombstones; a cut-off full read still prunes; a first
// pull of tombstones of records never held; a deletion after a lost create reply; a deletion
// conflict does not cancel a merge's re-push; a remote deletion of a folder still in use.
// Properties: every Sync without a fault succeeds with nothing rejected and nothing left pending; no
// write pending when a Sync begins is lost by it; stored cursors are plain and monotonic; no dangling
// references; at rest all devices hold the same records, a record last written exists everywhere and
// a record deleted with every write seen exists nowhere. The model keeps clear of writes to records
// whose tombstones were collected (see acctModel.collected); the dedicated tests below cover the
// fixes it reaches too rarely (cut-off full reads, lost create replies, deletion conflicts, a folder
// deleted while a host moves into it, records re-created after collection).
func TestPropDevicesOfOneAccountConverge(t *testing.T) {
	t.Parallel()
	limits := []int{1, 2, 3, 0}
	// Seed 87 deletes after a lost edit reply (TestPropLostEditReplyThenDeleted).
	for _, seed := range []uint64{1, 2, 3, 4, 5, 6, 7, 8, 87} {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			runAcctModel(t, seed, 110, limits[seed%uint64(len(limits))])
		})
	}
}

// ---------------------------------------------------------------------------------------------
// Model test 2: an owner and a viewer whose access changes.

type viewerModel struct {
	t       *testing.T
	f       *faultServer
	rnd     *rand.Rand
	alice   *device
	bob     *device
	bobID   string
	spaces  map[string]bool // team spaces that exist
	viewing map[string]bool // spaces bob is a viewer of
	markers map[string]string
	clock   int
}

func (m *viewerModel) teamConns(d *device, writableOnly bool) []model.Connection {
	ss, _ := d.st.SyncSpaces()
	ok := map[string]bool{}
	for _, s := range ss {
		if !s.Personal && (!writableOnly || s.Writable) {
			ok[s.ID] = true
		}
	}
	cs, _ := d.st.Connections()
	var out []model.Connection
	for _, c := range cs {
		if ok[c.Scope] {
			out = append(out, c)
		}
	}
	return out
}

func (m *viewerModel) bobSave() {
	ss, _ := m.bob.st.SyncSpaces()
	var w []storage.SyncSpace
	for _, s := range ss {
		if s.Writable && !s.Personal {
			w = append(w, s)
		}
	}
	if len(w) == 0 {
		return
	}
	m.clock++
	host := fmt.Sprintf("m%d.example", m.clock)
	var c model.Connection
	if cs := m.teamConns(m.bob, true); len(cs) > 0 && m.rnd.IntN(2) == 0 {
		c = cs[m.rnd.IntN(len(cs))]
	} else {
		c = newConn(w[m.rnd.IntN(len(w))].ID, "b")
	}
	c.Host, c.Name = host, "b"+host
	pw := "pw-" + host
	if e := m.bob.st.SaveConnection(c, &pw); e != nil {
		m.t.Errorf("bob save: %v", e)
		return
	}
	m.markers[c.ID] = host
}

func (m *viewerModel) bobDelete() {
	cs := m.teamConns(m.bob, true)
	if len(cs) == 0 {
		return
	}
	c := cs[m.rnd.IntN(len(cs))]
	if e := m.bob.st.Delete("connection", c.ID); e != nil {
		m.t.Errorf("bob delete: %v", e)
		return
	}
	delete(m.markers, c.ID)
}

func (m *viewerModel) aliceWrite() {
	cs := m.teamConns(m.alice, false)
	switch r := m.rnd.IntN(3); {
	case r == 0 || len(cs) == 0:
		ss, _ := m.alice.st.SyncSpaces()
		var ids []string
		for _, s := range ss {
			if !s.Personal {
				ids = append(ids, s.ID)
			}
		}
		if len(ids) == 0 {
			return
		}
		m.alice.save(newConn(ids[m.rnd.IntN(len(ids))], "a"))
	case r == 1:
		c := cs[m.rnd.IntN(len(cs))]
		c.Port = 1 + m.rnd.IntN(60000) // alice changes only ports: bob's hosts never conflict
		m.alice.save(c)
	default:
		m.alice.del("connection", cs[m.rnd.IntN(len(cs))].ID)
	}
}

func (m *viewerModel) setViewing(id string, on bool) {
	m.viewing[id] = on
	var v []string
	if on {
		v = []string{m.bobID}
	}
	if e := m.alice.g.Client.SetViewers(context.Background(), id, v); e != nil {
		m.t.Fatal(e)
	}
}

func (m *viewerModel) newSpace() {
	m.clock++
	sp, e := m.alice.g.Client.CreateSpace(context.Background(), fmt.Sprintf("t%d", m.clock))
	if e != nil {
		m.t.Fatal(e)
	}
	m.spaces[sp.ID] = true
	m.setViewing(sp.ID, true)
}

func (m *viewerModel) localCount() int {
	cs, _ := m.bob.st.Connections()
	n := 0
	for _, c := range cs {
		if c.Scope == model.LocalScope {
			n++
		}
	}
	return n
}

// bobSync checks: bob's unpushed edits survive (in the space or as a local copy, password included)
// whatever happened to his access; KeptLocal is exactly the number of copies made; nothing is left
// pending in a space he can only read.
func (m *viewerModel) bobSync() {
	t := m.t
	before := m.localCount()
	rep, err := m.bob.g.Sync(context.Background())
	if err != nil {
		t.Errorf("bob sync: %v", err)
		return
	}
	if len(rep.Rejected) > 0 {
		t.Errorf("rejected %+v", rep.Rejected)
	}
	if got := m.localCount() - before; got != rep.KeptLocal {
		t.Errorf("KeptLocal %d, local copies made %d", rep.KeptLocal, got)
	}
	cs, _ := m.bob.st.Connections()
	byHost := map[string]model.Connection{}
	for _, c := range cs {
		byHost[c.Host] = c
	}
	for id, host := range m.markers {
		c, ok := byHost[host]
		if !ok {
			t.Errorf("bob's unpushed edit %s of %s is lost (report %+v)", host, id, rep)
			continue
		}
		if full, e := m.bob.st.Connection(c.ID); e != nil || full.Secret != "pw-"+host {
			t.Errorf("bob's edit %s kept without its password: %q %v", host, full.Secret, e)
		}
	}
	m.markers = map[string]string{}
	ss, _ := m.bob.st.SyncSpaces()
	for _, s := range ss {
		if p, _ := m.bob.st.SyncPendingChanges(s.ID); !s.Writable && len(p) > 0 {
			t.Errorf("%d pending in read-only space %s", len(p), s.Name)
		}
	}
}

func runViewerModel(t *testing.T, seed uint64, steps int) {
	f := newFaultServer(t, 0)
	m := &viewerModel{t: t, f: f, rnd: rand.New(rand.NewPCG(seed, 11)), spaces: map[string]bool{}, viewing: map[string]bool{}, markers: map[string]string{}}
	m.alice = newDevice(t, f.url, "alice")
	m.bob = newDevice(t, f.url, "bob")
	me, _ := m.bob.g.Client.Me(context.Background())
	m.bobID = me.ID
	m.newSpace()
	m.newSpace()
	m.alice.sync()
	m.bobSync()
	admin := true
	for i := 0; i < steps && !t.Failed(); i++ {
		switch r := m.rnd.IntN(100); {
		case r < 25:
			m.bobSave()
		case r < 32:
			m.bobDelete()
		case r < 45:
			m.aliceWrite()
		case r < 55:
			if _, e := m.alice.g.Sync(context.Background()); e != nil {
				t.Errorf("alice sync: %v", e)
			}
		case r < 80:
			m.bobSync()
		case r < 87:
			admin = !admin
			role := syncapi.RoleMember
			if admin {
				role = syncapi.RoleAdmin
			}
			f.s.SetRole("bob", role)
		case r < 93:
			var ids []string
			for id := range m.spaces {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			if len(ids) > 0 {
				id := ids[m.rnd.IntN(len(ids))]
				m.setViewing(id, !m.viewing[id])
			}
		case r < 97:
			var ids []string
			for id := range m.spaces {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			if len(ids) > 0 {
				id := ids[m.rnd.IntN(len(ids))]
				if e := m.alice.g.Client.DeleteSpace(context.Background(), id); e != nil {
					t.Fatal(e)
				}
				delete(m.spaces, id)
			}
		default:
			m.newSpace()
		}
	}
	if t.Failed() {
		return
	}
	// At rest bob sees exactly alice's version of every space he can see.
	f.s.SetRole("bob", syncapi.RoleAdmin)
	for range 2 {
		m.alice.sync()
		m.bobSync()
	}
	m.alice.sync()
	m.bobSync()
	ss, _ := m.bob.st.SyncSpaces()
	for _, s := range ss {
		if s.Personal {
			continue
		}
		var a, b []string
		for _, l := range snapshot(m.alice.st) {
			if strings.Contains(l, " "+s.ID+" ") {
				a = append(a, l)
			}
		}
		for _, l := range snapshot(m.bob.st) {
			if strings.Contains(l, " "+s.ID+" ") {
				b = append(b, l)
			}
		}
		if strings.Join(a, "\n") != strings.Join(b, "\n") {
			t.Errorf("space %s: bob\n%s\nalice\n%s", s.Name, strings.Join(b, "\n"), strings.Join(a, "\n"))
		}
	}
}

// A viewer edits shared spaces while the owner edits them too, takes him off, deletes them and
// flips his role. Fixes covered: unpushed edits become local copies when a space is dropped or turns
// read-only (with their passwords); KeptLocal counts them. Properties as in bobSync, plus the
// viewer converging on the owner's version.
func TestPropViewerNeverLosesUnpushedEdits(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 5; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) { runViewerModel(t, seed, 120) })
	}
}

// ---------------------------------------------------------------------------------------------
// Generative tests of single-sync rules.

// One space failing never holds back another: over random numbers of spaces, records and failing
// subsets, every record of a healthy space arrives, and the error names exactly the failing spaces.
func TestPropFailingSpacesDoNotStopOthers(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	ctx := context.Background()
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	rnd := rand.New(rand.NewPCG(3, 4))
	var spaces []syncapi.Space
	for i := range 5 {
		sp, e := a.g.Client.CreateSpace(ctx, fmt.Sprintf("s%d", i))
		if e != nil {
			t.Fatal(e)
		}
		spaces = append(spaces, sp)
	}
	a.sync()
	b.sync()
	for round := range 25 {
		want := map[string]string{} // connection ID -> space
		for _, sp := range spaces {
			for range rnd.IntN(3) {
				c := newConn(sp.ID, fmt.Sprintf("r%d", round))
				a.save(c)
				want[c.ID] = sp.ID
			}
		}
		a.sync()
		bad := spaces[rnd.IntN(len(spaces))]
		f.broken.Store(bad.ID)
		_, err := b.g.Sync(ctx)
		f.broken.Store("")
		if err == nil || !strings.Contains(err.Error(), bad.Name+":") {
			t.Fatalf("round %d: error %v does not name %s", round, err, bad.Name)
		}
		for _, sp := range spaces {
			if sp.ID != bad.ID && strings.Contains(err.Error(), sp.Name+":") {
				t.Fatalf("round %d: healthy %s named in %v", round, sp.Name, err)
			}
		}
		for id, sp := range want {
			if _, e := b.st.Connection(id); (e == nil) != (sp != bad.ID) {
				t.Fatalf("round %d: record %s of %s (broken %s) present=%v", round, id, sp, bad.Name, e == nil)
			}
		}
		b.sync()
	}
}

// A server record whose ID this device holds in another space is skipped and reported, never
// moved, and never stops the space: over random pushes of reused IDs.
func TestPropRecordIDsOfOtherSpacesAreSkipped(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 2)
	ctx := context.Background()
	a := newDevice(t, f.url, "alice")
	rnd := rand.New(rand.NewPCG(5, 6))
	var spaces []syncapi.Space
	for i := range 3 {
		sp, _ := a.g.Client.CreateSpace(ctx, fmt.Sprintf("s%d", i))
		spaces = append(spaces, sp)
	}
	a.sync()
	home := map[string]string{} // ID -> the space a holds it in
	for round := range 20 {
		for range 1 + rnd.IntN(3) {
			sp := spaces[rnd.IntN(len(spaces))]
			c := newConn(sp.ID, fmt.Sprintf("r%d", round))
			a.save(c)
			home[c.ID] = sp.ID
		}
		a.sync()
		// Reuse some held IDs in other spaces, straight on the server; add fresh records there too.
		dups := map[string]bool{}
		var ids []string
		for id := range home {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		fresh := map[string]string{}
		for range 1 + rnd.IntN(3) {
			id := ids[rnd.IntN(len(ids))]
			var other syncapi.Space
			for other = spaces[rnd.IntN(len(spaces))]; other.ID == home[id]; other = spaces[rnd.IntN(len(spaces))] {
			}
			data := `{"id":"` + id + `","name":"dup","host":"1.1.1.1","port":22,"user":"root","auth":"password"}`
			res, e := a.g.Client.Push(ctx, other.ID, []syncapi.Change{{Kind: "connection", ID: id, Data: []byte(data)}})
			if e != nil {
				t.Fatal(e)
			}
			// Reused in that space before: the push conflicts and the server's record does not change.
			if res.Results[0].Status == syncapi.StatusOK {
				dups[id] = true
			}
			fid := storage.ID()
			data = `{"id":"` + fid + `","name":"fresh","host":"1.1.1.2","port":22,"user":"root","auth":"password"}`
			if _, e := a.g.Client.Push(ctx, other.ID, []syncapi.Change{{Kind: "connection", ID: fid, Data: []byte(data)}}); e != nil {
				t.Fatal(e)
			}
			fresh[fid] = other.ID
		}
		r, e := a.g.Sync(ctx)
		if e != nil {
			t.Fatalf("round %d: %v", round, e)
		}
		skipped := map[string]bool{}
		for _, s := range r.Skipped {
			if !dups[s.ID] {
				t.Fatalf("round %d: skipped %s, not an ID reused this round", round, s.ID)
			}
			skipped[s.ID] = true
		}
		for id := range dups {
			if !skipped[id] {
				t.Fatalf("round %d: reused ID %s was not reported skipped", round, id)
			}
		}
		for id, sp := range home {
			if c := a.conn(id); c.Scope != sp || c.Name == "dup" {
				t.Fatalf("round %d: %s moved from %s to %s, or took the other's data (%s)", round, id, sp, c.Scope, c.Name)
			}
		}
		for id, sp := range fresh {
			if c := a.conn(id); c.Scope != sp {
				t.Fatalf("round %d: fresh record %s in %s", round, id, c.Scope)
			}
			home[id] = sp
		}
		if r := a.sync(); len(r.Skipped) != 0 {
			t.Fatalf("round %d: skipped again %+v", round, r.Skipped)
		}
	}
}

// liveOnServer is every live connection ID the server holds in space.
func liveOnServer(t *testing.T, c *syncapi.Client, space string) map[string]bool {
	t.Helper()
	out, after := map[string]bool{}, ""
	for {
		ch, e := c.Changes(context.Background(), space, after, 0)
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range ch.Records {
			if r.Kind == "connection" && !r.Deleted {
				out[r.ID] = true
			}
		}
		if !ch.More {
			return out
		}
		after = ch.Cursor
	}
}

func heldIn(st *storage.Store, space string) map[string]bool {
	out := map[string]bool{}
	cs, _ := st.Connections()
	for _, c := range cs {
		if c.Scope == space {
			out[c.ID] = true
		}
	}
	return out
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// A read from the start, of any size, in pages of any size, after tombstones anywhere in it were
// collected, and cut off at any page, ends (on the next Sync) with exactly the server's records:
// nothing deleted elsewhere survives, nothing live is missing. Fixes: scan cursors (the server
// expired its own mid-scan cursors once a tombstone above them was collected) and a cut-off full read
// keeping the old cursor so the next Sync starts over and still prunes.
func TestPropFullReadsPastCollectedTombstones(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(9, 10))
	for round := range 8 {
		limit := 1 + rnd.IntN(3)
		f := newFaultServer(t, limit)
		a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
		a.sync()
		b.sync()
		p := a.space(true).ID
		var ids []string
		for i := range 3 + rnd.IntN(6) {
			c := newConn(p, fmt.Sprint("h", i))
			a.save(c)
			ids = append(ids, c.ID)
		}
		a.sync()
		b.sync()
		for _, id := range ids {
			if rnd.IntN(2) == 0 {
				a.del("connection", id)
			}
		}
		for i := range rnd.IntN(3) {
			a.save(newConn(p, fmt.Sprint("late", i)))
		}
		a.sync()
		f.s.Collect(f.s.Now().Add(1e15))
		// b's cursor is now expired: a full read. Cut it off at a random page, once.
		f.failNth.Store(int32(1 + rnd.IntN(4)))
		b.g.Sync(context.Background())
		f.disarm()
		b.sync()
		// And a device that never synced reads the space from the start.
		c := newDevice(t, f.url, "alice")
		c.sync()
		want := liveOnServer(t, a.g.Client, p)
		for name, d := range map[string]*device{"b": b, "new": c} {
			if got := heldIn(d.st, p); !sameSet(got, want) {
				t.Fatalf("round %d (page %d): %s holds %d records, the server %d", round, limit, name, len(got), len(want))
			}
		}
	}
}

// Whatever subset of a push's new records the user deletes after its reply was lost, those stay
// deleted on every device and the rest stay. Fix: new records are marked as sent before a push.
func TestPropDeletesAfterLostCreateReply(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(11, 12))
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	for round := range 15 {
		var ids []string
		for i := range 1 + rnd.IntN(4) {
			c := newConn(p, fmt.Sprint("r", round, "-", i))
			a.save(c)
			ids = append(ids, c.ID)
		}
		f.lose.Store([]string{"reply", "request"}[rnd.IntN(2)])
		a.g.Sync(context.Background())
		f.disarm()
		gone := map[string]bool{}
		for _, id := range ids {
			if rnd.IntN(2) == 0 {
				a.del("connection", id)
				gone[id] = true
			}
		}
		a.sync()
		b.sync()
		for _, d := range []*device{a, b} {
			for _, id := range ids {
				if _, e := d.st.Connection(id); (e == nil) == gone[id] {
					t.Fatalf("round %d: %s deleted=%v but present=%v", round, id, gone[id], e == nil)
				}
			}
		}
		if n := totalPending(t, a.st); n != 0 {
			t.Fatalf("round %d: %d pending", round, n)
		}
	}
}

// One Sync, while another device edits between this one's pull and push, leaves nothing pending,
// whatever mix of edits and deletions (of records whose tombstones were collected) its batch holds.
// Fix: a deletion conflict with no current record no longer clears the re-push a merge asked for.
func TestPropOneSyncPushesEveryMerge(t *testing.T) {
	t.Parallel()
	rnd := rand.New(rand.NewPCG(13, 14))
	for round := range 10 {
		f := newFaultServer(t, 0)
		a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
		a.sync()
		b.sync()
		p := a.space(true).ID
		var edit, gone []string
		for i := range 2 + rnd.IntN(4) {
			c := newConn(p, fmt.Sprint("e", i))
			a.save(c)
			edit = append(edit, c.ID)
		}
		for i := range 1 + rnd.IntN(3) {
			c := newConn(p, fmt.Sprint("z", i))
			a.save(c)
			gone = append(gone, c.ID)
		}
		a.sync()
		b.sync()
		for _, id := range gone {
			a.del("connection", id)
		}
		a.sync()
		for _, id := range gone {
			b.del("connection", id) // pending here, base revision 1
		}
		f.s.Collect(f.s.Now().Add(1e15)) // their tombstones are gone from the server
		var concurrent []string
		for _, id := range edit {
			c := b.conn(id)
			c.Port, c.User = 2000+rnd.IntN(100), "bob"
			b.save(c)
			if rnd.IntN(2) == 0 {
				concurrent = append(concurrent, id)
			}
		}
		h := func() {
			for _, id := range concurrent {
				c := a.conn(id)
				c.Port, c.Name = 3000+rnd.IntN(100), "by-a"
				a.save(c)
			}
			a.sync()
		}
		f.hook.Store(&h)
		if _, e := b.g.Sync(context.Background()); e != nil {
			t.Fatal(e)
		}
		f.disarm()
		if n := totalPending(t, b.st); n != 0 {
			t.Fatalf("round %d (%d concurrent of %d, %d deletions): %d left pending after one Sync", round, len(concurrent), len(edit), len(gone), n)
		}
	}
}

// ---------------------------------------------------------------------------------------------
// Counterexamples found by the model tests above, and the tests that now hold since they were fixed.

// assertConvergedNoDangling syncs every device twice and checks the rules the model checks.
func assertConvergedNoDangling(t *testing.T, devs ...*device) {
	t.Helper()
	for range 2 {
		for i, d := range devs {
			r, e := d.g.Sync(context.Background())
			if e != nil || len(r.Rejected) > 0 {
				t.Errorf("device %d: sync %v rejected %+v", i, e, r.Rejected)
			}
		}
	}
	for i, d := range devs {
		if bad := danglingRefs(d.st); len(bad) > 0 {
			t.Errorf("device %d: dangling %v", i, bad)
		}
		if n := totalPending(t, d.st); n > 0 {
			t.Errorf("device %d: %d pending forever", i, n)
		}
		if got, want := strings.Join(snapshot(d.st), "\n"), strings.Join(snapshot(devs[0].st), "\n"); got != want {
			t.Errorf("device %d differs from device 0:\n%s\n--- vs ---\n%s", i, got, want)
		}
	}
}

// A full resync (cursor expired) must not prune a clean folder whose tombstone was collected while an
// unpushed host here was moved into it: the host would point at nothing and every push of it be
// rejected (bad_reference). Like the in-use rule of 9c273f0 for a pulled tombstone, the folder stays
// and is written back as new; the device that deleted it takes it back although it saw the deletion.
func TestPropCollectedTombstoneOfAReferencedFolder(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1} {
		for _, editFirst := range []bool{false, true} {
			f := newFaultServer(t, limit)
			a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
			a.sync()
			b.sync()
			p := a.space(true).ID
			fo := model.Folder{ID: storage.ID(), Name: "f", Meta: model.Meta{Scope: p}}
			if e := a.st.SaveFolder(fo); e != nil {
				t.Fatal(e)
			}
			h := newConn(p, "h")
			a.save(h)
			a.sync()
			b.sync()
			move := func() {
				hb := b.conn(h.ID)
				hb.FolderID = fo.ID
				b.save(hb)
			}
			if editFirst {
				move()
			}
			a.del("folder", fo.ID)
			a.sync()
			f.s.Collect(f.s.Now().Add(1e15))
			if !editFirst {
				move()
			}
			assertConvergedNoDangling(t, a, b)
		}
	}
}

// A folder deletion still pending here meets a host another device put into that folder. Pushed, the
// deletion would be accepted (the server does not check references of deleted records) and leave the
// host pointing at nothing here and on the server, unsavable here and rejected from anywhere else,
// until the device that moved it synced again. The use wins: the deletion is withdrawn and the folder
// read back, in the same Sync.
func TestPropFolderDeletedWhileAHostMovesIntoIt(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	fo := model.Folder{ID: storage.ID(), Name: "f", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveFolder(fo); e != nil {
		t.Fatal(e)
	}
	a.sync()
	b.sync()
	a.del("folder", fo.ID)
	h := newConn(p, "h")
	h.FolderID = fo.ID
	b.save(h)
	b.sync() // b is not seen again
	r, e := a.g.Sync(context.Background())
	if e != nil || len(r.Rejected) > 0 {
		t.Fatalf("sync %v %+v", e, r.Rejected)
	}
	if bad := danglingRefs(a.st); len(bad) > 0 {
		t.Errorf("dangling after a successful sync: %v", bad)
	}
	ch, e := a.g.Client.Changes(context.Background(), p, "", 0)
	if e != nil {
		t.Fatal(e)
	}
	for _, r := range ch.Records {
		if r.Kind == "folder" && r.ID == fo.ID && r.Deleted {
			t.Errorf("the folder the host is in was deleted on the server")
		}
	}
	ha := a.conn(h.ID)
	ha.Port = 2200
	if e := a.st.SaveConnection(ha, nil); e != nil {
		t.Errorf("the host cannot even be saved here: %v", e)
	}
	assertConvergedNoDangling(t, a, b)
}

// A record re-created after its tombstone was collected starts again at revision 1. A device that
// saw the deletion keeps a deletion row at a higher revision ("deleted here after seeing this
// revision"); once that deletion is on the server, a live record at or below it can only be such a
// re-creation, and is taken: devices converge.
func TestPropRecreatedAfterCollectionIsIgnored(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	h := newConn(p, "h")
	a.save(h)
	a.sync()
	h = a.conn(h.ID)
	h.Port = 2200
	a.save(h)
	a.sync()
	b.sync()
	a.del("connection", h.ID)
	a.sync()
	f.s.Collect(f.s.Now().Add(1e15))
	hb := b.conn(h.ID)
	hb.Name = "edited offline"
	b.save(hb) // an edit beats a deletion: b writes it back, as new, at revision 1
	assertConvergedNoDangling(t, a, b)
}

// A create whose push reply was lost (the server has it) is deleted on another device. The creating
// device must not treat its unacknowledged create as a local edit beating the deletion (the host came
// back everywhere): unless it was edited after it was sent, it goes. Edited since, the edit still
// wins over the deletion. 9c273f0 fixed the case where the creating device deletes it itself.
func TestPropLostCreateReplyThenDeletedElsewhere(t *testing.T) {
	t.Parallel()
	for _, editAfter := range []bool{false, true} {
		f := newFaultServer(t, 0)
		a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
		a.sync()
		b.sync()
		p := a.space(true).ID
		h := newConn(p, "x")
		a.save(h)
		f.lose.Store("reply")
		if _, e := a.g.Sync(context.Background()); e == nil {
			t.Fatal("the lost reply did not fail the sync")
		}
		if editAfter {
			ha := a.conn(h.ID)
			ha.Port = 2222
			a.save(ha)
		}
		b.sync()
		b.del("connection", h.ID)
		b.sync()
		a.sync()
		b.sync()
		for i, d := range []*device{a, b} {
			c, e := d.st.Connection(h.ID)
			if !editAfter && e == nil {
				t.Errorf("device %d: the deleted host came back", i)
			}
			if editAfter && (e != nil || c.Port != 2222) {
				t.Errorf("device %d: the edit made after the lost reply lost to the deletion: %v %+v", i, e, c)
			}
		}
	}
}

// An edit whose push reply was lost (the server took it), then deleted on the same device: the
// deletion is sent at the old revision, conflicts with this device's own edit, and "the server's edit
// overrides a local deletion" brought the host back everywhere. What was sent, and at which revision,
// is kept now: the server's next revision with that data is this device's own.
func TestPropLostEditReplyThenDeleted(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	h := newConn(p, "x")
	a.save(h)
	a.sync()
	b.sync()
	h = a.conn(h.ID)
	h.Port = 2222
	a.save(h)
	f.lose.Store("reply")
	if _, e := a.g.Sync(context.Background()); e == nil {
		t.Fatal("the lost reply did not fail the sync")
	}
	a.del("connection", h.ID)
	a.sync()
	a.sync()
	b.sync()
	for i, d := range []*device{a, b} {
		if _, e := d.st.Connection(h.ID); e == nil {
			t.Errorf("device %d: the deleted host came back", i)
		}
	}
}

// skipPull moves d's cursor of space to the server's latest, so that a record written there since
// reaches d only as a push conflict's current version, not by the pull.
func skipPull(t *testing.T, d *device, space string) {
	t.Helper()
	cursor := ""
	for {
		ch, e := d.g.Client.Changes(context.Background(), space, cursor, 0)
		if e != nil {
			t.Fatal(e)
		}
		if cursor = ch.Cursor; !ch.More {
			break
		}
	}
	if e := d.st.SetSyncCursor(space, cursor); e != nil {
		t.Fatal(e)
	}
}

// lostEditFixture is one record on two devices of one account, written with an int: a host's port,
// or a credential's password (its secret: only the secret changes).
type lostEditFixture struct {
	t     *testing.T
	f     *faultServer
	a, b  *device
	space string
	kind  string
	id    string
}

func newLostEditFixture(t *testing.T, kind string) *lostEditFixture {
	x := &lostEditFixture{t: t, f: newFaultServer(t, 0), kind: kind}
	x.a, x.b = newDevice(t, x.f.url, "alice"), newDevice(t, x.f.url, "alice")
	x.a.sync()
	x.b.sync()
	x.space = x.a.space(true).ID
	if kind == "connection" {
		h := newConn(x.space, "x")
		x.a.save(h)
		x.id = h.ID
	} else {
		x.id = storage.ID()
		pw := "22"
		if e := x.a.st.SaveCredential(model.Credential{ID: x.id, Name: "x", User: "root", Auth: "password", Meta: model.Meta{Scope: x.space}}, &pw); e != nil {
			t.Fatal(e)
		}
	}
	x.a.sync()
	x.b.sync()
	return x
}

func (x *lostEditFixture) write(d *device, v int) {
	x.t.Helper()
	if x.kind == "connection" {
		c := d.conn(x.id)
		c.Port = v
		d.save(c)
		return
	}
	cr, e := d.st.Credential(x.id)
	if e != nil {
		x.t.Fatal(e)
	}
	pw := strconv.Itoa(v)
	if e = d.st.SaveCredential(cr, &pw); e != nil {
		x.t.Fatal(e)
	}
}

// read is the record's value on d, false when d does not hold it; n is how many records of the kind
// d holds (conflict copies included).
func (x *lostEditFixture) read(d *device) (v int, ok bool, n int) {
	if x.kind == "connection" {
		cs, _ := d.st.Connections()
		c, e := d.st.Connection(x.id)
		return c.Port, e == nil, len(cs)
	}
	crs, _ := d.st.Credentials()
	cr, e := d.st.Credential(x.id)
	v, _ = strconv.Atoi(cr.Secret)
	return v, e == nil, len(crs)
}

// lostEdit writes v on a and loses the push's reply: the server has it at the next revision.
func (x *lostEditFixture) lostEdit(v int) {
	x.t.Helper()
	x.write(x.a, v)
	x.f.lose.Store("reply")
	if _, e := x.a.g.Sync(context.Background()); e == nil {
		x.t.Fatal("the lost reply did not fail the sync")
	}
}

// syncAll syncs a, b, a and b and returns the conflict copies made.
func (x *lostEditFixture) syncAll() (copies []string) {
	for _, d := range []*device{x.a, x.b, x.a, x.b} {
		copies = append(copies, d.sync().ConflictCopies...)
	}
	return copies
}

// An edit whose push reply was lost is this device's own once the server's next revision shows it,
// whether the pull brings it or the push conflict: deleted since, it stays deleted; edited again
// since, the newer edit wins with no conflict copy (the sent version is the agreed one); untouched,
// it is simply acknowledged. A credential whose password alone changed is recognised the same way.
// An edit made since is not tried via the push: the push sends it, and only the last version sent is
// kept (the pull before every push brings the server's revision first; the request may have been
// lost, so the version sent last is the one the server may hold).
func TestPropLostEditReplyIsOwnEdit(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"connection", "credential"} {
		for _, then := range []string{"delete", "edit", "nothing", "resentThenDelete"} {
			for _, viaPush := range []bool{false, true} {
				if viaPush && then == "edit" {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/viaPush=%v", kind, then, viaPush), func(t *testing.T) {
					x := newLostEditFixture(t, kind)
					if then == "resentThenDelete" { // the first push's request is lost, the second's reply
						x.write(x.a, 1111)
						x.f.lose.Store("request")
						if _, e := x.a.g.Sync(context.Background()); e == nil {
							t.Fatal("the lost request did not fail the sync")
						}
					}
					x.lostEdit(2222)
					want, deleted := 2222, then == "delete" || then == "resentThenDelete"
					switch then {
					case "delete", "resentThenDelete":
						x.a.del(kind, x.id)
					case "edit":
						x.write(x.a, 3333)
						want = 3333
					}
					if viaPush {
						skipPull(t, x.a, x.space)
					}
					if copies := x.syncAll(); len(copies) > 0 {
						t.Errorf("conflict copies of the device's own edit: %v", copies)
					}
					for i, d := range []*device{x.a, x.b} {
						v, ok, n := x.read(d)
						switch {
						case deleted && ok:
							t.Errorf("device %d: the deleted record came back", i)
						case !deleted && (!ok || v != want || n != 1):
							t.Errorf("device %d: %v %d (%d records), want %d", i, ok, v, n, want)
						}
						if n := totalPending(t, d.st); n > 0 {
							t.Errorf("device %d: %d pending", i, n)
						}
					}
				})
			}
		}
	}
}

// Another device's write is not taken for this device's own edit with its reply lost, and keeps
// winning over a later deletion here: written after it (the revision after next), written after it
// with the very data sent (a later revision), or written first so that the lost push conflicted
// (the next revision, other data). (The very data sent at the next revision, the request lost, can
// not be told from this device's own: it loses to the deletion, which deletes what was sent anyway.)
func TestPropLostEditReplyThenOtherWriteThenDeleted(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"connection", "credential"} {
		for _, other := range []string{"after", "afterSameData", "first"} {
			for _, viaPush := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/viaPush=%v", kind, other, viaPush), func(t *testing.T) {
					x := newLostEditFixture(t, kind)
					want := 2222
					switch other {
					case "after":
						x.lostEdit(2222)
						x.b.sync()
						x.write(x.b, 4444)
						x.b.sync()
						want = 4444
					case "afterSameData":
						x.lostEdit(2222)
						x.b.sync()
						x.write(x.b, 4444)
						x.b.sync()
						x.write(x.b, 2222)
						x.b.sync()
					case "first":
						h := func() {
							x.write(x.b, 4444)
							x.b.sync()
							x.f.lose.Store("reply") // after b's push: a's is the one to lose its reply
						}
						x.f.hook.Store(&h)
						x.write(x.a, 2222)
						if _, e := x.a.g.Sync(context.Background()); e == nil {
							t.Fatal("the lost reply did not fail the sync")
						}
						want = 4444
					}
					x.a.del(kind, x.id)
					if viaPush {
						skipPull(t, x.a, x.space)
					}
					if copies := x.syncAll(); len(copies) > 0 {
						t.Errorf("conflict copies: %v", copies)
					}
					for i, d := range []*device{x.a, x.b} {
						if v, ok, n := x.read(d); !ok || v != want || n != 1 {
							t.Errorf("device %d: %v %d (%d records), want the other device's %d to win over the deletion", i, ok, v, n, want)
						}
						if n := totalPending(t, d.st); n > 0 {
							t.Errorf("device %d: %d pending", i, n)
						}
					}
				})
			}
		}
	}
}

// A record deleted while an earlier batch of the same push is in flight is still sent by its own
// batch (pending was read before): the server takes the stale write, and the deletion, sent at the
// old revision, conflicted with it and brought the host back everywhere. Edited or new, with the
// reply of its batch received or lost.
func TestPropDeletedWhileEarlierBatchInFlight(t *testing.T) {
	t.Parallel()
	for _, create := range []bool{false, true} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("create=%v/lost=%v", create, lost), func(t *testing.T) {
				f := newFaultServer(t, 0)
				a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
				a.sync()
				b.sync()
				sp := a.space(true).ID
				var ids []string
				for range syncapi.MaxBatch + 1 {
					h := newConn(sp, "h")
					a.save(h)
					ids = append(ids, h.ID)
				}
				if !create {
					a.sync()
					b.sync()
					for _, id := range ids {
						c := a.conn(id)
						c.Port = 2222
						a.save(c)
					}
				}
				p, _ := a.st.SyncPendingChanges(sp)
				victim := p[len(p)-1].ID // in batch 2
				h := func() {
					a.del("connection", victim)
					if lost {
						h2 := func() { f.lose.Store("reply") }
						f.hook.Store(&h2) // batch 2
					}
				}
				f.hook.Store(&h) // batch 1
				_, e := a.g.Sync(context.Background())
				if (e != nil) != lost {
					t.Fatal("first sync:", e)
				}
				a.sync()
				a.sync()
				b.sync()
				for i, d := range []*device{a, b} {
					if _, e := d.st.Connection(victim); e == nil {
						t.Errorf("device %d: the host deleted while the push was in flight came back", i)
					}
					if cs, _ := d.st.Connections(); len(cs) != len(ids)-1 {
						t.Errorf("device %d: %d hosts, want %d", i, len(cs), len(ids)-1)
					}
					if n := totalPending(t, d.st); n > 0 {
						t.Errorf("device %d: %d pending", i, n)
					}
				}
			})
		}
	}
}

// A pending deletion in one space must not be cleared by a record of the same ID in another space.
// The ErrOtherScope guard looked at live records only, and ApplySyncRecord's tombstone upsert on
// deletions(kind,id) overwrote the other space's row (sync_dirty=0), or a live record's write removed
// it: the deletion never reached the server and the host stayed there. Such a record is skipped like
// one whose ID a live record of another space holds. Needs one ID in two spaces, the case 9c273f0's
// ErrOtherScope skipping exists for (TestPropRecordIDsOfOtherSpacesAreSkipped pushes exactly that).
// Whichever space syncs first (spaces sync by name), live or tombstone.
func TestPropTombstoneInOtherSpaceClearsPendingDeletion(t *testing.T) {
	t.Parallel()
	for _, tombstone := range []bool{true, false} {
		for _, names := range [][2]string{{"a", "b"}, {"b", "a"}} {
			f := newFaultServer(t, 0)
			ctx := context.Background()
			a := newDevice(t, f.url, "alice")
			spA, _ := a.g.Client.CreateSpace(ctx, names[0])
			spB, _ := a.g.Client.CreateSpace(ctx, names[1])
			a.sync()
			h := newConn(spB.ID, "h")
			a.save(h)
			a.sync()
			a.del("connection", h.ID) // pending deletion in b
			data := `{"id":"` + h.ID + `","name":"dup","host":"1.1.1.1","port":22,"user":"root","auth":"password"}`
			if _, e := a.g.Client.Push(ctx, spA.ID, []syncapi.Change{{Kind: "connection", ID: h.ID, Data: []byte(data)}}); e != nil {
				t.Fatal(e)
			}
			if tombstone {
				if _, e := a.g.Client.Push(ctx, spA.ID, []syncapi.Change{{Kind: "connection", ID: h.ID, BaseRevision: 1, Deleted: true}}); e != nil {
					t.Fatal(e)
				}
			}
			a.sync()
			a.sync()
			if liveOnServer(t, a.g.Client, spB.ID)[h.ID] {
				t.Errorf("tombstone=%v order=%v: the deletion in space b never reached the server", tombstone, names)
			}
			if c, e := a.st.Connection(h.ID); e == nil && c.Scope == spB.ID {
				t.Errorf("tombstone=%v order=%v: the host deleted in space b is back here", tombstone, names)
			}
		}
	}
}

// A chain of folders deleted here, deepest first, and a host another device put in the deepest: each
// full read brings back one more level (a parent read before its child stays deleted until the child
// withdraws its deletion). A fixed bound of reads left the rest dangling here for good.
func TestPropDeletedFolderChainComesBack(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{2, 3, 5, 8} {
		for _, limit := range []int{0, 1} {
			f := newFaultServer(t, limit)
			a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
			a.sync()
			b.sync()
			p := a.space(true).ID
			var ids []string
			parent := ""
			for i := 0; i < depth; i++ {
				fo := model.Folder{ID: storage.ID(), Name: "f", ParentID: parent, Meta: model.Meta{Scope: p}}
				if e := a.st.SaveFolder(fo); e != nil {
					t.Fatal(e)
				}
				ids = append(ids, fo.ID)
				parent = fo.ID
			}
			a.sync()
			b.sync()
			for i := depth - 1; i >= 0; i-- {
				a.del("folder", ids[i])
			}
			h := newConn(p, "h")
			h.FolderID = ids[depth-1]
			b.save(h)
			b.sync()
			r, e := a.g.Sync(context.Background())
			if e != nil || len(r.Rejected) > 0 {
				t.Fatalf("depth %d: sync %v %+v", depth, e, r.Rejected)
			}
			if bad := danglingRefs(a.st); len(bad) > 0 {
				t.Errorf("depth %d limit %d: dangling after one sync: %v", depth, limit, bad)
			}
			assertConvergedNoDangling(t, a, b)
		}
	}
}

// A key deleted here while another device puts a host on it: the key comes back too.
func TestPropDeletedKeyComesBackForAHost(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	k := model.Key{ID: storage.ID(), Name: "k", Private: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n-----END OPENSSH PRIVATE KEY-----\n", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveKey(k); e != nil {
		t.Skip("key save:", e)
	}
	a.sync()
	b.sync()
	a.del("key", k.ID)
	h := newConn(p, "h")
	h.Auth = "key"
	h.KeyID = k.ID
	b.save(h)
	b.sync()
	r, e := a.g.Sync(context.Background())
	if e != nil || len(r.Rejected) > 0 {
		t.Fatalf("sync %v %+v", e, r.Rejected)
	}
	if bad := danglingRefs(a.st); len(bad) > 0 {
		t.Errorf("dangling: %v", bad)
	}
	assertConvergedNoDangling(t, a, b)
}

// The full read a withdrawn deletion asks for is cut off: the next Sync must read in full again, not
// go on from a cursor past the host whose folder is still missing here.
func TestPropWithdrawnDeletionSurvivesACutOffRead(t *testing.T) {
	t.Parallel()
	f := newFaultServer(t, 0)
	a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
	a.sync()
	b.sync()
	p := a.space(true).ID
	fo := model.Folder{ID: storage.ID(), Name: "f", Meta: model.Meta{Scope: p}}
	if e := a.st.SaveFolder(fo); e != nil {
		t.Fatal(e)
	}
	a.sync()
	b.sync()
	a.del("folder", fo.ID)
	h := newConn(p, "h")
	h.FolderID = fo.ID
	b.save(h)
	b.sync()
	f.failNth.Store(2)
	if _, e := a.g.Sync(context.Background()); e == nil {
		t.Fatal("the cut-off read did not fail the sync")
	}
	f.disarm()
	a.sync()
	if bad := danglingRefs(a.st); len(bad) > 0 {
		t.Errorf("dangling after the next sync: %v", bad)
	}
	assertConvergedNoDangling(t, a, b)
}

// A chain of folders and a key, deleted and collected while an unpushed host refers to the deepest
// folder and the key: the prune keeps all of them, not only what the host names.
func TestPropCollectedChainOfAReferencedFolder(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1} {
		f := newFaultServer(t, limit)
		a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
		a.sync()
		b.sync()
		p := a.space(true).ID
		f1 := model.Folder{ID: storage.ID(), Name: "f1", Meta: model.Meta{Scope: p}}
		f2 := model.Folder{ID: storage.ID(), Name: "f2", ParentID: f1.ID, Meta: model.Meta{Scope: p}}
		f3 := model.Folder{ID: storage.ID(), Name: "f3", ParentID: f2.ID, Meta: model.Meta{Scope: p}}
		k := model.Key{ID: storage.ID(), Name: "k", Private: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n-----END OPENSSH PRIVATE KEY-----\n", Meta: model.Meta{Scope: p}}
		for _, e := range []error{a.st.SaveFolder(f1), a.st.SaveFolder(f2), a.st.SaveFolder(f3), a.st.SaveKey(k)} {
			if e != nil {
				t.Fatal(e)
			}
		}
		h := newConn(p, "h")
		a.save(h)
		a.sync()
		b.sync()
		a.del("folder", f3.ID)
		a.del("folder", f2.ID)
		a.del("folder", f1.ID)
		a.del("key", k.ID)
		a.sync()
		f.s.Collect(f.s.Now().Add(1e15))
		hb := b.conn(h.ID)
		hb.FolderID = f3.ID
		hb.Auth, hb.KeyID = "key", k.ID
		b.save(hb)
		assertConvergedNoDangling(t, a, b)
		if _, e := a.st.Connection(h.ID); e != nil {
			t.Errorf("limit %d: host missing on a: %v", limit, e)
		}
	}
}

// TestPropLostCreateReplyThenDeletedElsewhere with a secret: a secret changed after the lost reply is
// an edit and wins; an edit reverted to what was sent is none.
func TestPropLostCreateReplyWithSecretThenDeletedElsewhere(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"none", "secret", "revert", "data+secret"} {
		f := newFaultServer(t, 0)
		a, b := newDevice(t, f.url, "alice"), newDevice(t, f.url, "alice")
		a.sync()
		b.sync()
		p := a.space(true).ID
		h := newConn(p, "x")
		pw := "pw1"
		if e := a.st.SaveConnection(h, &pw); e != nil {
			t.Fatal(e)
		}
		f.lose.Store("reply")
		if _, e := a.g.Sync(context.Background()); e == nil {
			t.Fatal("the lost reply did not fail the sync")
		}
		switch mode {
		case "secret":
			pw2 := "pw2"
			if e := a.st.SaveConnection(a.conn(h.ID), &pw2); e != nil {
				t.Fatal(e)
			}
		case "revert":
			c := a.conn(h.ID)
			c.Port = 2222
			a.save(c)
			c.Port = 22
			a.save(c)
		case "data+secret":
			c := a.conn(h.ID)
			c.Port = 2222
			pw2 := "pw2"
			if e := a.st.SaveConnection(c, &pw2); e != nil {
				t.Fatal(e)
			}
		}
		b.sync()
		b.del("connection", h.ID)
		b.sync()
		a.sync()
		b.sync()
		wantGone := mode == "none" || mode == "revert"
		for i, d := range []*device{a, b} {
			_, e := d.st.Connection(h.ID)
			if wantGone != (e != nil) {
				t.Errorf("mode %s device %d: gone=%v want %v", mode, i, e != nil, wantGone)
			}
		}
		assertConvergedNoDangling(t, a, b)
	}
}
