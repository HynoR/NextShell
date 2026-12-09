// Package syncengine keeps local storage in step with a Sync API v1 server: for every space the
// server shows this account, pull its changes, then push this device's (docs/v2/SYNC-PROTOCOL.md §6).
package syncengine

import (
	"context"
	"errors"
	"fmt"

	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncapi"
)

// Report says what one Sync did.
type Report struct {
	Pulled, Pushed int
	ConflictCopies []string    // IDs of local edits kept as "（冲突副本）"
	Rejected       []Rejection // changes the server refused; they stay pending
	Dropped        []string    // spaces this account can no longer see, removed locally
}

type Rejection struct {
	Space, Kind, ID, Error, Field string
}

type Engine struct {
	Store  *storage.Store
	Client *syncapi.Client
}

// ErrSignedOut means the server no longer accepts this device (revoked or unknown token).
var ErrSignedOut = errors.New("这台设备的同步登录已失效，请重新登录")

func signedOut(e error) bool {
	return syncapi.IsCode(e, syncapi.ErrTokenRevoked) || syncapi.IsCode(e, syncapi.ErrTokenInvalid)
}

// Sync brings every space up to date both ways.
func (g *Engine) Sync(ctx context.Context) (Report, error) {
	var rep Report
	before, e := g.Store.SyncSpaces()
	if e != nil {
		return rep, e
	}
	spaces, e := g.Client.Spaces(ctx)
	if signedOut(e) {
		return rep, ErrSignedOut
	}
	if e != nil {
		return rep, e
	}
	listed := map[string]bool{}
	for _, s := range spaces {
		listed[s.ID] = true
	}
	for _, s := range before {
		if !listed[s.ID] {
			rep.Dropped = append(rep.Dropped, s.Name)
		}
	}
	if e = g.Store.SetSyncSpaces(spaces); e != nil {
		return rep, e
	}
	local, e := g.Store.SyncSpaces()
	if e != nil {
		return rep, e
	}
	for _, sp := range local {
		if e := g.syncSpace(ctx, sp, &rep); e != nil {
			if signedOut(e) {
				return rep, ErrSignedOut
			}
			if syncapi.IsCode(e, syncapi.ErrNotMember) || syncapi.IsCode(e, syncapi.ErrSpaceNotFound) {
				if e := g.Store.DropSyncSpace(sp.ID); e != nil {
					return rep, e
				}
				rep.Dropped = append(rep.Dropped, sp.Name)
				continue
			}
			return rep, fmt.Errorf("%s: %w", sp.Name, e)
		}
	}
	return rep, nil
}

func (g *Engine) syncSpace(ctx context.Context, sp storage.SyncSpace, rep *Report) error {
	if e := g.pull(ctx, sp.ID, sp.Cursor, rep); e != nil {
		return e
	}
	if !sp.Writable {
		return nil
	}
	// A conflict merges the server's version in and may leave local fields to push again.
	for range 3 {
		again, e := g.push(ctx, sp.ID, rep)
		if e != nil || !again {
			return e
		}
	}
	return nil
}

func (g *Engine) pull(ctx context.Context, space, cursor string, rep *Report) error {
	full := cursor == ""
	seen := map[string]bool{}
	for {
		ch, e := g.Client.Changes(ctx, space, cursor, 0)
		if syncapi.IsCode(e, syncapi.ErrCursorExpired) && !full {
			full, cursor, seen = true, "", map[string]bool{}
			continue
		}
		if e != nil {
			return e
		}
		for _, r := range ch.Records {
			res, e := g.Store.ApplySyncRecord(space, r)
			if e != nil {
				return e
			}
			if !r.Deleted {
				seen[r.Kind+":"+r.ID] = true
			}
			if res.Changed {
				rep.Pulled++
			}
			if res.ConflictCopy != "" {
				rep.ConflictCopies = append(rep.ConflictCopies, res.ConflictCopy)
			}
		}
		cursor = ch.Cursor
		if e = g.Store.SetSyncCursor(space, cursor); e != nil {
			return e
		}
		if !ch.More {
			break
		}
	}
	if full {
		n, e := g.Store.PruneSyncSpace(space, seen)
		rep.Pulled += n
		return e
	}
	return nil
}

// push sends pending changes; again reports that a merge left something to send.
func (g *Engine) push(ctx context.Context, space string, rep *Report) (again bool, err error) {
	pending, e := g.Store.SyncPendingChanges(space)
	if e != nil || len(pending) == 0 {
		return false, e
	}
	for start := 0; start < len(pending); start += syncapi.MaxBatch {
		batch := pending[start:min(start+syncapi.MaxBatch, len(pending))]
		changes := make([]syncapi.Change, len(batch))
		for i, p := range batch {
			changes[i] = p.Change
		}
		res, e := g.Client.Push(ctx, space, changes)
		if e != nil {
			return false, e
		}
		for i, r := range res.Results {
			p := batch[i]
			switch r.Status {
			case syncapi.StatusOK:
				if e := g.Store.SyncAccepted(space, p, r.Revision); e != nil {
					return false, e
				}
				rep.Pushed++
			case syncapi.StatusConflict:
				again = true
				if r.Current == nil {
					// The server has no such record: write it as new.
					if p.Deleted {
						if e := g.Store.SyncAccepted(space, p, 0); e != nil {
							return false, e
						}
						again = false
					} else if e := g.Store.ResetSyncRevision(p.Kind, p.ID); e != nil {
						return false, e
					}
					continue
				}
				res, e := g.Store.ApplySyncRecord(space, *r.Current)
				if e != nil {
					return false, e
				}
				if res.ConflictCopy != "" {
					rep.ConflictCopies = append(rep.ConflictCopies, res.ConflictCopy)
				}
			default:
				rep.Rejected = append(rep.Rejected, Rejection{Space: space, Kind: p.Kind, ID: p.ID, Error: r.Error, Field: r.Field})
			}
		}
	}
	return again, nil
}
