package appui_test

import (
	"encoding/pem"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"golang.org/x/crypto/ssh"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// options are the choices of the drop-down labeled label.
func options(t *testing.T, tt *ui.Tester, label string) []string {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RolePopUpButton, label)
	if !ok {
		t.Fatal("no drop-down", label, tt.Texts())
	}
	before := tt.Texts()
	pmClickAt(tt, info.Bounds)
	var out []string
	for _, s := range tt.Texts() {
		if i := slices.Index(before, s); i >= 0 {
			before = slices.Delete(before, i, i+1)
		} else {
			out = append(out, s)
		}
	}
	pmClickAt(tt, info.Bounds) // closes it
	tt.Advance(time.Second)
	return out
}

// The key, proxy and credential made inside the form of a space's host belong to that space, and the form
// offers no key of another.
func TestSpaceHostFormMakesRecordsOfItsSpace(t *testing.T) {
	_, p, _, mt, personal, _ := spacesFixture(t)
	mt.SetSize(1100, 1000)
	click(t, mt, "个人空间")
	newHost := func(name string) {
		t.Helper()
		click(t, mt, "+ 新建主机")
		mt.Type(name)
		pmClickField(t, mt, "地址")
		mt.Type("10.0.0.9")
	}
	newHost("keyed")
	pmClickField(t, mt, "用户名")
	mt.Type("root")
	choose(t, mt, "认证方式", "密钥")
	if got := options(t, mt, "密钥"); slices.Contains(got, "k") {
		t.Fatal("offers the key of 本机", got)
	}
	click(t, mt, "新建 / 生成…")
	pmClickField(t, mt, "名称")
	mt.Type("generated")
	clickLast(t, mt, "生成密钥")
	click(t, mt, "网络")
	mt.Advance(time.Second)
	click(t, mt, "新建代理…")
	pmClickField(t, mt, "名称")
	mt.Type("jump")
	pmClickField(t, mt, "地址")
	mt.Type("10.0.0.8")
	click(t, mt, "保存代理")
	click(t, mt, "保存主机")
	c := stored(t, p, "keyed")
	if c.ScopeID() != personal || c.KeyID == "" || c.ProxyID == "" {
		t.Fatalf("%+v", c)
	}

	donor := newPlatform(t)
	k, _ := donor.GenerateKey("x", "ed25519", "")
	newHost("shared-login")
	click(t, mt, "新建凭据…")
	pmClickField(t, mt, "名称")
	mt.Type("ops")
	pmClickField(t, mt, "用户名")
	mt.Type("ops")
	clickLast(t, mt, "认证方式")
	click(t, mt, "密钥")
	clickLast(t, mt, "新建 / 生成…")
	click(t, mt, "导入")
	pmClickField(t, mt, "名称")
	mt.Type("pasted")
	click(t, mt, "粘贴私钥")
	mt.Type(k.Private)
	click(t, mt, "导入密钥")
	click(t, mt, "保存凭据")
	click(t, mt, "保存主机")
	if c := stored(t, p, "shared-login"); c.ScopeID() != personal || c.CredentialID == "" {
		t.Fatalf("%+v", c)
	}
	snap, _ := p.Snapshot()
	for _, k := range snap.Keys {
		if (k.Name == "k") != (k.ScopeID() == model.LocalScope) {
			t.Fatal(k.Name, "is in", k.ScopeID())
		}
	}
	if len(snap.Keys) != 3 || snap.Proxies[0].ScopeID() != personal || snap.Credentials[0].ScopeID() != personal {
		t.Fatal(snap.Keys, snap.Proxies, snap.Credentials)
	}
}

// A batch that is refused changes no host, and the dialog says why.
func TestBatchBindingIsAllOrNothing(t *testing.T) {
	p, _, mt := binFixture(t, 0, 3)
	click(t, mt, "h1")
	mt.ClickWith(ui.Cmd, "h2")
	mt.ClickWith(ui.Cmd, "h3")
	click(t, mt, "绑定认证…")
	choose(t, mt, "认证方式", "SSH Agent")
	p.fail = true
	click(t, mt, "应用到 3 个主机")
	has(t, mt, "disk full", "应用到 3 个主机")
	if stored(t, p.fakePlatform, "h1").Auth != "password" || p.singles != 0 {
		t.Fatal("saved one by one")
	}
	p.fail = false
	choose(t, mt, "认证方式", "密码")
	pmClickField(t, mt, "密码")
	mt.Type("pw")
	click(t, mt, "应用到 3 个主机")
	snap, _ := p.Snapshot()
	if len(snap.Passwords) != 3 {
		t.Fatal(snap.Passwords)
	}
}

// Hosts of several spaces take a password together, but no key, credential or proxy: those serve only their
// own space. Hosts of one are offered what is there.
func TestBatchBindingAcrossSpaces(t *testing.T) {
	_, p, _, mt, personal, _ := spacesFixture(t)
	for _, scope := range []string{model.LocalScope, personal} {
		if e := p.SaveCredential(model.Credential{Meta: model.Meta{Scope: scope}, ID: p.NewID(), Name: "cred-" + scope, User: "u", Auth: "password"}, nil); e != nil {
			t.Fatal(e)
		}
	}
	saveHost(t, p, model.Connection{Name: "cloud", Host: "10.0.0.7", User: "root", Meta: model.Meta{Scope: personal}})
	a, _ := start(p)
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	click(t, mt, "全部主机")
	click(t, mt, "cloud")
	click(t, mt, "更多操作")
	if e := mt.ChooseMenuItem("绑定认证…"); e != nil {
		t.Fatal(e)
	}
	mt.Frame()
	if got := options(t, mt, "使用凭据"); !slices.Contains(got, "cred-"+personal) || slices.Contains(got, "cred-local") {
		t.Fatal(got)
	}
	click(t, mt, "取消")

	click(t, mt, "cloud")
	mt.ClickWith(ui.Cmd, "bastion")
	click(t, mt, "绑定认证…")
	if got := options(t, mt, "使用凭据"); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "cred-") }) {
		t.Fatal(got)
	}
	if got := options(t, mt, "认证方式"); slices.Contains(got, "密钥") || !slices.Contains(got, "SSH Agent") {
		t.Fatal(got)
	}
	if b, _ := mt.AccessByRole(ui.RoleButton, "新建代理…"); !b.Disabled {
		t.Fatal("offers a new proxy")
	}
	choose(t, mt, "认证方式", "SSH Agent")
	click(t, mt, "应用到 2 个主机")
	if stored(t, p, "cloud").Auth != "agent" || stored(t, p, "bastion").Auth != "agent" {
		t.Fatal("not applied")
	}
}

// A generated key needs a name; a private key that cannot be used says why, about its passphrase in that field.
func TestKeyDialogSaysWhatIsWrong(t *testing.T) {
	donor := newPlatform(t)
	k, _ := donor.GenerateKey("x", "ed25519", "")
	raw, e := ssh.ParseRawPrivateKey([]byte(k.Private))
	if e != nil {
		t.Fatal(e)
	}
	block, e := ssh.MarshalPrivateKeyWithPassphrase(raw, "", []byte("right"))
	if e != nil {
		t.Fatal(e)
	}
	locked := string(pem.EncodeToMemory(block))

	a, _, _ := fixture(t)
	mt := manager(a)
	click(t, mt, "密钥")
	click(t, mt, "生成密钥…")
	if b, _ := mt.AccessByRole(ui.RoleButton, "生成密钥"); !b.Disabled {
		t.Fatal("generates a key without a name")
	}
	pmClickField(t, mt, "名称")
	mt.Key(0, ui.KeyEnter)
	has(t, mt, "请输入名称")
	click(t, mt, "取消")

	for _, v := range []struct{ pem, pass, want string }{
		{"not a key", "", "不是可用的私钥"},
		{locked, "", "私钥有口令，请填写口令"},
		{locked, "wrong", "口令不正确"},
		{k.Private, "needless", "私钥没有口令，请留空"},
	} {
		click(t, mt, "导入密钥…")
		if b, _ := mt.AccessByRole(ui.RoleButton, "导入密钥"); !b.Disabled {
			t.Fatal("imports nothing")
		}
		click(t, mt, "粘贴私钥")
		mt.Type(v.pem)
		pmClickField(t, mt, "口令")
		mt.Type(v.pass)
		click(t, mt, "导入密钥")
		has(t, mt, v.want)
		if v.pem != "not a key" {
			if f, _ := pmAccess(mt, ui.RoleTextField, "口令"); !f.Invalid {
				t.Fatal("not said in the passphrase field:", v.want)
			}
			pmClickField(t, mt, "口令")
			mt.Type("x")
			if mt.HasText(v.want) {
				t.Fatal("stays while the passphrase is typed anew:", v.want)
			}
		}
		click(t, mt, "取消")
	}
}

// A key or proxy only a host in the recycle bin uses says so, cannot be deleted, and leads to the bin; once the
// host is gone for good it can.
func TestTrashedHostHoldsItsKeyAndProxy(t *testing.T) {
	p := newPlatform(t)
	k, _ := p.GenerateKey("ops", "ed25519", "")
	px := model.Proxy{ID: p.NewID(), Name: "jump", Kind: "socks5", Host: "10.0.0.8", Port: 1080}
	if e := p.SaveProxy(px, nil); e != nil {
		t.Fatal(e)
	}
	h := saveHost(t, p, model.Connection{Name: "old", Host: "10.0.0.1", User: "u", Auth: "key", KeyID: k.ID, ProxyID: px.ID, Deleted: true})
	a, _ := start(p)
	mt := manager(a)
	for _, v := range [][2]string{{"密钥", "ops"}, {"代理", "jump"}} {
		click(t, mt, v[0])
		click(t, mt, v[1])
		has(t, mt, "被引用（1）")
		if b, _ := mt.AccessByRole(ui.RoleButton, "删除"); !b.Disabled {
			t.Fatal("offers to delete", v[1])
		}
		click(t, mt, "old（回收站）")
		has(t, mt, "清空回收站（1）")
	}
	if e := p.Delete("connection", h.ID); e != nil {
		t.Fatal(e)
	}
	a, _ = start(p)
	mt = manager(a)
	click(t, mt, "密钥")
	click(t, mt, "ops")
	if b, _ := mt.AccessByRole(ui.RoleButton, "删除"); b.Disabled {
		t.Fatal("still held")
	}
}

// 已保存 shows only for a password that is saved. Without one there is a box, what is typed in it is kept, and
// left empty it saves nothing.
func TestPasswordShownSavedOnlyWhenItIs(t *testing.T) {
	p := newPlatform(t)
	k, _ := p.GenerateKey("ops", "ed25519", "")
	empty, pw := "", "pw"
	host := saveHost(t, p, model.Connection{Name: "none", Host: "a", User: "u"})
	keyed := saveHost(t, p, model.Connection{Name: "keyed", Host: "b", User: "u", Auth: "key", KeyID: k.ID})
	full := saveHost(t, p, model.Connection{Name: "full", Host: "c", User: "u"})
	px := model.Proxy{ID: p.NewID(), Name: "jump", Kind: "socks5", Host: "10.0.0.8", Port: 1080}
	cr := model.Credential{ID: p.NewID(), Name: "cred", User: "ops", Auth: "password"}
	for _, e := range []error{p.SaveConnection(host, &empty), p.SaveConnection(full, &pw), p.SaveProxy(px, &empty), p.SaveCredential(cr, &empty)} {
		if e != nil {
			t.Fatal(e)
		}
	}
	a, _ := start(p)
	saved := func() map[string]bool {
		snap, _ := p.Snapshot()
		return snap.Passwords
	}

	mt := editing(t, a, "full")
	has(t, mt, "已保存")
	click(t, mt, "取消")
	mt = editing(t, a, "none")
	if mt.HasText("已保存") {
		t.Fatal("says an empty password is saved")
	}
	click(t, mt, "保存主机")
	if saved()["connection:"+host.ID] {
		t.Fatal("saved an empty password")
	}
	mt = editing(t, a, "keyed")
	choose(t, mt, "认证方式", "密码")
	pmClickField(t, mt, "密码")
	mt.Type("typed")
	click(t, mt, "保存主机")
	if !saved()["connection:"+keyed.ID] {
		t.Fatal("dropped the password typed")
	}

	mt = manager(a)
	for _, v := range [][4]string{{"代理", "jump", "保存代理", "proxy:" + px.ID}, {"凭据", "cred", "保存凭据", "credential:" + cr.ID}} {
		click(t, mt, v[0])
		click(t, mt, v[1])
		click(t, mt, "编辑…")
		pmClickField(t, mt, "密码")
		mt.Type("typed")
		click(t, mt, v[2])
		if !saved()[v[3]] {
			t.Fatal("dropped the password typed for", v[1])
		}
		click(t, mt, "编辑…")
		has(t, mt, "已保存")
		click(t, mt, "取消")
	}
}

// An import goes into 本机, so only its folders are offered.
func TestImportOffersOnlyLocalFolders(t *testing.T) {
	_, p, _, mt, personal, _ := spacesFixture(t)
	if e := p.SaveFolder(model.Folder{ID: p.NewID(), Name: "云", Meta: model.Meta{Scope: personal}}); e != nil {
		t.Fatal(e)
	}
	p.events = append(p.events, appui.Event{Import: bulkPreview(1, 1, 0)})
	a, tt := start(p)
	tt.Frame()
	mt = ui.NewTester(a.ManagerView, 1100, 700)
	mt.Frame()
	has(t, mt, "已有的主机")
	if got := options(t, mt, "导入到文件夹"); !slices.Contains(got, "生产") || slices.Contains(got, "云") {
		t.Fatal(got)
	}
}

// A key's name emptied is refused, and the name it has comes back.
func TestKeyNameCannotBeEmptied(t *testing.T) {
	p := newPlatform(t)
	p.GenerateKey("ops", "ed25519", "")
	a, _ := start(p)
	mt := manager(a)
	click(t, mt, "密钥")
	click(t, mt, "ops")
	dblclick(t, mt, "密钥名称 ops")
	mt.Key(ui.Cmd, ui.KeyA)
	mt.Key(0, ui.KeyBackspace)
	mt.Key(0, ui.KeyEnter)
	has(t, mt, "名称不能为空", "ops")
	if snap, _ := p.Snapshot(); snap.Keys[0].Name != "ops" {
		t.Fatal(snap.Keys[0].Name)
	}
}

func TestTagsSplitAtChineseCommas(t *testing.T) {
	a, p := twoHosts(t)
	mt := editing(t, a, "alpha")
	mt.SetSize(960, 1000)
	click(t, mt, "标签与备注")
	mt.Advance(time.Second)
	pmClickField(t, mt, "标签")
	mt.Type("生产，数据库、web, 生产")
	click(t, mt, "保存主机")
	if got := stored(t, p, "alpha").Tags; !slices.Equal(got, []string{"生产", "数据库", "web"}) {
		t.Fatalf("%q", got)
	}
}
