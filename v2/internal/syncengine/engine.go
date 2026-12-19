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

// ErrRevoked is the ErrSignedOut of a device the server says it revoked. Only then may the synced
// hosts be removed here: a token the server does not know is also what a panel that was reinstalled or
// restored from an old backup answers, and this device may then hold the only copy.
var ErrRevoked = fmt.Errorf("%w。设备已在同步服务器上注销", ErrSignedOut)

// signedOut returns ErrRevoked or ErrSignedOut if e is the server turning this device away, else nil.
func signedOut(e error) error {
	switch {
	case syncapi.IsCode(e, syncapi.ErrTokenRevoked):
		return ErrRevoked
	case syncapi.IsCode(e, syncapi.ErrTokenInvalid):
		return ErrSignedOut
	}
	return nil
}

// Sync brings every space up to date both ways.
func (g *Engine) Sync(ctx context.Context) (Report, error) {
	var rep Report
	before, e := g.Store.SyncSpaces()
	if e != nil {
		return rep, e
	}
	spaces, e := g.Client.Spaces(ctx)
	if out := signedOut(e); out != nil {
		return rep, out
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
			if out := signedOut(e); out != nil {
				return rep, out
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
	// Each round sends everything still pending, so only the last one's refusals stand: a host refused
	// with its folder goes through once the folder is mended.
	refused := len(rep.Rejected)
	for range 3 {
		rep.Rejected = rep.Rejected[:refused]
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

// push sends pending changes; again reports that a merge left something to send. Changes go in
// pushes of at most MaxBatch changes and about PageBytes of data, in order. A change larger than
// MaxRecord is not sent: the server would refuse it, and sending it would hold back everything after
// it. It is reported as rejected (too_large) and stays pending until it is edited down.
func (g *Engine) push(ctx context.Context, space string, rep *Report, resync *bool) (again bool, err error) {
	pending, e := g.Store.SyncPendingChanges(space)
	if e != nil || len(pending) == 0 {
		return false, e
	}
	var batch []storage.SyncPending
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		more, e := g.send(ctx, space, batch, rep, resync)
		again = again || more
		batch, size = nil, 0
		return e
	}
	for _, p := range pending {
		n := p.Change.Size()
		if n > syncapi.MaxRecord {
			rep.Rejected = append(rep.Rejected, Rejection{Space: space, Kind: p.Kind, ID: p.ID, Error: syncapi.ErrTooLarge, Field: "data"})
			continue
		}
		if len(batch) == syncapi.MaxBatch || len(batch) > 0 && size+n > syncapi.PageBytes {
			if e := flush(); e != nil {
				return again, e
			}
		}
		batch = append(batch, p)
		size += n
	}
	return again, flush()
}

// send pushes batch. A server that still finds it too large (413: a smaller body limit than the
// protocol's) gets it in halves, so one large change never holds back the rest of the space.
func (g *Engine) send(ctx context.Context, space string, batch []storage.SyncPending, rep *Report, resync *bool) (again bool, err error) {
	changes := make([]syncapi.Change, len(batch))
	for i, p := range batch {
		changes[i] = p.Change
	}
	// Mark new records as sent first: if the reply is lost the server may have them, and a deletion
	// made before the next acknowledgement must still reach it.
	if e := g.Store.SyncSending(space, batch); e != nil {
		return false, e
	}
	res, e := g.Client.Push(ctx, space, changes)
	if syncapi.IsCode(e, syncapi.ErrTooLarge) {
		if len(batch) == 1 {
			p := batch[0]
			rep.Rejected = append(rep.Rejected, Rejection{Space: space, Kind: p.Kind, ID: p.ID, Error: syncapi.ErrTooLarge, Field: "data"})
			return false, nil
		}
		half := len(batch) / 2
		a, e := g.send(ctx, space, batch[:half], rep, resync)
		if e != nil {
			return a, e
		}
		b, e := g.send(ctx, space, batch[half:], rep, resync)
		return a || b, e
	}
	if e != nil {
		return false, e
	}
	for i, r := range res.Results {
		p := batch[i]
		switch r.Status {
		case syncapi.StatusOK:
			if e := g.Store.SyncAccepted(space, p, r.Revision); e != nil {
				return again, e
			}
			rep.Pushed++
		case syncapi.StatusConflict:
			// again is only ever set here, never cleared: one result must not cancel the re-push
			// another in the same batch asked for.
			if r.Current == nil {
				// The server has no such record: a deletion is done, a write goes again as new.
				if p.Deleted {
					if e := g.Store.SyncAccepted(space, p, 0); e != nil {
						return again, e
					}
				} else if e := g.Store.ResetSyncRevision(p.Kind, p.ID); e != nil {
					return again, e
				} else {
					again = true
				}
				continue
			}
			again = true
			res, e := g.Store.ApplySyncRecord(space, *r.Current)
			if e != nil {
				return again, e
			}
			if res.ConflictCopy != "" {
				rep.ConflictCopies = append(rep.ConflictCopies, res.ConflictCopy)
			}
			*resync = *resync || res.Resync
		default:
			// A folder move or create another device's change made impossible (a cycle, a second
			// folder of that name) is mended here and sent again, rather than refused at every Sync.
			fixed, e := g.mendFolder(space, p, r)
			if e != nil {
				return again, e
			}
			if fixed {
				again = true
				continue
			}
			rep.Rejected = append(rep.Rejected, Rejection{Space: space, Kind: p.Kind, ID: p.ID, Error: r.Error, Field: r.Field})
		}
	}
	return again, nil
}

// mendFolder answers a folder change the server refused for the tree's sake: a move that would put
// the folder under itself goes back to the folder's place on the server; a name another folder of
// the parent took meanwhile gets " (2)" (or the next free number). It reports whether it changed
// anything to send again.
func (g *Engine) mendFolder(space string, p storage.SyncPending, r syncapi.Result) (bool, error) {
	if p.Kind != "folder" || p.Deleted {
		return false, nil
	}
	switch r.Error {
	case syncapi.ErrFolderCycle:
		return true, g.Store.RevertSyncFolderParent(space, p.ID)
	case syncapi.ErrDuplicateName:
		return true, g.Store.RenameSyncFolderUnique(space, p.ID)
	}
	return false, nil
}
