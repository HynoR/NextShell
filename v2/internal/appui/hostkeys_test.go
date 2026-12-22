package appui_test

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
)

// keysPlatform holds its own trusted host keys, and counts how often they are read and removed.
type keysPlatform struct {
	*fakePlatform
	keys           []model.HostKey
	revision       uint64
	reads, forgets int
	err            error
}

func (p *keysPlatform) HostKeysRevision() uint64 { return p.revision }
func (p *keysPlatform) HostKeys() ([]model.HostKey, error) {
	p.reads++
	return slices.Clone(p.keys), p.err
}
func (p *keysPlatform) ForgetHostKeys(addresses []string) error {
	p.forgets++
	if p.err != nil {
		return p.err
	}
	p.revision++
	p.keys = slices.DeleteFunc(p.keys, func(k model.HostKey) bool { return slices.Contains(addresses, k.Address) })
	return nil
}
func (p *keysPlatform) pin(address, fp string) {
	p.revision++
	p.keys = append(p.keys, model.HostKey{Address: address, Fingerprint: fp})
}
func (p *keysPlatform) addresses() (out []string) {
	for _, k := range p.keys {
		out = append(out, k.Address)
	}
	return out
}

// hostKeysPage opens the page with keys at addresses, over the hosts already saved in p.
func hostKeysPage(t *testing.T, p *keysPlatform, addresses ...string) (*appui.App, *ui.Tester) {
	t.Helper()
	for _, at := range addresses {
		p.pin(at, "SHA256:fp-"+at)
	}
	a := appui.New(p)
	mt := manager(a)
	click(t, mt, "主机密钥")
	return a, mt
}

func texts(tt *ui.Tester, among ...string) (out []string) {
	for _, s := range tt.Texts() {
		if slices.Contains(among, s) {
			out = append(out, s)
		}
	}
	return slices.Compact(out) // a cell's text also names its row
}

func TestHostKeysNameTheirHosts(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	saveHost(t, p.fakePlatform, model.Connection{Name: "db", Host: "10.0.0.2", Port: 2222, User: "root"})
	saveHost(t, p.fakePlatform, model.Connection{Name: "web-a", Host: "10.0.0.10", User: "root"})
	saveHost(t, p.fakePlatform, model.Connection{Name: "web-b", Host: "10.0.0.10", User: "ops"})
	saveHost(t, p.fakePlatform, model.Connection{Name: "gone", Host: "10.0.0.3", User: "root", Deleted: true})
	_, mt := hostKeysPage(t, p, "10.0.0.10:22", "10.0.0.2:2222", "10.0.0.2:22", "10.0.0.3:22")
	has(t, mt, "db", "web-a 等 2 个", "gone", "无对应主机 1", "共 4 个")
	// By number, not as text; a port is part of the address.
	if got := texts(mt, p.addresses()...); !slices.Equal(got, []string{"10.0.0.2:22", "10.0.0.2:2222", "10.0.0.3:22", "10.0.0.10:22"}) {
		t.Fatal(got)
	}
	click(t, mt, "无对应主机 1")
	if got := texts(mt, p.addresses()...); !slices.Equal(got, []string{"10.0.0.2:22"}) {
		t.Fatal(got)
	}
}

// The page follows keys trusted meanwhile, and says why they cannot be read.
func TestHostKeysFollowChangesAndFailures(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	_, mt := hostKeysPage(t, p, "10.0.0.1:22")
	has(t, mt, "共 1 个")
	p.pin("web.example:22", "SHA256:def")
	mt.Frame()
	has(t, mt, "共 2 个")
	p.err = errors.New("disk I/O error")
	p.pin("x:22", "SHA256:x")
	mt.Frame()
	has(t, mt, "无法读取主机密钥", "disk I/O error")
}

func TestHostKeysSearch(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	saveHost(t, p.fakePlatform, model.Connection{Name: "Web-One", Host: "10.0.0.1", User: "root"})
	_, mt := hostKeysPage(t, p, "10.0.0.1:22", "db.example:22", "git.example:22")
	p.keys[2].Fingerprint = "SHA256:QmZz"
	p.revision++
	for query, want := range map[string]string{"web-ONE": "10.0.0.1:22", "DB.exa": "db.example:22", "qmzz": "git.example:22"} {
		click(t, mt, "搜索主机密钥")
		mt.Key(ui.Cmd, ui.KeyA)
		mt.Type(query)
		if got := texts(mt, p.addresses()...); !slices.Equal(got, []string{want}) {
			t.Fatal(query, got)
		}
		has(t, mt, "共 1 个")
	}
	mt.Type("nothing")
	has(t, mt, "没有匹配的主机密钥")
}

func TestHostKeysRemoveOnlyTheVisibleSelection(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	saveHost(t, p.fakePlatform, model.Connection{Name: "web", Host: "10.0.0.1", User: "root"})
	_, mt := hostKeysPage(t, p, "10.0.0.1:22", "10.0.0.2:22", "10.0.0.3:22")
	click(t, mt, "选择 10.0.0.1:22")
	has(t, mt, "移除所选 1 个")
	click(t, mt, "无对应主机 2") // hides the one chosen
	if mt.HasText("移除所选 1 个") {
		t.Fatal("a hidden key can be removed")
	}
	click(t, mt, "全选")
	click(t, mt, "移除所选 2 个")
	has(t, mt, "移除所选 2 个主机密钥？")
	p.err = errors.New("disk I/O error") // all or none: what could not be removed stays, still chosen
	click(t, mt, "移除 2 个主机密钥")
	p.err = nil
	has(t, mt, "disk I/O error", "10.0.0.2:22", "10.0.0.3:22")
	click(t, mt, "移除所选 2 个")
	click(t, mt, "移除 2 个主机密钥")
	if got := p.addresses(); !slices.Equal(got, []string{"10.0.0.1:22"}) || p.forgets != 2 {
		t.Fatal(got, p.forgets)
	}
	has(t, mt, "已移除 2 个主机密钥", "没有无对应主机的密钥")
	click(t, mt, "全部")
	has(t, mt, "10.0.0.1:22", "移除所选 1 个") // the choice the filter hid
	click(t, mt, "移除 10.0.0.1:22")
	click(t, mt, "移除")
	has(t, mt, "首次连接并信任的主机密钥将显示在此处")
	p.pin("10.0.0.1:22", "SHA256:again")
	mt.Frame()
	has(t, mt, "SHA256:again")
	if mt.HasText("移除所选 1 个") {
		t.Fatal("a key trusted again is still chosen")
	}
}

// With a thousand keys only the rows in sight are built, and the keys are read when they change, not every frame.
func TestHostKeysOfAThousandHosts(t *testing.T) {
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	for i := range 1000 {
		p.pin(fmt.Sprintf("10.0.%d.%d:22", i/250, i%250), fmt.Sprintf("SHA256:%d", i))
	}
	_, mt := hostKeysPage(t, p)
	built := 0
	for _, v := range mt.AccessAll() {
		if strings.HasPrefix(v.Name, "选择 ") {
			built++
		}
	}
	if built == 0 || built > 60 {
		t.Fatal("rows built:", built)
	}
	for range 10 {
		mt.Frame()
	}
	if p.reads != 1 {
		t.Fatal("reads:", p.reads)
	}
	p.pin("10.0.0.0:21", "SHA256:new") // a connection trusts one while the page is open
	mt.Frame()
	has(t, mt, "10.0.0.0:21", "共 1001 个")
	if p.reads != 2 {
		t.Fatal("reads:", p.reads)
	}
}

// hostKeyShots shows the page 主机密钥 with a thousand keys, several chosen, its filter, and at the
// manager's least width.
func hostKeyShots(t *testing.T, shot func(*ui.Tester, string)) {
	t.Helper()
	p := &keysPlatform{fakePlatform: newPlatform(t)}
	roles := []string{"web", "db", "redis", "gateway", "kafka"}
	hosts := make([]model.Connection, 0, 1000)
	for i := range 1000 {
		c := model.Connection{ID: p.NewID(), Name: fmt.Sprintf("prod-%s-%03d", roles[i%5], i/5+1), Host: fmt.Sprintf("10.20.%d.%d", i/250, i%250+1), Port: 22, User: "root", Auth: "password", Encoding: "utf-8"}
		switch {
		case i%9 == 4:
			c.Port = 2222
		case i%50 == 7:
			c.Host = fmt.Sprintf("%s-%d.internal.example.com", roles[i%5], i)
		}
		sum := sha256.Sum256([]byte(c.Name))
		p.pin(c.Address(), "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]))
		if i%27 == 3 {
			continue // a key without its host
		}
		c.Deleted = i == 5
		hosts = append(hosts, c)
		if i == 1 {
			c.ID, c.Name = p.NewID(), "prod-db-001-readonly"
			hosts = append(hosts, c)
		}
	}
	for _, c := range hosts {
		saveHost(t, p.fakePlatform, c)
	}
	a := appui.New(p)
	st := ui.NewTester(a.SettingsView, 880, 1480)
	click(t, st, "终端")
	shot(st, "21-settings-host-keys")
	mt := ui.NewTester(a.ManagerView, 1200, 760)
	mt.SetTitleBar(secondaryBar)
	click(t, mt, "主机密钥")
	shot(mt, "21a-manager-host-keys")
	for _, at := range []string{"10.20.0.1:22", "10.20.0.3:22", "10.20.0.4:22"} {
		click(t, mt, "选择 "+at)
	}
	shot(mt, "21b-manager-host-keys-selected")
	mt.SetSize(appui.ManagerMinWidth, 560)
	shot(mt, "21c-manager-host-keys-narrow")
	mt.SetTitleBar(ui.TitleBar{Height: 32, Right: 138}) // Windows
	shot(mt, "21d-manager-host-keys-narrow-windows")
	mt.SetTitleBar(secondaryBar)
	mt.SetSize(1200, 760)
	click(t, mt, "移除所选 3 个")
	shot(mt, "21e-manager-host-keys-confirm")
	click(t, mt, "取消")
	click(t, mt, "无对应主机 37")
	shot(mt, "21f-manager-host-keys-orphans")
}
