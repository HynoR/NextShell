package storage

// Backups of the database, made before a move between scopes: the last few, beside it. Each is a whole
// profile, so it must not outlive what the profile itself gives up: a space dropped here goes from the
// backups too, and a device key moved to or from the keychain takes them away.

import (
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	keepBackups = 3
	backupMark  = ".before-move-"
	backupEnd   = ".bak"
)

// backup writes a consistent copy of the database, readable by the user only. It requires Store.mu.
func (s *Store) backup() error {
	if s.path == "" {
		return nil
	}
	name := s.path + backupMark + time.Now().Format("20060102-150405.000000000") + backupEnd
	if e := s.writeBackup(name); e != nil {
		return failed("移动前备份失败，没有移动任何内容。磁盘空间可能不足", e)
	}
	all := s.backups()
	for _, old := range all[:max(0, len(all)-keepBackups)] {
		if e := os.Remove(old); e != nil {
			log.Printf("old backup stays: %v", e)
		}
	}
	return nil
}

func (s *Store) writeBackup(name string) error {
	tmp := s.path + backupMark + "tmp" // left by a crash, if it is there
	if e := os.Remove(tmp); e != nil && !os.IsNotExist(e) {
		return e
	}
	// VACUUM INTO takes an empty file, and keeps its mode.
	f, e := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer os.Remove(tmp) // gone already once renamed
	defer f.Close()
	if _, e = s.db.Exec("VACUUM INTO ?", tmp); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	f.Close() // Windows renames no open file
	return os.Rename(tmp, name)
}

// backups are the backup files, oldest first.
func (s *Store) backups() []string {
	if s.path == "" {
		return nil
	}
	entries, _ := os.ReadDir(filepath.Dir(s.path)) // by name, which is by time
	var out []string
	for _, f := range entries {
		if strings.HasPrefix(f.Name(), filepath.Base(s.path)+backupMark) && strings.HasSuffix(f.Name(), backupEnd) {
			out = append(out, filepath.Join(filepath.Dir(s.path), f.Name()))
		}
	}
	return out
}

func (s *Store) removeBackups() {
	for _, name := range s.backups() {
		if e := os.Remove(name); e != nil {
			log.Printf("backup stays: %v", e)
		}
	}
}

// dropFromBackups removes spaces, and with account the sync account, from the backups. One that cannot be
// changed goes altogether.
func (s *Store) dropFromBackups(spaces []string, account bool) {
	for _, name := range s.backups() {
		e := func() error {
			db, e := sql.Open("sqlite", name)
			if e != nil {
				return e
			}
			defer db.Close()
			for _, id := range spaces {
				for _, q := range dropSpaceQueries {
					if _, e = db.Exec(q, id); e != nil {
						return e
					}
				}
			}
			if account {
				if _, e = db.Exec("DELETE FROM secrets WHERE id=?", syncAccountID); e != nil {
					return e
				}
			}
			_, e = db.Exec("VACUUM") // or the deleted rows stay readable in the file
			return e
		}()
		if e != nil {
			log.Printf("backup removed, it could not be cleaned: %v", e)
			os.Remove(name)
		}
	}
}
