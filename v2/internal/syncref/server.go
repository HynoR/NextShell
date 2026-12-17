// Package syncref is an in-memory reference implementation of Sync API v1, the server side of
// docs/v2/SYNC-PROTOCOL.md. It exists to test the NextShell client and to run the conformance suite
// (package synctest) against; it keeps nothing on disk and is not the cloud SSH panel.
package syncref

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/scrypt"
	"nextshell.dev/v2/syncapi"
)

type account struct {
	id, name, role string
	salt, hash     []byte
	failures       []time.Time
}

type device struct {
	id, name, account string
	verifier          [32]byte
	created, seen     time.Time
	revoked           bool
}

type record struct {
	syncapi.Record
	seq     int64
	deleted time.Time
}

type space struct {
	id, name string
	owner    string // the account of a personal space; "" for a shared one
	viewers  map[string]bool
	seq      int64 // the last change's sequence number
	minSeq   int64 // changes after an older cursor are gone (tombstones collected)
	records  map[string]*record
}

// ticket is a browser sign-in someone approved, until it is traded for a token.
type ticket struct {
	account, challenge, device string
	expires                    time.Time
}

// Server is the reference server. Now is its clock (tests move it). Login is what /info names as the ways to
// sign in, and the only ones that work.
type Server struct {
	mu       sync.Mutex
	accounts map[string]*account // by id
	byName   map[string]*account
	devices  map[string]*device // by id
	spaces   map[string]*space
	tickets  map[string]ticket
	Now      func() time.Time
	Login    []string
}

func New() *Server {
	return &Server{accounts: map[string]*account{}, byName: map[string]*account{}, devices: map[string]*device{},
		spaces: map[string]*space{}, tickets: map[string]ticket{}, Now: time.Now, Login: []string{syncapi.LoginPassword, syncapi.LoginBrowser}}
}

// AddAccount creates an account with a role and its personal space; it returns the account's ID.
// Account management is the panel's, not the protocol's, so this is a Go method and not an endpoint.
func (s *Server) AddAccount(name, password, role string) (string, error) {
	if role != syncapi.RoleAdmin && role != syncapi.RoleMember {
		return "", errors.New("role must be admin or member")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	h, e := hashPassword(password, salt)
	if e != nil {
		return "", e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byName[name] != nil {
		return "", errors.New("account exists")
	}
	a := &account{id: uuid.NewString(), name: name, role: role, salt: salt, hash: h}
	s.accounts[a.id], s.byName[name] = a, a
	p := &space{id: uuid.NewString(), name: "私人", owner: a.id, viewers: map[string]bool{}, records: map[string]*record{}}
	s.spaces[p.id] = p
	return a.id, nil
}

// SetRole changes an account's role.
func (s *Server) SetRole(name, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.byName[name]; a != nil {
		a.role = role
	}
}

// Collect drops tombstones older than the retention (90 days by Now) and makes older cursors expire.
func (s *Server) Collect(before time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sp := range s.spaces {
		for k, r := range sp.records {
			if r.Deleted && r.deleted.Before(before) {
				delete(sp.records, k)
				if r.seq > sp.minSeq {
					sp.minSeq = r.seq
				}
			}
		}
	}
}

func hashPassword(pw string, salt []byte) ([]byte, error) {
	return scrypt.Key([]byte(pw), salt, 1<<14, 8, 1, 32)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, syncapi.Prefix)
	if !ok {
		fail(w, http.StatusNotFound, syncapi.ErrNotFound)
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, syncapi.MaxBody)
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/info" && r.Method == http.MethodGet:
		reply(w, http.StatusOK, syncapi.Info{API: syncapi.API, Server: "nextshell syncref", Login: s.Login})
		return
	case path == "/auth/device" && r.Method == http.MethodPost:
		if !slices.Contains(s.Login, syncapi.LoginPassword) {
			fail(w, http.StatusForbidden, syncapi.ErrBrowserOnly)
			return
		}
		s.login(w, r)
		return
	case path == "/auth/ticket" && r.Method == http.MethodPost && slices.Contains(s.Login, syncapi.LoginBrowser):
		s.loginTicket(w, r)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, d, code := s.authenticate(r)
	if a == nil {
		fail(w, http.StatusUnauthorized, code)
		return
	}
	d.seen = s.Now()
	switch {
	case path == "/me" && r.Method == http.MethodGet:
		reply(w, http.StatusOK, syncapi.Me{ID: a.id, Name: a.name, Role: a.role})
	case path == "/devices" && r.Method == http.MethodGet:
		s.listDevices(w, a, d)
	case len(parts) == 2 && parts[0] == "devices" && r.Method == http.MethodDelete:
		s.revoke(w, a, parts[1])
	case path == "/spaces" && r.Method == http.MethodGet:
		s.listSpaces(w, a)
	case path == "/spaces" && r.Method == http.MethodPost:
		s.createSpace(w, r, a)
	case len(parts) == 2 && parts[0] == "spaces":
		s.spaceItem(w, r, a, parts[1])
	case len(parts) == 3 && parts[0] == "spaces":
		sp, ok := s.spaces[parts[1]]
		if !ok {
			fail(w, http.StatusNotFound, syncapi.ErrSpaceNotFound)
			return
		}
		switch {
		case parts[2] == "viewers":
			s.viewers(w, r, a, sp)
		case parts[2] == "changes" && r.Method == http.MethodGet:
			s.changes(w, r, a, sp)
		case parts[2] == "records" && r.Method == http.MethodPost:
			s.push(w, r, a, sp)
		default:
			fail(w, http.StatusNotFound, syncapi.ErrNotFound)
		}
	default:
		fail(w, http.StatusNotFound, syncapi.ErrNotFound)
	}
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code string) {
	reply(w, status, syncapi.Error{Code: code})
}

func failField(w http.ResponseWriter, status int, code, field string) {
	reply(w, status, syncapi.Error{Code: code, Field: field})
}

// decode reads a JSON body strictly; false means it answered already.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, e := io.ReadAll(r.Body)
	if e != nil {
		var mb *http.MaxBytesError
		if errors.As(e, &mb) {
			fail(w, http.StatusRequestEntityTooLarge, syncapi.ErrTooLarge)
		} else {
			fail(w, http.StatusBadRequest, syncapi.ErrBadRequest)
		}
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		fail(w, http.StatusBadRequest, syncapi.ErrBadRequest)
		return false
	}
	return true
}

func verifier(token string) ([32]byte, bool) {
	b, e := base64.RawURLEncoding.DecodeString(token)
	if e != nil || len(b) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(b), true
}

func (s *Server) authenticate(r *http.Request) (*account, *device, string) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, nil, syncapi.ErrTokenInvalid
	}
	v, ok := verifier(tok)
	if !ok {
		return nil, nil, syncapi.ErrTokenInvalid
	}
	for _, d := range s.devices {
		if subtle.ConstantTimeCompare(d.verifier[:], v[:]) == 1 {
			if d.revoked {
				return nil, nil, syncapi.ErrTokenRevoked
			}
			return s.accounts[d.account], d, ""
		}
	}
	return nil, nil, syncapi.ErrTokenInvalid
}

const maxFailures, failureWindow = 5, time.Minute

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var l syncapi.DeviceLogin
	if !decode(w, r, &l) {
		return
	}
	s.mu.Lock()
	a := s.byName[l.User]
	if a != nil {
		now := s.Now()
		recent := a.failures[:0]
		for _, t := range a.failures {
			if now.Sub(t) < failureWindow {
				recent = append(recent, t)
			}
		}
		a.failures = recent
		if len(recent) >= maxFailures {
			retry := int(failureWindow.Seconds()-now.Sub(recent[0]).Seconds()) + 1
			s.mu.Unlock()
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			reply(w, http.StatusTooManyRequests, syncapi.Error{Code: syncapi.ErrRateLimited, RetryAfter: retry})
			return
		}
	}
	s.mu.Unlock()
	// Hash outside the lock; an unknown user hashes too, so timing does not tell names apart.
	salt, want := make([]byte, 16), []byte(nil)
	if a != nil {
		salt, want = a.salt, a.hash
	}
	got, _ := hashPassword(l.Password, salt)
	s.mu.Lock()
	defer s.mu.Unlock()
	if a == nil || subtle.ConstantTimeCompare(got, want) != 1 {
		if a != nil {
			a.failures = append(a.failures, s.Now())
		}
		fail(w, http.StatusUnauthorized, syncapi.ErrBadCredentials)
		return
	}
	a.failures = nil
	s.addDevice(w, a, l.DeviceName)
}

const ticketLife = time.Minute

// Approve does what the panel's page at rawURL (syncapi.BrowserLogin.URL) does once account name is signed in
// there and clicks 允许: it returns the ticket. The reference has no web page, so this is a Go method.
func (s *Server) Approve(name, rawURL string) (string, error) {
	u, e := url.Parse(rawURL)
	if e != nil || !strings.HasSuffix(u.Path, "/connect") {
		return "", errors.New("not a sign-in URL")
	}
	q := u.Query()
	if sum, e := base64.RawURLEncoding.DecodeString(q.Get("challenge")); e != nil || len(sum) != sha256.Size {
		return "", errors.New("bad challenge")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.byName[name]
	if a == nil {
		return "", errors.New("no such account")
	}
	id := randomText()
	s.tickets[id] = ticket{account: a.id, challenge: q.Get("challenge"), device: q.Get("device"), expires: s.Now().Add(ticketLife)}
	return id, nil
}

// loginTicket trades a ticket for a device token. Whatever comes of it, the ticket is spent.
func (s *Server) loginTicket(w http.ResponseWriter, r *http.Request) {
	var l syncapi.TicketLogin
	if !decode(w, r, &l) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[l.Ticket]
	delete(s.tickets, l.Ticket)
	a := s.accounts[t.account]
	if !ok || a == nil || !s.Now().Before(t.expires) ||
		subtle.ConstantTimeCompare([]byte(syncapi.Challenge(l.Verifier)), []byte(t.challenge)) != 1 {
		fail(w, http.StatusUnauthorized, syncapi.ErrBadTicket)
		return
	}
	s.addDevice(w, a, t.device)
}

func randomText() string {
	raw := make([]byte, 32)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// addDevice signs a new device of a in and answers with its token; s.mu is held.
func (s *Server) addDevice(w http.ResponseWriter, a *account, name string) {
	raw := make([]byte, 32)
	rand.Read(raw)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "NextShell"
	}
	d := &device{id: uuid.NewString(), name: name, account: a.id, verifier: sha256.Sum256(raw), created: s.Now()}
	s.devices[d.id] = d
	reply(w, http.StatusOK, syncapi.DeviceToken{Token: base64.RawURLEncoding.EncodeToString(raw), DeviceID: d.id,
		Account: syncapi.Account{ID: a.id, Name: a.name}})
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func (s *Server) listDevices(w http.ResponseWriter, a *account, cur *device) {
	out := syncapi.Devices{Devices: []syncapi.Device{}}
	for _, d := range s.devices {
		if d.account == a.id && !d.revoked {
			out.Devices = append(out.Devices, syncapi.Device{ID: d.id, Name: d.name, CreatedAt: stamp(d.created),
				LastSeenAt: stamp(d.seen), Current: d == cur})
		}
	}
	sort.Slice(out.Devices, func(i, j int) bool { return out.Devices[i].CreatedAt < out.Devices[j].CreatedAt })
	reply(w, http.StatusOK, out)
}

func (s *Server) revoke(w http.ResponseWriter, a *account, id string) {
	d := s.devices[id]
	if d == nil || d.revoked || (d.account != a.id && a.role != syncapi.RoleAdmin) {
		fail(w, http.StatusNotFound, syncapi.ErrNotFound)
		return
	}
	d.revoked = true
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) visible(a *account, sp *space) bool {
	if sp.owner != "" {
		return sp.owner == a.id
	}
	return a.role == syncapi.RoleAdmin || sp.viewers[a.id]
}

func (s *Server) writable(a *account, sp *space) bool {
	if sp.owner != "" {
		return sp.owner == a.id
	}
	return a.role == syncapi.RoleAdmin
}

func (s *Server) view(a *account, sp *space) syncapi.Space {
	return syncapi.Space{ID: sp.id, Name: sp.name, Personal: sp.owner != "", Writable: s.writable(a, sp), Cursor: syncapi.PlainCursor(sp.seq)}
}

func (s *Server) listSpaces(w http.ResponseWriter, a *account) {
	out := syncapi.Spaces{Spaces: []syncapi.Space{}}
	for _, sp := range s.spaces {
		if s.visible(a, sp) {
			out.Spaces = append(out.Spaces, s.view(a, sp))
		}
	}
	sort.Slice(out.Spaces, func(i, j int) bool {
		x, y := out.Spaces[i], out.Spaces[j]
		if x.Personal != y.Personal {
			return x.Personal
		}
		return x.Name < y.Name
	})
	reply(w, http.StatusOK, out)
}

func validName(n string) bool {
	n = strings.TrimSpace(n)
	return n != "" && len(n) <= 200
}

func (s *Server) createSpace(w http.ResponseWriter, r *http.Request, a *account) {
	if a.role != syncapi.RoleAdmin {
		fail(w, http.StatusForbidden, syncapi.ErrAdminOnly)
		return
	}
	var n syncapi.NewSpace
	if !decode(w, r, &n) {
		return
	}
	if !validName(n.Name) {
		failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "name")
		return
	}
	sp := &space{id: uuid.NewString(), name: strings.TrimSpace(n.Name), viewers: map[string]bool{}, records: map[string]*record{}}
	s.spaces[sp.id] = sp
	reply(w, http.StatusCreated, s.view(a, sp))
}

// spaceItem is PATCH and DELETE on a shared space.
func (s *Server) spaceItem(w http.ResponseWriter, r *http.Request, a *account, id string) {
	sp, ok := s.spaces[id]
	if !ok || !s.visible(a, sp) {
		fail(w, http.StatusNotFound, syncapi.ErrSpaceNotFound)
		return
	}
	if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
		fail(w, http.StatusNotFound, syncapi.ErrNotFound)
		return
	}
	if sp.owner != "" || a.role != syncapi.RoleAdmin {
		fail(w, http.StatusForbidden, syncapi.ErrAdminOnly)
		return
	}
	if r.Method == http.MethodDelete {
		delete(s.spaces, id)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var n syncapi.NewSpace
	if !decode(w, r, &n) {
		return
	}
	if !validName(n.Name) {
		failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "name")
		return
	}
	sp.name = strings.TrimSpace(n.Name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) viewers(w http.ResponseWriter, r *http.Request, a *account, sp *space) {
	if !s.visible(a, sp) {
		fail(w, http.StatusNotFound, syncapi.ErrSpaceNotFound)
		return
	}
	if sp.owner != "" || a.role != syncapi.RoleAdmin {
		fail(w, http.StatusForbidden, syncapi.ErrAdminOnly)
		return
	}
	switch r.Method {
	case http.MethodGet:
		out := syncapi.Viewers{Viewers: []syncapi.Account{}}
		for id := range sp.viewers {
			if v := s.accounts[id]; v != nil {
				out.Viewers = append(out.Viewers, syncapi.Account{ID: v.id, Name: v.name})
			}
		}
		sort.Slice(out.Viewers, func(i, j int) bool { return out.Viewers[i].Name < out.Viewers[j].Name })
		reply(w, http.StatusOK, out)
	case http.MethodPut:
		var set syncapi.SetViewers
		if !decode(w, r, &set) {
			return
		}
		next := map[string]bool{}
		for _, id := range set.Accounts {
			if s.accounts[id] == nil {
				failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "accounts")
				return
			}
			next[id] = true
		}
		sp.viewers = next
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusNotFound, syncapi.ErrNotFound)
	}
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request, a *account, sp *space) {
	if !s.visible(a, sp) {
		fail(w, http.StatusForbidden, syncapi.ErrNotMember)
		return
	}
	var after int64
	scan := true // a read from the start, or a later page of one
	if v := r.URL.Query().Get("after"); v != "" {
		n, sc, ok := syncapi.ParseCursor(v)
		if !ok || n > sp.seq {
			failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "after")
			return
		}
		if !sc && n < sp.minSeq {
			fail(w, http.StatusGone, syncapi.ErrCursorExpired)
			return
		}
		after, scan = n, sc
	}
	limit := syncapi.DefaultPage
	if v := r.URL.Query().Get("limit"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 {
			failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "limit")
			return
		}
		limit = min(n, syncapi.MaxPage)
	}
	var rs []*record
	for _, rec := range sp.records {
		if rec.seq > after {
			rs = append(rs, rec)
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].seq < rs[j].seq })
	out := syncapi.Changes{Records: []syncapi.Record{}, Cursor: syncapi.PlainCursor(after)}
	if after == 0 && len(rs) == 0 {
		out.Cursor = syncapi.PlainCursor(sp.seq)
	}
	size := 0
	for i, rec := range rs {
		// A page ends at limit records or about PageBytes of data and secrets (§5.2), never empty.
		if i == limit || i > 0 && size+rec.Size() > syncapi.PageBytes {
			out.More = true
			break
		}
		size += rec.Size()
		out.Records = append(out.Records, rec.Record)
		out.Cursor = syncapi.PlainCursor(rec.seq)
		if scan {
			out.Cursor = syncapi.ScanCursor(rec.seq)
		}
	}
	if !out.More {
		out.Cursor = syncapi.PlainCursor(sp.seq)
	}
	reply(w, http.StatusOK, out)
}

func key(kind, id string) string { return kind + ":" + id }

func (s *Server) push(w http.ResponseWriter, r *http.Request, a *account, sp *space) {
	if !s.visible(a, sp) {
		fail(w, http.StatusForbidden, syncapi.ErrNotMember)
		return
	}
	if !s.writable(a, sp) {
		fail(w, http.StatusForbidden, syncapi.ErrReadOnly)
		return
	}
	var p syncapi.Push
	if !decode(w, r, &p) {
		return
	}
	if len(p.Changes) == 0 || len(p.Changes) > syncapi.MaxBatch {
		failField(w, http.StatusBadRequest, syncapi.ErrBadRequest, "changes")
		return
	}
	out := syncapi.PushResult{Results: make([]syncapi.Result, 0, len(p.Changes))}
	// A folder may take a name a later change gives up (§5.3). If that change does not go through
	// after all, the push is undone and made again without this allowance.
	records, seq := maps.Clone(sp.records), sp.seq
	var early []string
	for i, c := range p.Changes {
		out.Results = append(out.Results, s.apply(a, sp, c, p.Changes[i+1:], &early))
	}
	if !settled(sp, early) {
		sp.records, sp.seq, out.Results = records, seq, out.Results[:0]
		for _, c := range p.Changes {
			out.Results = append(out.Results, s.apply(a, sp, c, nil, &early))
		}
	}
	out.Cursor = syncapi.PlainCursor(sp.seq)
	reply(w, http.StatusOK, out)
}

// apply judges one change; later and early are folderFits'.
func (s *Server) apply(a *account, sp *space, c syncapi.Change, later []syncapi.Change, early *[]string) syncapi.Result {
	res := syncapi.Result{Kind: c.Kind, ID: c.ID}
	reject := func(code, field string) syncapi.Result {
		res.Status, res.Error, res.Field = syncapi.StatusRejected, code, field
		return res
	}
	if !syncapi.ValidKind(c.Kind) {
		return reject(syncapi.ErrInvalidRecord, "kind")
	}
	if _, e := uuid.Parse(c.ID); e != nil {
		return reject(syncapi.ErrInvalidRecord, "id")
	}
	if c.BaseRevision < 0 {
		return reject(syncapi.ErrInvalidRecord, "baseRevision")
	}
	var data map[string]json.RawMessage
	if c.Deleted {
		if len(c.Data) > 0 || c.Secret != nil {
			return reject(syncapi.ErrInvalidRecord, "data")
		}
	} else {
		if json.Unmarshal(c.Data, &data) != nil || data == nil {
			return reject(syncapi.ErrInvalidRecord, "data")
		}
		if c.Secret != nil && !syncapi.HasSecret(c.Kind) {
			return reject(syncapi.ErrInvalidRecord, "secret")
		}
		if c.Size() > syncapi.MaxRecord {
			return reject(syncapi.ErrTooLarge, "data")
		}
		for field, kind := range syncapi.RefFields {
			raw, ok := data[field]
			if !ok {
				continue
			}
			var id string
			if json.Unmarshal(raw, &id) != nil {
				return reject(syncapi.ErrInvalidRecord, field)
			}
			if id == "" {
				continue
			}
			ref := sp.records[key(kind, id)]
			if ref == nil || ref.Deleted {
				return reject(syncapi.ErrBadReference, field)
			}
		}
	}
	k := key(c.Kind, c.ID)
	cur := sp.records[k]
	var have int64
	if cur != nil {
		have = cur.Revision
	}
	if have != c.BaseRevision {
		res.Status = syncapi.StatusConflict
		if cur != nil {
			cp := cur.Record
			res.Current = &cp
		}
		return res
	}
	if c.Deleted && cur == nil {
		return reject(syncapi.ErrInvalidRecord, "deleted")
	}
	if c.Kind == "folder" && !c.Deleted {
		if code, field := folderFits(sp, c, cur, later, early); code != "" {
			return reject(code, field)
		}
	}
	now := s.Now()
	sp.seq++
	next := &record{seq: sp.seq, Record: syncapi.Record{Kind: c.Kind, ID: c.ID, Revision: have + 1, UpdatedAt: stamp(now),
		UpdatedBy: syncapi.Account{ID: a.id, Name: a.name}, Deleted: c.Deleted}}
	if c.Deleted {
		next.deleted = now
	} else {
		next.Data = append(json.RawMessage(nil), c.Data...)
		if c.Secret != nil {
			v := *c.Secret
			next.Secret = &v
		}
	}
	sp.records[k] = next
	res.Status, res.Revision = syncapi.StatusOK, next.Revision
	return res
}

type folderNode struct {
	ParentID string `json:"parentId"`
	Name     string `json:"name"`
}

func folderOf(raw json.RawMessage) (f folderNode) {
	json.Unmarshal(raw, &f)
	return f
}

// folderFits is the tree check of §5.3: a folder write that moves the folder under itself is
// rejected folder_cycle (parentId), one that takes another folder's name in the same parent
// duplicate_name (name), unless one of the push's later changes gives the name up (c.ID is then added
// to early). A write that neither moves nor renames the folder is not checked.
func folderFits(sp *space, c syncapi.Change, cur *record, later []syncapi.Change, early *[]string) (code, field string) {
	f := folderOf(c.Data)
	moved, renamed := true, true
	if cur != nil && !cur.Deleted {
		old := folderOf(cur.Data)
		moved, renamed = old.ParentID != f.ParentID, old.Name != f.Name
	}
	if moved {
		for p, n := f.ParentID, 0; p != "" && n < 64; n++ {
			if p == c.ID {
				return syncapi.ErrFolderCycle, "parentId"
			}
			next := sp.records[key("folder", p)]
			if next == nil || next.Deleted {
				break
			}
			p = folderOf(next.Data).ParentID
		}
	}
	if moved || renamed {
		for _, o := range sp.records {
			if o.Kind != "folder" || o.Deleted || o.ID == c.ID {
				continue
			}
			if folderOf(o.Data) != f {
				continue
			}
			i := slices.IndexFunc(later, func(l syncapi.Change) bool { return l.Kind == "folder" && l.ID == o.ID })
			if i < 0 || !later[i].Deleted && folderOf(later[i].Data) == f {
				return syncapi.ErrDuplicateName, "name"
			}
			*early = append(*early, c.ID)
		}
	}
	return "", ""
}

// settled reports whether every name taken early was given up by the end of the push.
func settled(sp *space, early []string) bool {
	for _, id := range early {
		f := sp.records[key("folder", id)]
		if f == nil || f.Deleted {
			continue
		}
		for _, o := range sp.records {
			if o.Kind == "folder" && !o.Deleted && o.ID != id && folderOf(o.Data) == folderOf(f.Data) {
				return false
			}
		}
	}
	return true
}
