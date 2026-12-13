// Package syncengine keeps local storage in step with a Sync API v1 server: for every space the
// server shows this account, pull its changes, then push this device's (docs/v2/SYNC-PROTOCOL.md §6).
package syncengine

import (
	"context"
	"errors"
	"fmt"

	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/syncapi"
)

// Report says what one Sync did.
type Report struct {
	Pulled, Pushed int
	ConflictCopies []string    // IDs of local edits kept as "（冲突副本）"
	Rejected       []Rejection // changes the server refused; they stay pending
	Dropped        []string    // spaces this account can no longer see, removed locally
	Skipped        []Rejection // server records not taken: their ID is another space's here
	// KeptLocal counts unpushed local edits moved into this device's own list as copies because
	// their space went away or became read-only: the server will never take them.
	KeptLocal int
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
	kept, e := g.Store.ApplySyncSpaces(spaces)
	rep.KeptLocal += kept
	if e != nil {
		return rep, e
	}
	local, e := g.Store.SyncSpaces()
	if e != nil {
		return rep, e
	}
	// One space failing (a server error, a record this device cannot take) does not hold back the
	// others: their errors are joined and the next Sync retries.
	var errs []error
	for _, sp := range local {
		if e := g.syncSpace(ctx, sp, &rep); e != nil {
			if signedOut(e) {
				return rep, ErrSignedOut
			}
			if syncapi.IsCode(e, syncapi.ErrNotMember) || syncapi.IsCode(e, syncapi.ErrSpaceNotFound) {
				kept, e := g.Store.DropSyncSpace(sp.ID)
				rep.KeptLocal += kept
				if e != nil {
					return rep, e
				}
				rep.Dropped = append(rep.Dropped, sp.Name)
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", sp.Name, e))
		}
	}
	return rep, errors.Join(errs...)
}

func (g *Engine) syncSpace(ctx context.Context, sp storage.SyncSpace, rep *Report) (err error) {
	if e := g.pull(ctx, sp.ID, sp.Cursor, rep); e != nil {
		return e
	}
	if !sp.Writable {
		return nil
	}
	// A conflict merges the server's version in and may leave local fields to push again.
	resync := false
	defer func() {
		if resync && err == nil {
			err = g.pull(ctx, sp.ID, "", rep)
		}
	}()
	for range 3 {
		again, e := g.push(ctx, sp.ID, rep, &resync)
		if e != nil || !again {
			return e
		}
	}
	return nil
}

// pull reads the space's changes after cursor ("" reads it in full). When a record taken withdraws a
// local deletion it refers to (storage SyncResult.Resync), the space is read again in full so that
// the deleted record comes back.
func (g *Engine) pull(ctx context.Context, space, cursor string, rep *Report) error {
	resync := false
	if e := g.pullFrom(ctx, space, cursor, rep, &resync); e != nil || !resync {
		return e
	}
	// Each full read may withdraw more deletions (a record brought back refers to another deleted
	// here: a chain of deleted folders comes back one level per read when parents come first). A
	// withdrawn deletion is gone from the table, so this ends; the bound (above the 30-level folder
	// limit) only guards against a store that keeps asking. Until a read asks for nothing more the
	// stored cursor stays empty, so a Sync cut off here reads in full again next time.
	for range 64 {
		resync = false
		if e := g.pullFrom(ctx, space, "", rep, &resync); e != nil || !resync {
			return e
		}
	}
	return nil
}

func (g *Engine) pullFrom(ctx context.Context, space, cursor string, rep *Report, resync *bool) error {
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
			if errors.Is(e, storage.ErrOtherScope) {
				// Taking it would move another space's record; leave it and keep going.
				rep.Skipped = append(rep.Skipped, Rejection{Space: space, Kind: r.Kind, ID: r.ID, Error: "id_in_other_space"})
				continue
			}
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
			if res.KeptLocal {
				rep.KeptLocal++
			}
			*resync = *resync || res.Resync
		}
		cursor = ch.Cursor
		// A full read keeps the old cursor until it is done: cut off midway, the next Sync must read
		// from the start again so that it still prunes what the server no longer has. Once a record
		// withdrew a deletion the cursor is cleared instead: the withdrawn record is behind it.
		if *resync {
			if e = g.Store.SetSyncCursor(space, ""); e != nil {
				return e
			}
		} else if !full {
			if e = g.Store.SetSyncCursor(space, cursor); e != nil {
				return e
			}
		}
		if !ch.More {
			break
		}
	}
	if !full {
		return nil
	}
	n, e := g.Store.PruneSyncSpace(space, seen)
	rep.Pulled += n
	if e != nil || *resync {
		return e
	}
	return g.Store.SetSyncCursor(space, cursor)
}

// push sends pending changes; again reports that a merge left something to send.
func (g *Engine) push(ctx context.Context, space string, rep *Report, resync *bool) (again bool, err error) {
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
		// Mark new records as sent first: if the reply is lost the server may have them, and a
		// deletion made before the next acknowledgement must still reach it.
		if e := g.Store.SyncSending(space, batch); e != nil {
			return false, e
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
				// again is only ever set here, never cleared: one result must not cancel the re-push
				// another in the same batch asked for.
				if r.Current == nil {
					// The server has no such record: a deletion is done, a write goes again as new.
					if p.Deleted {
						if e := g.Store.SyncAccepted(space, p, 0); e != nil {
							return false, e
						}
					} else if e := g.Store.ResetSyncRevision(p.Kind, p.ID); e != nil {
						return false, e
					} else {
						again = true
					}
					continue
				}
				again = true
				res, e := g.Store.ApplySyncRecord(space, *r.Current)
				if e != nil {
					return false, e
				}
				if res.ConflictCopy != "" {
					rep.ConflictCopies = append(rep.ConflictCopies, res.ConflictCopy)
				}
				*resync = *resync || res.Resync
			default:
				rep.Rejected = append(rep.Rejected, Rejection{Space: space, Kind: p.Kind, ID: p.ID, Error: r.Error, Field: r.Field})
			}
		}
	}
	return again, nil
}
