package storage

import (
	"bytes"
	"nextshell.dev/v2/internal/model"
	"path/filepath"
	"testing"
)

func TestExplicitCopyClonesReferencesSecretsAndIndependentIDs(t *testing.T) {
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	workspace := makeSpace(t, s)
	f := model.Folder{ID: ID(), Name: "root"}
	if e = s.SaveFolder(f); e != nil {
		t.Fatal(e)
	}
	key := model.Key{ID: ID(), Name: "key", Private: "PRIVATE-TEST-MATERIAL", Passphrase: "key-pass"}
	if e = s.SaveKey(key); e != nil {
		t.Fatal(e)
	}
	proxy := model.Proxy{ID: ID(), Name: "proxy", Kind: "socks5", Host: "127.0.0.1", Port: 1080, User: "me"}
	password := "proxy-secret"
	if e = s.SaveProxy(proxy, &password); e != nil {
		t.Fatal(e)
	}
	c := conn(ID())
	c.FolderID = f.ID
	c.KeyID = key.ID
	c.ProxyID = proxy.ID
	secret := "connection-secret"
	if e = s.SaveConnection(c, &secret); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = s.CopyHosts(workspace, []string{c.ID, c.ID}); e != nil {
			t.Fatal(e)
		}
	}
	connections, _ := s.Connections()
	if len(connections) != 3 {
		t.Fatal(len(connections))
	}
	n := 0
	for _, item := range connections {
		if item.ScopeID() == workspace {
			n++
			if item.ID == c.ID || item.FolderID == f.ID || item.KeyID == key.ID || item.ProxyID == proxy.ID {
				t.Fatal("source identity reused")
			}
			k, e := s.Key(item.KeyID)
			if e != nil || k.Private != key.Private || k.Passphrase != key.Passphrase {
				t.Fatal("key not copied", e)
			}
			p, e := s.Proxy(item.ProxyID)
			if e != nil || p.Password != password {
				t.Fatal("proxy not copied", e)
			}
			got, e := s.Connection(item.ID)
			if e != nil || got.Secret != secret {
				t.Fatal("secret not copied", e)
			}
		}
	}
	if n != 2 {
		t.Fatal(n)
	}
	pending, e := s.SyncPendingChanges(workspace)
	if e != nil || len(pending) != 5 { // folder, key, proxy and 2 connections: the second copy uses the first's
		t.Fatal("copies are not pending for sync", len(pending), e)
	}
	if e = s.CopyHosts(workspace, []string{ID()}); e == nil {
		t.Fatal("missing source accepted")
	}
	after, _ := s.Connections()
	if len(after) != 3 {
		t.Fatal("partial failed copy")
	}
}

// A copy goes both ways: from a space to this device's own hosts too.
func TestCopyFromSpaceToLocal(t *testing.T) {
	s, _ := Open(":memory:")
	defer s.Close()
	space := makeSpace(t, s)
	c := conn(ID())
	c.Scope = space
	pw := "pw"
	if e := s.SaveConnection(c, &pw); e != nil {
		t.Fatal(e)
	}
	if e := s.CopyHosts(model.LocalScope, []string{c.ID}); e != nil {
		t.Fatal(e)
	}
	if e := s.CopyHosts(space, []string{c.ID}); e == nil {
		t.Fatal("copied a host into its own space")
	}
	cs, _ := s.Connections()
	for _, x := range cs {
		if x.ScopeID() == model.LocalScope {
			if got, _ := s.Connection(x.ID); got.Secret != pw {
				t.Fatal("secret")
			}
			return
		}
	}
	t.Fatal("no local copy")
}

func TestMCPServiceTokenEncryptedPersistentAndRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.db")
	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	first, e := s.MCPToken(false)
	if e != nil {
		t.Fatal(e)
	}
	var env []byte
	if e = s.db.QueryRow("SELECT envelope FROM secrets WHERE id='service:mcp'").Scan(&env); e != nil || bytes.Contains(env, []byte(first)) {
		t.Fatal("token not encrypted", e)
	}
	s.Close()
	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	again, e := s.MCPToken(false)
	if e != nil || again != first {
		t.Fatal("token not persistent", e)
	}
	rotated, e := s.MCPToken(true)
	if e != nil || rotated == first {
		t.Fatal("not rotated", e)
	}
}
