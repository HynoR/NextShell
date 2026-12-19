package appui_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

func stored(t *testing.T, p *fakePlatform, name string) model.Connection {
	t.Helper()
	snap, _ := p.Snapshot()
	for _, c := range snap.Connections {
		if c.Name == name {
			return c
		}
	}
	t.Fatal("no host", name)
	return model.Connection{}
}

// A credential made inside the host form is chosen there, its user shows read-only, and binding it to
// many hosts at once replaces their own login; deleting it returns them to their own.
func TestCredentialFromHostFormAndBatch(t *testing.T) {
	p := newPlatform(t)
	for _, n := range []string{"n1", "n2", "n3"} {
		saveHost(t, p, model.Connection{Name: n, Host: n + ".example", User: "old"})
	}
	a, _ := start(p)
	mt := manager(a)
	click(t, mt, "+ 新建主机")
	mt.Type("with-cred")
	pmClickField(t, mt, "地址")
	mt.Type("10.0.0.9")
	click(t, mt, "新建凭据…")
	has(t, mt, "新建凭据")
	clickLast(t, mt, "名称")
	mt.Type("运维")
	clickLast(t, mt, "用户名")
	mt.Type("ops")
	clickLast(t, mt, "密码")
	mt.Type("pw")
	click(t, mt, "保存凭据")
	has(t, mt, "运维", "ops", "继承自所选凭据")
	click(t, mt, "保存主机")
	c := stored(t, p, "with-cred")
	snap, _ := p.Snapshot()
	if len(snap.Credentials) != 1 || c.CredentialID != snap.Credentials[0].ID || c.User != "" {
		t.Fatal("credential not bound", c, snap.Credentials)
	}

	click(t, mt, "n1")
	mt.ClickWith(ui.Cmd, "n2")
	mt.ClickWith(ui.Cmd, "n3")
	has(t, mt, "已选 3")
	click(t, mt, "绑定认证…")
	choose(t, mt, "使用凭据", "运维")
	has(t, mt, "密码 → 凭据 运维")
	click(t, mt, "应用到 3 个主机")
	for _, n := range []string{"n1", "n2", "n3"} {
		if c := stored(t, p, n); c.CredentialID != snap.Credentials[0].ID || c.User != "old" {
			t.Fatal("batch credential", c)
		}
	}
	click(t, mt, "n1")
	has(t, mt, "ops@n1.example:22")

	click(t, mt, "凭据")
	click(t, mt, "运维")
	has(t, mt, "被引用（4）")
	click(t, mt, "删除")
	has(t, mt, "有 4 个主机使用此凭据。删除后，这些主机改为单独保存认证设置。")
	click(t, mt, "删除凭据")
	if c := stored(t, p, "n1"); c.CredentialID != "" || c.User != "old" {
		t.Fatal("fallback", c)
	}
	if c := stored(t, p, "with-cred"); c.CredentialID != "" || c.User != "ops" {
		t.Fatal("a host without its own login keeps the credential's", c)
	}
}

// A key made beside the key field is chosen at once; the same key again is the one already saved; the
// next new host starts with the same key.
func TestKeyFromHostFormDedupeAndLastAuth(t *testing.T) {
	p := newPlatform(t)
	existing, e := p.GenerateKey("existing", "ed25519")
	if e != nil {
		t.Fatal(e)
	}
	a, _ := start(p)
	mt := manager(a)
	click(t, mt, "+ 新建主机")
	mt.Type("k1")
	pmClickField(t, mt, "地址")
	mt.Type("h1")
	click(t, mt, "用户名")
	mt.Type("u")
	choose(t, mt, "认证方式", "密钥")
	click(t, mt, "新建 / 生成…")
	click(t, mt, "导入")
	click(t, mt, "粘贴私钥")
	mt.Type(existing.Private)
	click(t, mt, "导入密钥")
	has(t, mt, "密钥已存在，已选用：existing")
	click(t, mt, "保存主机")
	if c := stored(t, p, "k1"); c.Auth != "key" || c.KeyID != existing.ID {
		t.Fatal("existing key not chosen", c)
	}
	snap, _ := p.Snapshot()
	if len(snap.Keys) != 1 {
		t.Fatal("duplicate key saved", snap.Keys)
	}

	click(t, mt, "+ 新建主机")
	mt.Type("k2")
	pmClickField(t, mt, "地址")
	mt.Type("h2")
	click(t, mt, "用户名")
	mt.Type("u")
	click(t, mt, "保存主机")
	if c := stored(t, p, "k2"); c.Auth != "key" || c.KeyID != existing.ID {
		t.Fatal("new host did not start with the last key", c)
	}

	click(t, mt, "+ 新建主机")
	click(t, mt, "新建 / 生成…")
	pmClickField(t, mt, "名称")
	mt.Type("fresh")
	clickLast(t, mt, "生成密钥")
	has(t, mt, "fresh")
	snap, _ = p.Snapshot()
	if len(snap.Keys) != 2 {
		t.Fatal(snap.Keys)
	}
}

// An imported key host without its key stays key auth with a red mark, and one button binds a key to
// every such host.
func TestMissingKeyMarkAndChooseKeyForAll(t *testing.T) {
	p := newPlatform(t)
	k, _ := p.GenerateKey("ops", "ed25519")
	for _, n := range []string{"legacy-1", "legacy-2"} {
		saveHost(t, p, model.Connection{Name: n, Host: n, User: "root", Auth: "key", NeedsKeyRebind: true, OriginalAuth: "key"})
	}
	a, _ := start(p)
	mt := manager(a)
	has(t, mt, "缺少密钥", "2 个主机缺少密钥")
	click(t, mt, "选择密钥…")
	choose(t, mt, "密钥", "ops")
	click(t, mt, "应用到 2 个主机")
	for _, n := range []string{"legacy-1", "legacy-2"} {
		if c := stored(t, p, n); c.KeyID != k.ID || c.NeedsKeyRebind {
			t.Fatal(c)
		}
	}
	if mt.HasText("缺少密钥") {
		t.Fatal("mark stays")
	}
}

// After a refused login the user may change the user name and method, which the host keeps.
func TestAuthFailureRetryWritesBack(t *testing.T) {
	p := newPlatform(t)
	h := saveHost(t, p, model.Connection{Name: "box", Host: "10.0.0.3", User: "wrong"})
	_, tt := start(p)
	p.events = append(p.events, appui.Event{Failed: h.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate"})
	tt.Frame()
	has(t, tt, "登录失败：box")
	click(t, tt, "用户名")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("root")
	choose(t, tt, "认证方式", "SSH Agent")
	click(t, tt, "保存并重试")
	if c := stored(t, p, "box"); c.User != "root" || c.Auth != "agent" {
		t.Fatal("not written back", c)
	}
	if len(p.connects) != 1 || p.connects[0].User != "root" {
		t.Fatal("no retry", p.connects)
	}
}

// The retry of a password login has the focus in the password box, and Enter there saves and retries.
func TestAuthFailureRetryPasswordTypedAndEntered(t *testing.T) {
	p := newPlatform(t)
	h := saveHost(t, p, model.Connection{Name: "box", Host: "10.0.0.3", User: "root", Auth: "password"})
	_, tt := start(p)
	p.events = append(p.events, appui.Event{Failed: h.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate"})
	tt.Frame()
	tt.Frame()
	focused := false
	for _, v := range tt.AccessAll() {
		if v.Name == "密码" && v.Password {
			focused = v.Focused
		}
	}
	if !focused {
		t.Fatal("the password box has no focus")
	}
	tt.Type("right")
	tt.Key(0, ui.KeyEnter)
	if tt.HasText("登录失败：box") {
		t.Fatal("Enter did not retry")
	}
	if len(p.connects) != 1 || p.connects[0].User != "root" {
		t.Fatal("not retried", p.connects)
	}
}

// A color picked in the host form is saved with the host.
func TestHostColorFromForm(t *testing.T) {
	p := newPlatform(t)
	saveHost(t, p, model.Connection{Name: "c1", Host: "c1.example", User: "u"})
	a, _ := start(p)
	mt := ui.NewTester(a.ManagerView, 960, 1000)
	if e := mt.RightClick("c1"); e != nil {
		t.Fatal(e)
	}
	if e := mt.ChooseMenuItem("编辑…"); e != nil {
		t.Fatal(e)
	}
	click(t, mt, "标签与备注")
	mt.Advance(time.Second)
	click(t, mt, "绿")
	click(t, mt, "保存主机")
	if c := stored(t, p, "c1"); c.Color != "#22c55e" {
		t.Fatal("color not saved", c.Color)
	}
}

// 新建 / 生成… in the main window's login retry opens 新建密钥 there, over the form, not in the manager out
// of sight; the key made is chosen in the form, and an imported key keeps the name typed for it.
func TestKeyDialogOpensOverTheFormThatAskedAndKeepsTheTypedName(t *testing.T) {
	p := newPlatform(t)
	donor := newPlatform(t)
	k, e := donor.GenerateKey("x", "ed25519")
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(t.TempDir(), "id_ed25519")
	if e := os.WriteFile(file, []byte(k.Private), 0o600); e != nil {
		t.Fatal(e)
	}
	h := saveHost(t, p, model.Connection{Name: "box", Host: "10.0.0.3", User: "u"})
	a, tt := start(p)
	a.PickFiles = func(o appui.FilePick, done func([]string)) { done([]string{file}) }
	p.events = append(p.events, appui.Event{Failed: h.ID, AuthFailed: true, Message: "ssh: handshake failed: ssh: unable to authenticate"})
	tt.Frame()
	choose(t, tt, "认证方式", "密钥")
	shown := p.managerShown
	click(t, tt, "新建 / 生成…")
	has(t, tt, "新建密钥")
	if p.managerShown != shown {
		t.Fatal("the manager was opened for it")
	}
	mt := manager(a)
	if mt.HasText("新建密钥") {
		t.Fatal("the dialog shows in the manager too")
	}
	click(t, tt, "导入")
	pmClickField(t, tt, "名称")
	tt.Type("生产跳板机")
	click(t, tt, "选择…")
	click(t, tt, "导入密钥")
	if tt.HasText("新建密钥") {
		t.Fatal("dialog stays", tt.Texts())
	}
	snap, _ := p.Snapshot()
	if len(snap.Keys) != 1 || snap.Keys[0].Name != "生产跳板机" {
		t.Fatal("saved as", snap.Keys)
	}
	has(t, tt, "生产跳板机") // chosen in the retry form
	click(t, tt, "保存并重试")
	if c := stored(t, p, "box"); c.Auth != "key" || c.KeyID != snap.Keys[0].ID {
		t.Fatal("key not chosen", c)
	}
}

// Picking several hosts sums them up in the card instead of showing the last one clicked; one host's
// card copies its address with a click and offers the tile's menu under 更多操作.
func TestHostCardPickedSummaryCopyAndMore(t *testing.T) {
	p := newPlatform(t)
	for _, n := range []string{"n1", "n2"} {
		saveHost(t, p, model.Connection{Name: n, Host: n + ".example", User: "u"})
	}
	a, main := start(p)
	mt := manager(a)
	click(t, mt, "n1")
	click(t, mt, "复制地址 u@n1.example:22")
	has(t, mt, "已复制")
	if main.Clipboard() != "u@n1.example:22" { // the app's clipboard is the main window's
		t.Fatal("copy", main.Clipboard())
	}
	click(t, mt, "n2")
	if mt.HasText("已复制") { // what was copied is n1's address, not n2's
		t.Fatal("another host's card says copied", mt.Texts())
	}
	click(t, mt, "n1")
	click(t, mt, "更多操作")
	if e := mt.ChooseMenuItem("复制主机"); e != nil {
		t.Fatal(e, mt.Menu())
	}
	has(t, mt, "编辑主机")
	click(t, mt, "取消")

	click(t, mt, "n1")
	mt.ClickWith(ui.Cmd, "n2")
	has(t, mt, "已选 2 个主机", "n1、n2")
	if mt.HasText("编辑…") || mt.HasText("复制地址 u@n2.example:22") {
		t.Fatal("the card still shows one host", mt.Texts())
	}
}

// A new host left without a name goes by its address.
func TestNewHostWithoutNameTakesItsAddress(t *testing.T) {
	p := newPlatform(t)
	a, _ := start(p)
	mt := manager(a)
	has(t, mt, "暂无主机")
	click(t, mt, "+ 新建主机")
	pmClickField(t, mt, "地址")
	mt.Type("10.0.0.9")
	click(t, mt, "用户名")
	mt.Type("root")
	clickLast(t, mt, "密码")
	mt.Type("pw")
	click(t, mt, "保存主机")
	if c := stored(t, p, "10.0.0.9"); c.Host != "10.0.0.9" {
		t.Fatal("host", c.Host)
	}
}

// What refers to a key opens with a click: a host on the hosts page, chosen even when the folder or
// search would hide it, and a credential on the credentials page.
func TestUsedByOpensHostAndCredential(t *testing.T) {
	p := newPlatform(t)
	k, _ := p.GenerateKey("ops", "ed25519")
	other := model.Folder{ID: p.NewID(), Name: "别处"}
	p.SaveFolder(other)
	saveHost(t, p, model.Connection{Name: "keyed", Host: "k.example", User: "root", Auth: "key", KeyID: k.ID})
	saveHost(t, p, model.Connection{Name: "elsewhere", Host: "e.example", User: "root", FolderID: other.ID})
	if e := p.SaveCredential(model.Credential{ID: p.NewID(), Name: "运维", User: "ops", Auth: "key", KeyID: k.ID}, nil); e != nil {
		t.Fatal(e)
	}
	a, _ := start(p)
	mt := manager(a)
	click(t, mt, "别处")
	click(t, mt, "密钥")
	click(t, mt, "ops")
	has(t, mt, "被引用（2）")
	click(t, mt, "keyed")
	has(t, mt, "复制地址 root@k.example:22", "elsewhere", "编辑…")
	if !mt.HasText("新建主机") {
		t.Fatal("not on the hosts page", mt.Texts())
	}

	click(t, mt, "密钥")
	click(t, mt, "ops")
	click(t, mt, "运维")
	has(t, mt, "新建凭据…", "被引用（0）")
	if mt.HasText("选择凭据查看详情") {
		t.Fatal("no credential chosen", mt.Texts())
	}
}

// The title strip is the manager's only drag handle: at its narrowest, with the Windows controls on the
// right, the search field gives way and blank strip stays before 导入…, at either end of the field's range.
func TestHostToolbarLeavesDragRoom(t *testing.T) {
	a, _, _ := fixture(t)
	for _, w := range []int{appui.ManagerMinWidth, 1400} {
		mt := ui.NewTester(a.ManagerView, w, 700)
		mt.SetTitleBar(ui.TitleBar{Height: 32, Right: 138})
		search, ok := mt.Find("搜索主机")
		imp, ok2 := mt.Find("导入…")
		if !ok || !ok2 {
			t.Fatal("no search field or import button", ok, ok2)
		}
		if gap := imp.X - (search.X + search.W); gap < 120 {
			t.Fatalf("width %d: %.0fpt of blank strip between the search field and 导入…", w, gap)
		}
		if search.W > 380 || search.W < 120 {
			t.Fatalf("width %d: search field %.0fpt wide", w, search.W)
		}
	}
}
