// Package synctest is the black-box conformance suite of Sync API v1 (docs/v2/SYNC-PROTOCOL.md).
// Any server that implements the protocol runs it: give Run a base URL and three accounts its
// administrator made beforehand. NextShell runs it against the in-memory reference (package syncref);
// the cloud SSH panel runs it in its own CI.
package synctest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"nextshell.dev/v2/syncapi"
)

// Login is one account the server already has.
type Login struct{ User, Password string }

// Env is the server under test. Admin and Admin2 have the admin role, Member the member role; the suite
// creates and deletes shared spaces of its own and writes only into those and the accounts' personal
// spaces. Options configure the client (pinning, roots); Revoke, Collect may be nil.
type Env struct {
	BaseURL string
	Admin   Login
	Admin2  Login
	Member  Login
	Options syncapi.Options
	// Approve, when set, acts as user l approving b in the browser (SYNC-PROTOCOL.md §3.1: open b.URL, sign
	// in, 允许) and returns the ticket the panel gives. Without it the browser sign-in is not tested.
	Approve func(t *testing.T, l Login, b syncapi.BrowserLogin) (ticket string)
	// Collect, when set, makes the server drop tombstones older than before, so cursor expiry can be tested.
	Collect func(before time.Time)
}

type actor struct {
	t *testing.T
	c *syncapi.Client
	m syncapi.Me
}

func login(t *testing.T, env Env, l Login, device string) *actor {
	t.Helper()
	c, e := syncapi.New(env.BaseURL, "", env.Options)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if _, e := c.Info(ctx); e != nil {
		t.Fatalf("info: %v", e)
	}
	tok, e := c.Login(ctx, syncapi.DeviceLogin{User: l.User, Password: l.Password, DeviceName: device})
	if e != nil {
		t.Fatalf("login %s: %v", l.User, e)
	}
	if tok.Token == "" || tok.DeviceID == "" || tok.Account.Name != l.User {
		t.Fatalf("login %s: bad token reply %+v", l.User, tok)
	}
	m, e := c.Me(ctx)
	if e != nil {
		t.Fatalf("me: %v", e)
	}
	return &actor{t: t, c: c, m: m}
}

func wantCode(t *testing.T, e error, status int, code string) {
	t.Helper()
	se, ok := e.(*syncapi.Error)
	if !ok || se.Status != status || se.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, e)
	}
}

func data(v map[string]any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func str(s string) *string { return &s }

func (a *actor) personal() syncapi.Space {
	a.t.Helper()
	ss, e := a.c.Spaces(context.Background())
	if e != nil {
		a.t.Fatal(e)
	}
	for _, s := range ss {
		if s.Personal {
			if !s.Writable {
				a.t.Fatal("a personal space must be writable by its owner")
			}
			return s
		}
	}
	a.t.Fatal("no personal space")
	return syncapi.Space{}
}

func (a *actor) push(space string, cs ...syncapi.Change) []syncapi.Result {
	a.t.Helper()
	r, e := a.c.Push(context.Background(), space, cs)
	if e != nil {
		a.t.Fatalf("push: %v", e)
	}
	return r.Results
}

func (a *actor) all(space, after string) ([]syncapi.Record, string) {
	a.t.Helper()
	var out []syncapi.Record
	for {
		ch, e := a.c.Changes(context.Background(), space, after, 2) // small pages exercise paging
		if e != nil {
			a.t.Fatalf("changes: %v", e)
		}
		out = append(out, ch.Records...)
		after = ch.Cursor
		if !ch.More {
			return out, after
		}
	}
}

func find(rs []syncapi.Record, id string) *syncapi.Record {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].ID == id {
			return &rs[i]
		}
	}
	return nil
}

// browserLogin is §3.1: a ticket buys one token, for the client that has the verifier, once.
func browserLogin(t *testing.T, env Env) {
	ctx := context.Background()
	const device = "suite browser 设备 & co"
	start := func(t *testing.T) (*syncapi.Client, syncapi.BrowserLogin) {
		t.Helper()
		c, e := syncapi.New(env.BaseURL, "", env.Options)
		if e != nil {
			t.Fatal(e)
		}
		return c, c.NewBrowserLogin(50000, device)
	}
	spent := func(t *testing.T, c *syncapi.Client, l syncapi.TicketLogin) {
		t.Helper()
		_, e := c.LoginTicket(ctx, l)
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrBadTicket)
	}

	t.Run("sign in, once", func(t *testing.T) {
		c, b := start(t)
		i, e := c.Info(ctx)
		if e != nil || !slices.Contains(i.Login, syncapi.LoginBrowser) {
			t.Fatalf("info does not name the browser: %+v %v", i, e)
		}
		l := syncapi.TicketLogin{Ticket: env.Approve(t, env.Member, b), Verifier: b.Verifier}
		tok, e := c.LoginTicket(ctx, l)
		if e != nil || tok.Token == "" || tok.DeviceID == "" || tok.Account.Name != env.Member.User {
			t.Fatalf("ticket reply: device %q account %+v: %v", tok.DeviceID, tok.Account, e)
		}
		if m, e := c.Me(ctx); e != nil || m.ID != tok.Account.ID || m.Role != syncapi.RoleMember {
			t.Fatalf("me with the new token: %+v %v", m, e)
		}
		ds, e := c.Devices(ctx)
		if e != nil || !slices.ContainsFunc(ds, func(d syncapi.Device) bool {
			return d.Current && d.ID == tok.DeviceID && d.Name == device
		}) {
			t.Fatalf("the device is not listed under the name the user approved: %+v %v", ds, e)
		}
		again, _ := start(t)
		spent(t, again, l)
		if _, e := c.Me(ctx); e != nil {
			t.Fatalf("trying the ticket again logged the device out: %v", e)
		}
	})
	t.Run("wrong verifier", func(t *testing.T) {
		c, b := start(t)
		ticket := env.Approve(t, env.Member, b)
		_, other := start(t)
		spent(t, c, syncapi.TicketLogin{Ticket: ticket, Verifier: other.Verifier})
		spent(t, c, syncapi.TicketLogin{Ticket: ticket, Verifier: b.Verifier}) // the wrong one spent it
	})
	t.Run("unknown ticket", func(t *testing.T) {
		c, b := start(t)
		_, other := start(t)
		spent(t, c, syncapi.TicketLogin{Ticket: other.State, Verifier: b.Verifier}) // well formed, never issued
	})
}

// Run runs the suite.
func Run(t *testing.T, env Env) {
	ctx := context.Background()

	t.Run("info and transport", func(t *testing.T) {
		c, e := syncapi.New(env.BaseURL, "", env.Options)
		if e != nil {
			t.Fatal(e)
		}
		i, e := c.Info(ctx)
		if e != nil || i.API != syncapi.API || len(i.Login) == 0 {
			t.Fatalf("info: %+v %v", i, e)
		}
		_, e = c.Me(ctx)
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrTokenInvalid)
		c.Token = "not-a-token"
		_, e = c.Spaces(ctx)
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrTokenInvalid)
	})

	t.Run("login", func(t *testing.T) {
		c, _ := syncapi.New(env.BaseURL, "", env.Options)
		_, e := c.Login(ctx, syncapi.DeviceLogin{User: env.Member.User, Password: env.Member.Password + "x", DeviceName: "t"})
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrBadCredentials)
		_, e = c.Login(ctx, syncapi.DeviceLogin{User: "nobody-" + uuid.NewString(), Password: "x", DeviceName: "t"})
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrBadCredentials)
		a := login(t, env, env.Admin, "suite admin")
		m := login(t, env, env.Member, "suite member")
		if a.m.Role != syncapi.RoleAdmin || m.m.Role != syncapi.RoleMember {
			t.Fatalf("roles: %q %q", a.m.Role, m.m.Role)
		}
	})

	if env.Approve != nil {
		t.Run("browser login", func(t *testing.T) { browserLogin(t, env) })
	}

	t.Run("devices and revocation", func(t *testing.T) {
		one := login(t, env, env.Member, "suite one")
		two := login(t, env, env.Member, "suite two")
		ds, e := one.c.Devices(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var twoID string
		current := 0
		for _, d := range ds {
			if d.Current {
				current++
			}
			if d.Name == "suite two" {
				twoID = d.ID
			}
		}
		if current != 1 || twoID == "" {
			t.Fatalf("devices: %+v", ds)
		}
		if e := one.c.RevokeDevice(ctx, twoID); e != nil {
			t.Fatal(e)
		}
		_, e = two.c.Spaces(ctx)
		wantCode(t, e, http.StatusUnauthorized, syncapi.ErrTokenRevoked)
		if _, e := one.c.Spaces(ctx); e != nil {
			t.Fatalf("revoking another device logged this one out: %v", e)
		}
		// Another member's device is not this member's to revoke.
		other := login(t, env, env.Admin2, "suite other")
		ods, _ := other.c.Devices(ctx)
		for _, d := range ods {
			if d.Current {
				wantCode(t, one.c.RevokeDevice(ctx, d.ID), http.StatusNotFound, syncapi.ErrNotFound)
			}
		}
	})

	t.Run("personal space is private and writable", func(t *testing.T) {
		m := login(t, env, env.Member, "suite member")
		a := login(t, env, env.Admin, "suite admin")
		p := m.personal()
		id := uuid.NewString()
		r := m.push(p.ID, syncapi.Change{Kind: "command", ID: id, Data: data(map[string]any{"id": id, "name": "df", "text": "df -h"})})
		if r[0].Status != syncapi.StatusOK || r[0].Revision != 1 {
			t.Fatalf("member write to personal space: %+v", r[0])
		}
		ass, _ := a.c.Spaces(ctx)
		for _, s := range ass {
			if s.ID == p.ID {
				t.Fatal("an admin sees another account's personal space")
			}
		}
		_, e := a.c.Changes(ctx, p.ID, "", 0)
		if se, ok := e.(*syncapi.Error); !ok || (se.Code != syncapi.ErrNotMember && se.Code != syncapi.ErrSpaceNotFound) {
			t.Fatalf("admin read another's personal space: %v", e)
		}
		wantCode(t, m.c.RenameSpace(ctx, p.ID, "x"), http.StatusForbidden, syncapi.ErrAdminOnly)
	})

	t.Run("roles on shared spaces", func(t *testing.T) {
		a := login(t, env, env.Admin, "suite admin")
		m := login(t, env, env.Member, "suite member")
		_, e := m.c.CreateSpace(ctx, "suite member space")
		wantCode(t, e, http.StatusForbidden, syncapi.ErrAdminOnly)
		sp, e := a.c.CreateSpace(ctx, "suite shared "+uuid.NewString()[:8])
		if e != nil || sp.Personal || !sp.Writable {
			t.Fatalf("create: %+v %v", sp, e)
		}
		defer a.c.DeleteSpace(ctx, sp.ID)
		host := uuid.NewString()
		r := a.push(sp.ID, syncapi.Change{Kind: "connection", ID: host,
			Data: data(map[string]any{"id": host, "name": "web", "host": "10.0.0.1", "port": 22}), Secret: str("pw")})
		if r[0].Status != syncapi.StatusOK {
			t.Fatalf("admin write: %+v", r[0])
		}
		// Not visible to the member until the admin says so.
		if _, e := m.c.Changes(ctx, sp.ID, "", 0); e == nil {
			t.Fatal("a member reads a shared space it cannot see")
		}
		if e := a.c.SetViewers(ctx, sp.ID, []string{m.m.ID}); e != nil {
			t.Fatal(e)
		}
		vs, _ := a.c.Viewers(ctx, sp.ID)
		if len(vs) != 1 || vs[0].ID != m.m.ID {
			t.Fatalf("viewers: %+v", vs)
		}
		_, e = m.c.Viewers(ctx, sp.ID)
		wantCode(t, e, http.StatusForbidden, syncapi.ErrAdminOnly)
		mss, _ := m.c.Spaces(ctx)
		var seen *syncapi.Space
		for i := range mss {
			if mss[i].ID == sp.ID {
				seen = &mss[i]
			}
		}
		if seen == nil || seen.Writable {
			t.Fatalf("member's view of the shared space: %+v", seen)
		}
		rs, _ := m.all(sp.ID, "")
		got := find(rs, host)
		if got == nil || got.Secret == nil || *got.Secret != "pw" {
			t.Fatalf("a member who can connect gets the host and its secret: %+v", got)
		}
		_, e = m.c.Push(ctx, sp.ID, []syncapi.Change{{Kind: "connection", ID: host, BaseRevision: 1,
			Data: data(map[string]any{"id": host, "name": "mine"})}})
		wantCode(t, e, http.StatusForbidden, syncapi.ErrReadOnly)
		wantCode(t, m.c.RenameSpace(ctx, sp.ID, "x"), http.StatusForbidden, syncapi.ErrAdminOnly)
		wantCode(t, m.c.DeleteSpace(ctx, sp.ID), http.StatusForbidden, syncapi.ErrAdminOnly)
		// Taking the member off the space takes the space away.
		if e := a.c.SetViewers(ctx, sp.ID, nil); e != nil {
			t.Fatal(e)
		}
		_, e = m.c.Changes(ctx, sp.ID, "", 0)
		wantCode(t, e, http.StatusForbidden, syncapi.ErrNotMember)
		if e := a.c.RenameSpace(ctx, sp.ID, "suite renamed"); e != nil {
			t.Fatal(e)
		}
	})

	t.Run("changes, revisions and conflicts", func(t *testing.T) {
		a := login(t, env, env.Admin, "suite admin")
		b := login(t, env, env.Admin2, "suite admin2")
		sp, e := a.c.CreateSpace(ctx, "suite sync "+uuid.NewString()[:8])
		if e != nil {
			t.Fatal(e)
		}
		defer a.c.DeleteSpace(ctx, sp.ID)
		folder, key, host := uuid.NewString(), uuid.NewString(), uuid.NewString()
		r := a.push(sp.ID,
			syncapi.Change{Kind: "folder", ID: folder, Data: data(map[string]any{"id": folder, "name": "生产"})},
			syncapi.Change{Kind: "key", ID: key, Data: data(map[string]any{"id": key, "name": "deploy", "public": "ssh-ed25519 AAAA"}),
				Secret: str(`{"private":"-----BEGIN"}`)},
			syncapi.Change{Kind: "connection", ID: host, Data: data(map[string]any{"id": host, "name": "web", "host": "10.0.0.1",
				"port": 22, "folderId": folder, "keyId": key})},
		)
		for _, x := range r {
			if x.Status != syncapi.StatusOK || x.Revision != 1 {
				t.Fatalf("a batch whose later changes refer to earlier ones: %+v", r)
			}
		}
		rs, cur := b.all(sp.ID, "")
		if len(rs) != 3 || find(rs, host).UpdatedBy.Name != env.Admin.User || find(rs, host).UpdatedAt == "" {
			t.Fatalf("full read: %+v", rs)
		}
		if more, next := b.all(sp.ID, cur); len(more) != 0 || next != cur {
			t.Fatalf("nothing changed, yet %d records and cursor %q→%q", len(more), cur, next)
		}
		// Both admins edit the host from revision 1: the first wins, the second conflicts and sees the first.
		r = a.push(sp.ID, syncapi.Change{Kind: "connection", ID: host, BaseRevision: 1,
			Data: data(map[string]any{"id": host, "name": "web-a", "host": "10.0.0.1", "port": 22, "folderId": folder, "keyId": key})})
		if r[0].Status != syncapi.StatusOK || r[0].Revision != 2 {
			t.Fatalf("first edit: %+v", r[0])
		}
		r = b.push(sp.ID, syncapi.Change{Kind: "connection", ID: host, BaseRevision: 1,
			Data: data(map[string]any{"id": host, "name": "web-b", "host": "10.0.0.1", "port": 22})})
		if r[0].Status != syncapi.StatusConflict || r[0].Current == nil || r[0].Current.Revision != 2 {
			t.Fatalf("stale edit: %+v", r[0])
		}
		var cd map[string]any
		json.Unmarshal(r[0].Current.Data, &cd)
		if cd["name"] != "web-a" {
			t.Fatalf("conflict carries the current record, got %v", cd["name"])
		}
		// A new record whose ID is taken conflicts too.
		r = b.push(sp.ID, syncapi.Change{Kind: "folder", ID: folder, Data: data(map[string]any{"id": folder, "name": "x"})})
		if r[0].Status != syncapi.StatusConflict {
			t.Fatalf("create over an existing record: %+v", r[0])
		}
		changed, cur2 := b.all(sp.ID, cur)
		if len(changed) != 1 || changed[0].ID != host || changed[0].Revision != 2 {
			t.Fatalf("incremental read: %+v", changed)
		}
		// Delete: a tombstone with no data or secret, then a write over it brings it back.
		r = a.push(sp.ID, syncapi.Change{Kind: "connection", ID: host, BaseRevision: 2, Deleted: true})
		if r[0].Status != syncapi.StatusOK || r[0].Revision != 3 {
			t.Fatalf("delete: %+v", r[0])
		}
		changed, _ = b.all(sp.ID, cur2)
		if len(changed) != 1 || !changed[0].Deleted || len(changed[0].Data) != 0 || changed[0].Secret != nil {
			t.Fatalf("tombstone: %+v", changed)
		}
		r = a.push(sp.ID, syncapi.Change{Kind: "connection", ID: host, BaseRevision: 3,
			Data: data(map[string]any{"id": host, "name": "web", "host": "10.0.0.1", "port": 22})})
		if r[0].Status != syncapi.StatusOK || r[0].Revision != 4 {
			t.Fatalf("restore: %+v", r[0])
		}
	})

	t.Run("validation", func(t *testing.T) {
		a := login(t, env, env.Admin, "suite admin")
		sp, e := a.c.CreateSpace(ctx, "suite validation "+uuid.NewString()[:8])
		if e != nil {
			t.Fatal(e)
		}
		defer a.c.DeleteSpace(ctx, sp.ID)
		other, e := a.c.CreateSpace(ctx, "suite other "+uuid.NewString()[:8])
		if e != nil {
			t.Fatal(e)
		}
		defer a.c.DeleteSpace(ctx, other.ID)
		elsewhere := uuid.NewString()
		a.push(other.ID, syncapi.Change{Kind: "folder", ID: elsewhere, Data: data(map[string]any{"id": elsewhere, "name": "f"})})
		id := uuid.NewString()
		cases := []struct {
			name   string
			c      syncapi.Change
			code   string
			status string
		}{
			{"unknown kind", syncapi.Change{Kind: "session", ID: id, Data: data(map[string]any{})}, syncapi.ErrInvalidRecord, syncapi.StatusRejected},
			{"bad id", syncapi.Change{Kind: "folder", ID: "nope", Data: data(map[string]any{})}, syncapi.ErrInvalidRecord, syncapi.StatusRejected},
			{"secret on a folder", syncapi.Change{Kind: "folder", ID: id, Data: data(map[string]any{"id": id, "name": "f"}), Secret: str("x")}, syncapi.ErrInvalidRecord, syncapi.StatusRejected},
			{"data on a tombstone", syncapi.Change{Kind: "folder", ID: id, Deleted: true, Data: data(map[string]any{"id": id})}, syncapi.ErrInvalidRecord, syncapi.StatusRejected},
			{"reference into another space", syncapi.Change{Kind: "connection", ID: id, Data: data(map[string]any{"id": id, "name": "h", "folderId": elsewhere})}, syncapi.ErrBadReference, syncapi.StatusRejected},
			{"reference to nothing", syncapi.Change{Kind: "connection", ID: id, Data: data(map[string]any{"id": id, "name": "h", "keyId": uuid.NewString()})}, syncapi.ErrBadReference, syncapi.StatusRejected},
		}
		for _, c := range cases {
			r := a.push(sp.ID, c.c)
			if r[0].Status != c.status || r[0].Error != c.code {
				t.Errorf("%s: %+v", c.name, r[0])
			}
		}
		ok := uuid.NewString()
		r := a.push(sp.ID,
			syncapi.Change{Kind: "connection", ID: uuid.NewString(), Data: data(map[string]any{"name": "h", "keyId": uuid.NewString()})},
			syncapi.Change{Kind: "command", ID: ok, Data: data(map[string]any{"id": ok, "name": "c", "text": "uptime"})},
		)
		if r[0].Status != syncapi.StatusRejected || r[1].Status != syncapi.StatusOK {
			t.Fatalf("each change is judged on its own: %+v", r)
		}
		// The folder tree (§5.3): no folder under itself, no two folders of one name in one parent.
		f1, f2 := uuid.NewString(), uuid.NewString()
		r = a.push(sp.ID,
			syncapi.Change{Kind: "folder", ID: f1, Data: data(map[string]any{"id": f1, "name": "t1"})},
			syncapi.Change{Kind: "folder", ID: f2, Data: data(map[string]any{"id": f2, "name": "t2", "parentId": f1})},
		)
		if r[1].Status != syncapi.StatusOK {
			t.Fatalf("tree: %+v", r)
		}
		r = a.push(sp.ID,
			syncapi.Change{Kind: "folder", ID: f1, BaseRevision: 1, Data: data(map[string]any{"id": f1, "name": "t1", "parentId": f2})},
			syncapi.Change{Kind: "folder", ID: uuid.NewString(), Data: data(map[string]any{"name": "t2", "parentId": f1})},
			syncapi.Change{Kind: "folder", ID: uuid.NewString(), Data: data(map[string]any{"name": "t2"})},
		)
		if r[0].Error != syncapi.ErrFolderCycle || r[0].Field != "parentId" || r[1].Error != syncapi.ErrDuplicateName || r[1].Field != "name" || r[2].Status != syncapi.StatusOK {
			t.Fatalf("tree checks: %+v", r)
		}
		// A name a later change of the push gives up is free: a swap, and a folder deleted and made again.
		folder := func(id, name string, base int64) syncapi.Change {
			return syncapi.Change{Kind: "folder", ID: id, BaseRevision: base, Data: data(map[string]any{"id": id, "name": name})}
		}
		x, y, z := uuid.NewString(), uuid.NewString(), uuid.NewString()
		a.push(sp.ID, folder(x, "sx", 0), folder(y, "sy", 0), folder(z, "sz", 0))
		r = a.push(sp.ID, folder(uuid.NewString(), "sz", 0), folder(x, "sy", 1), folder(y, "sx", 1), syncapi.Change{Kind: "folder", ID: z, BaseRevision: 1, Deleted: true})
		for i := range r {
			if r[i].Status != syncapi.StatusOK {
				t.Fatalf("names given up in the push: %+v", r)
			}
		}
		// Not if that later change does not go through: no two folders end with one name.
		r = a.push(sp.ID, folder(uuid.NewString(), "sx", 0), folder(uuid.NewString(), "other", 0), syncapi.Change{Kind: "folder", ID: y, BaseRevision: 1, Deleted: true})
		if r[0].Error != syncapi.ErrDuplicateName || r[1].Status != syncapi.StatusOK || r[1].Revision != 1 || r[2].Status != syncapi.StatusConflict {
			t.Fatalf("a name not given up after all: %+v", r)
		}
		r = a.push(sp.ID, syncapi.Change{Kind: "connection", ID: uuid.NewString(), Data: data(map[string]any{"name": "h", "notes": strings.Repeat("x", syncapi.MaxRecord)})})
		if r[0].Error != syncapi.ErrTooLarge {
			t.Fatalf("a record over MaxRecord: %+v", r)
		}
		big := make([]syncapi.Change, syncapi.MaxBatch+1)
		_, e = a.c.Push(ctx, sp.ID, big)
		wantCode(t, e, http.StatusRequestEntityTooLarge, syncapi.ErrTooLarge)
	})

	if env.Collect != nil {
		t.Run("cursor expiry", func(t *testing.T) {
			a := login(t, env, env.Admin, "suite admin")
			sp, e := a.c.CreateSpace(ctx, "suite expiry "+uuid.NewString()[:8])
			if e != nil {
				t.Fatal(e)
			}
			defer a.c.DeleteSpace(ctx, sp.ID)
			_, start := a.all(sp.ID, "")
			// Live records below the collected tombstone make a read from the start span pages: its later
			// pages must not expire (scan cursors).
			var live []string
			for i := range 3 {
				lid := uuid.NewString()
				a.push(sp.ID, syncapi.Change{Kind: "folder", ID: lid, Data: data(map[string]any{"id": lid, "name": fmt.Sprintf("l%d", i)})})
				live = append(live, lid)
			}
			id := uuid.NewString()
			a.push(sp.ID, syncapi.Change{Kind: "folder", ID: id, Data: data(map[string]any{"id": id, "name": "f"})})
			a.push(sp.ID, syncapi.Change{Kind: "folder", ID: id, BaseRevision: 1, Deleted: true})
			env.Collect(time.Now().Add(time.Hour))
			_, e = a.c.Changes(ctx, sp.ID, start, 0)
			wantCode(t, e, http.StatusGone, syncapi.ErrCursorExpired)
			rs, end := a.all(sp.ID, "")
			if find(rs, id) != nil {
				t.Fatal("a collected tombstone is still served")
			}
			for _, lid := range live {
				if find(rs, lid) == nil {
					t.Fatalf("a paged read from the start missed %s", lid)
				}
			}
			if _, e = a.c.Changes(ctx, sp.ID, end, 0); e != nil {
				t.Fatalf("the cursor a read from the start ended on: %v", e)
			}
		})
	}
}
