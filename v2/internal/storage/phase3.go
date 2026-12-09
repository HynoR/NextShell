package storage

import (
	"encoding/json"
	"errors"
	"fmt"

	"nextshell.dev/v2/internal/model"
)

// CopyHosts copies hosts into scope workspace (a space, or model.LocalScope) with what they use: folders,
// keys, credentials and proxies get new identities there, so the copies are independent of the originals.
func (s *Store) CopyHosts(workspace string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	exists := 1
	if workspace != model.LocalScope {
		if e := s.db.QueryRow("SELECT count(*) FROM workspaces WHERE id=?", workspace).Scan(&exists); e != nil {
			return e
		}
	}
	if exists != 1 || len(ids) == 0 || len(ids) > 500 {
		return errors.New("choose 1..500 connections and an existing destination")
	}
	isSource := func(scope string) bool { return scope != workspace }
	var connections []model.Connection
	var folders []model.Folder
	var keys []model.Key
	var proxies []model.Proxy
	var credentials []model.Credential
	existingFolders, e := s.Folders()
	if e != nil {
		return e
	}
	names := map[string]bool{}
	for _, f := range existingFolders {
		if f.ScopeID() == workspace {
			names[f.ParentID+"\x00"+f.Name] = true
		}
	}
	folderIDs, keyIDs, proxyIDs, credentialIDs := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	copyKey := func(old string) (string, error) {
		if keyIDs[old] == "" {
			k, e := s.keyUnlocked(old)
			if e != nil {
				return "", e
			}
			if !isSource(k.ScopeID()) {
				return "", errors.New("not a local key")
			}
			k.ID = ID()
			k.Meta = model.Meta{Scope: workspace}
			keyIDs[old] = k.ID
			keys = append(keys, k)
		}
		return keyIDs[old], nil
	}
	var folder func(string, int) (string, error)
	folder = func(old string, depth int) (string, error) {
		if old == "" {
			return "", nil
		}
		if depth > 30 {
			return "", errors.New("folder depth")
		}
		if id := folderIDs[old]; id != "" {
			return id, nil
		}
		f, e := get[model.Folder](s, "folder", old)
		if e != nil {
			return "", e
		}
		if !isSource(f.ScopeID()) {
			return "", errors.New("not a local folder")
		}
		parent, e := folder(f.ParentID, depth+1)
		if e != nil {
			return "", e
		}
		f.ID = ID()
		f.ParentID = parent
		base := f.Name
		for n := 2; names[parent+"\x00"+f.Name]; n++ {
			f.Name = fmt.Sprintf("%s (%d)", base, n)
		}
		if _, e = model.NormalizeFolderName(f.Name); e != nil {
			return "", e
		}
		names[parent+"\x00"+f.Name] = true
		f.Meta = model.Meta{Scope: workspace}
		folderIDs[old] = f.ID
		folders = append(folders, f)
		return f.ID, nil
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		c, e := s.connectionUnlocked(id)
		if e != nil {
			return e
		}
		if !isSource(c.ScopeID()) || c.Deleted {
			return errors.New("only active connections from another scope may be copied")
		}
		c.FolderID, e = folder(c.FolderID, 0)
		if e != nil {
			return e
		}
		if c.KeyID != "" {
			if c.KeyID, e = copyKey(c.KeyID); e != nil {
				return e
			}
		}
		if old := c.CredentialID; old != "" {
			if credentialIDs[old] == "" {
				cr, e := s.credentialUnlocked(old)
				if e != nil {
					return e
				}
				if !isSource(cr.ScopeID()) {
					return errors.New("not a local credential")
				}
				if cr.KeyID != "" {
					if cr.KeyID, e = copyKey(cr.KeyID); e != nil {
						return e
					}
				}
				cr.ID = ID()
				cr.Meta = model.Meta{Scope: workspace}
				credentialIDs[old] = cr.ID
				credentials = append(credentials, cr)
			}
			c.CredentialID = credentialIDs[old]
		}
		if c.ProxyID != "" {
			old := c.ProxyID
			if proxyIDs[old] == "" {
				p, e := s.proxyUnlocked(old)
				if e != nil {
					return e
				}
				if !isSource(p.ScopeID()) {
					return errors.New("not a local proxy")
				}
				p.ID = ID()
				p.Meta = model.Meta{Scope: workspace}
				proxyIDs[old] = p.ID
				proxies = append(proxies, p)
			}
			c.ProxyID = proxyIDs[old]
		}
		c.ID = ID()
		c.Meta = model.Meta{Scope: workspace}
		connections = append(connections, c)
	}
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, f := range folders {
		if e = s.putTx(tx, "folder", f.ID, f, nil, false); e != nil {
			return e
		}
	}
	for _, k := range keys {
		raw, _ := json.Marshal(struct{ Private, Passphrase string }{k.Private, k.Passphrase})
		sec := string(raw)
		if e = s.putTx(tx, "key", k.ID, k, &sec, false); e != nil {
			return e
		}
	}
	for _, p := range proxies {
		sec := p.Password
		if e = s.putTx(tx, "proxy", p.ID, p, &sec, false); e != nil {
			return e
		}
	}
	for _, cr := range credentials {
		sec := cr.Secret
		if e = s.putTx(tx, "credential", cr.ID, cr, &sec, false); e != nil {
			return e
		}
	}
	for _, c := range connections {
		sec := c.Secret
		if e = s.putTx(tx, "connection", c.ID, c, &sec, false); e != nil {
			return e
		}
	}
	return tx.Commit()
}
