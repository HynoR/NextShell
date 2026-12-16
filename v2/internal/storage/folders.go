package storage

import (
	"cmp"
	"database/sql"
	"errors"
	"slices"

	"nextshell.dev/v2/internal/model"
)

// MoveItems puts hosts and folders into folder into, "" for the top of their scope, in one transaction:
// either all move or none does. They stay in their scope: into must be a folder of the same one.
func (s *Store) MoveItems(hosts, folders []string, into string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, e := s.Folders()
	if e != nil {
		return e
	}
	var moved []model.Folder
	for _, id := range folders {
		i := slices.IndexFunc(all, func(f model.Folder) bool { return f.ID == id })
		if i < 0 {
			return errors.New("missing folder")
		}
		f := all[i]
		if f.ParentID == into {
			continue
		}
		f.ParentID = into
		// Checked against the folders as already moved, so two of one name cannot meet in the new place.
		if e := checkFolder(all, f); e != nil {
			return e
		}
		all[i] = f
		moved = append(moved, f)
	}
	cs := make([]model.Connection, len(hosts)) // read first: the database has one connection, the transaction's
	for i, id := range hosts {
		if cs[i], e = get[model.Connection](s, "connection", id); e != nil {
			return e
		}
		cs[i].FolderID = into
	}
	return s.inTx(func(tx *sql.Tx) error {
		for _, f := range moved {
			if e := s.putTx(tx, "folder", f.ID, f, nil); e != nil {
				return e
			}
		}
		for _, c := range cs {
			if e := s.putTx(tx, "connection", c.ID, c, nil); e != nil {
				return e
			}
		}
		return nil
	})
}

// DeleteFolders deletes folders with every folder inside them, in one transaction. The hosts in them go
// to the recycle bin and, as those already there, out of the folder: restored, they come back at the top.
func (s *Store) DeleteFolders(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	folders, e := s.Folders()
	if e != nil {
		return e
	}
	hosts, e := s.Connections()
	if e != nil {
		return e
	}
	// What is around a folder given stays, also where a sync put the two in each other.
	around := map[string]bool{}
	for _, id := range ids {
		seen := map[string]bool{}
		for at := id; at != "" && !seen[at]; {
			seen[at] = true
			i := slices.IndexFunc(folders, func(f model.Folder) bool { return f.ID == at })
			if i < 0 {
				break
			}
			at = folders[i].ParentID
			around[at] = true
		}
	}
	depth := map[string]int{} // of each folder to delete, below the ones given
	level := slices.Clone(ids)
	for n := 1; len(level) > 0; n++ {
		var next []string
		for _, id := range level {
			if depth[id] != 0 {
				continue
			}
			depth[id] = n
			for _, f := range folders {
				if f.ParentID == id && (!around[f.ID] || slices.Contains(ids, f.ID)) {
					next = append(next, f.ID)
				}
			}
		}
		level = next
	}
	// Children first, so that no folder outlives its parent wherever this is replayed in order.
	slices.SortStableFunc(folders, func(a, b model.Folder) int { return cmp.Compare(depth[b.ID], depth[a.ID]) })
	return s.inTx(func(tx *sql.Tx) error {
		for _, c := range hosts {
			if depth[c.FolderID] == 0 {
				continue
			}
			c.FolderID, c.Deleted = "", true
			if e := s.putTx(tx, "connection", c.ID, c, nil); e != nil {
				return e
			}
		}
		for _, f := range folders {
			if depth[f.ID] == 0 {
				if depth[f.ParentID] != 0 { // out of the cycle, to the top
					f.ParentID = ""
					if e := s.putTx(tx, "folder", f.ID, f, nil); e != nil {
						return e
					}
				}
				continue
			}
			if e := s.tombstoneTx(tx, "folder", f.ID); e != nil {
				return e
			}
			if _, e := tx.Exec("DELETE FROM resources WHERE kind='folder' AND id=?", f.ID); e != nil {
				return e
			}
		}
		return nil
	})
}
