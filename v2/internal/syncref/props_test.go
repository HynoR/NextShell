package syncref_test

// Property test of the reference server's change feed: paging, scan cursors and collected tombstones.

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// Over random spaces (records written, rewritten and deleted, tombstones collected at random
// points) and random page sizes:
//   - a read from the start never expires mid-way and returns every live record exactly once, and
//     no record the server no longer holds;
//   - positions within one read never go back, and its last page carries a plain cursor at the
//     space's end, from which a read finds nothing;
//   - a plain cursor below a collected tombstone expires; the scan form of the same position does not.
//
// Fix 9c273f0: without scan cursors the server expired the cursors its own pages handed out once a
// tombstone above them was collected, so a space larger than one page could not be read in full.
func TestPropChangeFeedScansPastCollectedTombstones(t *testing.T) {
	s := syncref.New()
	s.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx := context.Background()
	c, _ := syncapi.New(ts.URL, "", syncapi.Options{})
	tok, e := c.Login(ctx, syncapi.DeviceLogin{User: "alice", Password: "alice-pw", DeviceName: "p"})
	if e != nil {
		t.Fatal(e)
	}
	c.Token = tok.Token
	rnd := rand.New(rand.NewPCG(41, 42))
	data := func(id string, n int) []byte {
		return []byte(fmt.Sprintf(`{"id":%q,"name":"h%d","host":"10.0.0.1","port":22,"user":"root","auth":"password"}`, id, n))
	}
	for round := range 40 {
		sp, e := c.CreateSpace(ctx, fmt.Sprint("s", round))
		if e != nil {
			t.Fatal(e)
		}
		rev := map[string]int64{} // live record -> revision
		var oldCursor string      // a plain cursor taken before the last collection
		collected := false
		for step := range 10 + rnd.IntN(30) {
			var ch syncapi.Change
			ids := make([]string, 0, len(rev))
			for id := range rev {
				ids = append(ids, id)
			}
			sortStrings(ids)
			switch r := rnd.IntN(10); {
			case r < 5 || len(ids) == 0:
				id := uuid.NewString()
				ch = syncapi.Change{Kind: "connection", ID: id, Data: data(id, step)}
			case r < 7:
				id := ids[rnd.IntN(len(ids))]
				ch = syncapi.Change{Kind: "connection", ID: id, BaseRevision: rev[id], Data: data(id, step)}
			case r < 9:
				id := ids[rnd.IntN(len(ids))]
				ch = syncapi.Change{Kind: "connection", ID: id, BaseRevision: rev[id], Deleted: true}
			default:
				if feed, e := c.Changes(ctx, sp.ID, "", syncapi.MaxPage); e == nil && !feed.More {
					oldCursor = feed.Cursor
				}
				s.Collect(s.Now().Add(1e15))
				collected = true
				continue
			}
			res, e := c.Push(ctx, sp.ID, []syncapi.Change{ch})
			if e != nil || res.Results[0].Status != syncapi.StatusOK {
				t.Fatalf("round %d: push %v %+v", round, e, res)
			}
			if ch.Deleted {
				delete(rev, ch.ID)
			} else {
				rev[ch.ID] = res.Results[0].Revision
			}
		}
		limit := 1 + rnd.IntN(4)
		got := map[string]bool{}
		after, last := "", int64(-1)
		for page := 0; ; page++ {
			feed, e := c.Changes(ctx, sp.ID, after, limit)
			if e != nil {
				t.Fatalf("round %d page %d (limit %d, after %q): %v", round, page, limit, after, e)
			}
			for _, r := range feed.Records {
				if !r.Deleted {
					if got[r.ID] {
						t.Fatalf("round %d: %s twice in one read", round, r.ID)
					}
					got[r.ID] = true
				}
			}
			seq, _, ok := syncapi.ParseCursor(feed.Cursor)
			if !ok || seq < last {
				t.Fatalf("round %d: cursor %q after position %d", round, feed.Cursor, last)
			}
			last = seq
			if !feed.More {
				if _, scan, _ := syncapi.ParseCursor(feed.Cursor); scan {
					t.Fatalf("round %d: the last page's cursor %q is a scan cursor", round, feed.Cursor)
				}
				if rest, e := c.Changes(ctx, sp.ID, feed.Cursor, 0); e != nil || len(rest.Records) != 0 {
					t.Fatalf("round %d: a read from the end found %+v %v", round, rest.Records, e)
				}
				break
			}
			after = feed.Cursor
		}
		if len(got) != len(rev) {
			t.Fatalf("round %d: read %d live records, the space has %d", round, len(got), len(rev))
		}
		for id := range rev {
			if !got[id] {
				t.Fatalf("round %d: live record %s missing", round, id)
			}
		}
		if collected && oldCursor != "" {
			seq, _, _ := syncapi.ParseCursor(oldCursor)
			if _, e := c.Changes(ctx, sp.ID, syncapi.ScanCursor(seq), 1); e != nil {
				t.Fatalf("round %d: scan cursor at %d expired: %v", round, seq, e)
			}
		}
	}
	// A plain cursor below a collected tombstone expires.
	sp, _ := c.CreateSpace(ctx, "expiry")
	id := uuid.NewString()
	c.Push(ctx, sp.ID, []syncapi.Change{{Kind: "connection", ID: id, Data: data(id, 0)}})
	c.Push(ctx, sp.ID, []syncapi.Change{{Kind: "connection", ID: id, BaseRevision: 1, Deleted: true}})
	s.Collect(s.Now().Add(1e15))
	if _, e := c.Changes(ctx, sp.ID, syncapi.PlainCursor(1), 0); !syncapi.IsCode(e, syncapi.ErrCursorExpired) {
		t.Fatalf("a plain cursor below a collected tombstone: %v", e)
	}
	if _, e := c.Changes(ctx, sp.ID, syncapi.ScanCursor(1), 0); e != nil {
		t.Fatalf("its scan form: %v", e)
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
