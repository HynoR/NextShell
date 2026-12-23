package appui_test

import (
	"context"
	"encoding/json"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// A member signed in to a panel sees the shared space as its own branch of the tree, read-only:
// connect or copy to 本机, and no way to edit or add.
func TestManagerSharedSpaceIsReadOnlyForMembers(t *testing.T) {
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	ref.AddAccount("carol", "carol-pw", syncapi.RoleMember)
	srv := httptest.NewServer(ref)
	defer srv.Close()
	ctx := context.Background()
	admin, _ := syncapi.New(srv.URL, "", syncapi.Options{})
	if _, e := admin.Login(ctx, syncapi.DeviceLogin{User: "alice", Password: "alice-pw"}); e != nil {
		t.Fatal(e)
	}
	sp, e := admin.CreateSpace(ctx, "运维")
	if e != nil {
		t.Fatal(e)
	}
	id := uuid.NewString()
	data, _ := json.Marshal(map[string]any{"id": id, "name": "db-1", "host": "10.0.0.2", "port": 22, "user": "root", "auth": "password"})
	pw := "pw"
	keyless := uuid.NewString()
	noKey, _ := json.Marshal(map[string]any{"id": keyless, "name": "db-2", "host": "10.0.0.3", "port": 22, "user": "root", "auth": "key", "needsKeyRebind": true})
	if _, e := admin.Push(ctx, sp.ID, []syncapi.Change{{Kind: "connection", ID: id, Data: data, Secret: &pw}, {Kind: "connection", ID: keyless, Data: noKey}}); e != nil {
		t.Fatal(e)
	}
	member, _ := syncapi.New(srv.URL, "", syncapi.Options{})
	member.Login(ctx, syncapi.DeviceLogin{User: "carol", Password: "carol-pw"})
	me, _ := member.Me(ctx)
	admin.SetViewers(ctx, sp.ID, []string{me.ID})

	p := newPlatform(t)
	saveHost(t, p, model.Connection{ID: "h1", Name: "mine", Host: "10.0.0.5", User: "u"})
	a, tt := start(p)
	mt := ui.NewTester(a.ManagerView, 960, 700)
	p.SyncSignIn(srv.URL, "", "carol", "carol-pw", "")
	for deadline := time.Now().Add(5 * time.Second); !mt.HasText("db-1") && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		tt.Frame()
		mt.Frame()
	}
	has(t, mt, "运维", "只读", "个人空间")
	click(t, mt, "运维")
	has(t, mt, "db-1", "db-2")
	if mt.HasText("1 个主机缺少密钥") {
		t.Fatal("offers to bind a key to a read-only host")
	}
	if mt.HasText("mine") {
		t.Fatal("the space's branch shows the device's own hosts")
	}
	if b, ok := mt.AccessByRole(ui.RoleButton, "+ 新建主机"); !ok || !b.Disabled {
		t.Fatal("new host is open in a read-only space", b)
	}
	click(t, mt, "db-1")
	has(t, mt, "复制到本机")
	if dir := os.Getenv("NEXTSHELL_SHOTS"); dir != "" {
		st := ui.NewTester(a.SettingsView, 880, 900)
		click(t, st, "云同步")
		for name, tt := range map[string]*ui.Tester{"20-manager-space": mt, "21-settings-sync": st} {
			tt.Frame()
			f, _ := os.Create(filepath.Join(dir, name+".png"))
			png.Encode(f, tt.Image())
			f.Close()
		}
	}
	if mt.HasText("编辑…") {
		t.Fatal("the card offers to edit a read-only host")
	}
	if e := mt.RightClick("db-1"); e != nil {
		t.Fatal(e)
	}
	if mt.ChooseMenuItem("编辑…") == nil {
		t.Fatal("the menu offers to edit a read-only host")
	}
	if e := mt.ChooseMenuItem("复制到本机"); e != nil {
		t.Fatal(e)
	}
	mt.Frame()
	s, _ := p.Snapshot()
	copies := 0
	for _, c := range s.Connections {
		if c.Name == "db-1" && c.ScopeID() == model.LocalScope {
			copies++
		}
	}
	if copies != 1 {
		t.Fatalf("%d local copies", copies)
	}
}
