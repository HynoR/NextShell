package exchange

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/model"
)

// sshHome writes files, named from the home directory, and returns that directory.
func sshHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for name, text := range files {
		file := filepath.Join(home, filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(file), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(file, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return home
}

func TestDecodeSSHConfig(t *testing.T) {
	const main = ".ssh/config"
	for name, c := range map[string]struct {
		files map[string]string
		want  []string // name=user@host:port, then its auth and key
		notes []string
	}{
		"plain": {map[string]string{main: "# mine\nHost web\n  HostName 10.0.0.1\n  User root\n  Port 2222\n"},
			[]string{"web=root@10.0.0.1:2222 password"}, nil},
		"no HostName, user or port": {map[string]string{main: "Host web.example.com\n"},
			[]string{"web.example.com=me@web.example.com:22 password"}, []string{"没有写用户名，使用本机用户名「me」：web.example.com"}},
		"equals, quotes, case, comments, CRLF, BOM": {map[string]string{main: "\ufeffHOST=\"my web\" 'b'\r\n\thostname = \"10.0.0.1\" # here\r\n\tUser=\"a b\"\r\n\tport=\"23\"\r\n"},
			[]string{"my web=a b@10.0.0.1:23 password"}, []string{"与前面的主机相同，已跳过：b"}},
		"first value wins, Host * fills the rest": {map[string]string{main: "User early\nHost web\n User late\n Port 1\n Port 2\nHost *\n Port 9\n HostName %h.lan\nHost web\n HostName no\n"},
			[]string{"web=early@web.lan:1 password"}, []string{"通配符 Host 只用作默认值，不导入：*"}},
		"patterns and negation": {map[string]string{main: "Host web-? !web-2\n User root\nHost web-1 web-2 web-10\nHost *\n User other\n"},
			[]string{"web-1=root@web-1:22 password", "web-2=other@web-2:22 password", "web-10=other@web-10:22 password"}, []string{"通配符 Host 只用作默认值，不导入：web-?、*"}},
		"Match is not applied nor run": {map[string]string{main: "Host web\n User root\nMatch exec \"touch ran\"\n Port 9\n Include missing\nMatch all\n Port 8\nHost db\n User root\n"},
			[]string{"web=root@web:22 password", "db=root@db:22 password"}, []string{"不支持 Match，已跳过 2 段"}},
		"keys": {map[string]string{main: "User root\nHost a b\n IdentityFile ~/.ssh/id_work\n IdentityFile second\nHost c\n IdentityFile none\nHost d\n IdentityFile \"~/my keys/%n\"\n"},
			[]string{"a=root@a:22 privateKey id_work", "b=root@b:22 privateKey id_work", "c=root@c:22 password", "d=root@d:22 privateKey d"},
			[]string{"密钥文件「id_work」不会导入，使用它的主机：a、b", "密钥文件「d」不会导入，使用它的主机：d"}},
		"two keys of one file name": {map[string]string{main: "User root\nHost a\n IdentityFile ~/a/id\nHost b\n IdentityFile ~/b/id\n"},
			[]string{"a=root@a:22 privateKey", "b=root@b:22 privateKey"}, []string{"密钥文件「id」不会导入，使用它的主机：a", "密钥文件「id」不会导入，使用它的主机：b"}},
		"jump hosts": {map[string]string{main: "User root\nHost a\n ProxyJump bastion\nHost b\n ProxyCommand ssh -W %h:%p bastion\nHost c\n ProxyCommand none\n ProxyJump late\n"},
			[]string{"a=root@a:22 password", "b=root@b:22 password", "c=root@c:22 password"}, []string{"需经跳板机或代理命令连接，直接连接可能失败：a、b"}},
		"bad port and open quote": {map[string]string{main: "User root\nHost a\n Port 70000\nHost b\n Port ssh\nHost c\n HostName \"x\n Port 0022\nHost \"d\n Port 7\n"},
			[]string{"c=root@c:22 password"}, []string{"「a」的端口无效，已跳过", "「b」的端口无效，已跳过", "「config」第 7 行无法识别，已跳过", "「config」第 9 行无法识别，已跳过"}},
		"includes": {map[string]string{
			main:                "Include conf.d/* ~/other none.d/*\nHost web\n Include web.conf\n User late\nHost last\n",
			".ssh/conf.d/1":     "Host one\n User u1\n",
			".ssh/conf.d/2":     "Host two\n User u2\n",
			".ssh/conf.d/.skip": "Host hidden\n",
			"other":             "Host three\n User u3\n",
			".ssh/web.conf":     "User early\nHost last\n User never\nHost web\n Port 5\n",
		}, []string{"one=u1@one:22 password", "two=u2@two:22 password", "three=u3@three:22 password", "web=early@web:5 password", "last=me@last:22 password"},
			[]string{"没有写用户名，使用本机用户名「me」：last"}},
		"include cycle and a missing file": {map[string]string{main: "Include a gone\nHost web\n User root\n", ".ssh/a": "Include config\nHost a\n User root\n"},
			[]string{"a=root@a:22 password", "web=root@web:22 password"}, []string{"「config」循环 Include，已跳过", "找不到 Include 的文件「gone」"}},
	} {
		t.Run(name, func(t *testing.T) {
			home := sshHome(t, c.files)
			entries, notes, e := DecodeSSHConfig(filepath.Join(home, ".ssh", "config"), home, "me")
			if e != nil {
				t.Fatal(e)
			}
			var got []string
			for _, v := range entries {
				s := fmt.Sprintf("%s=%s@%s:%d %s", v.Name, v.Username, v.Host, v.Port, v.AuthType)
				if v.KeyRef != nil {
					s += " " + v.KeyRef.Name
				}
				got = append(got, s)
				if e := FromEntry(v, nil).Validate(); e != nil {
					t.Error(v.Name, e)
				}
				if v.PasswordUnavailable != (v.AuthType == "password") {
					t.Error(v.Name, "password marked wrongly")
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("hosts\n got %q\nwant %q", got, c.want)
			}
			if !slices.Equal(notes, c.notes) {
				t.Errorf("notes\n got %q\nwant %q", notes, c.notes)
			}
		})
	}
}

// Includes are bounded in depth and in all: a chain past OpenSSH's depth stops with a note, and
// files that include each other's copies over and over fail instead of filling the memory.
func TestDecodeSSHConfigLimits(t *testing.T) {
	files := map[string]string{".ssh/config": "Include f0\nHost web\n User root\n"}
	for i := range 20 {
		files[fmt.Sprint(".ssh/f", i)] = fmt.Sprintf("Include f%d\nHost h%d\n User root\n", i+1, i)
	}
	home := sshHome(t, files)
	entries, notes, e := DecodeSSHConfig(filepath.Join(home, ".ssh", "config"), home, "me")
	if e != nil || len(entries) != sshConfigDepth+1 || !slices.Equal(notes, []string{"「f16」的 Include 层数过多，已跳过"}) {
		t.Fatal(len(entries), notes, e)
	}

	clear(files)
	files[".ssh/config"] = strings.Repeat("Include f0\n", 10)
	for i := range 10 {
		files[fmt.Sprint(".ssh/f", i)] = strings.Repeat(fmt.Sprintf("Include f%d\n", i+1), 10)
	}
	home = sshHome(t, files)
	if _, _, e := DecodeSSHConfig(filepath.Join(home, ".ssh", "config"), home, "me"); !errors.Is(e, errSSHConfigSize) {
		t.Fatal(e)
	}
	home = sshHome(t, map[string]string{".ssh/config": strings.Repeat("#", sshConfigBytes+1)})
	if _, _, e := DecodeSSHConfig(filepath.Join(home, ".ssh", "config"), home, "me"); !errors.Is(e, errSSHConfigSize) {
		t.Fatal(e)
	}
}

// Overwriting a saved host with one of an SSH config that names no key keeps how it logs in, its tags
// and its notes: the file says nothing of them.
func TestSSHConfigOverwriteKeepsTheLogin(t *testing.T) {
	home := sshHome(t, map[string]string{".ssh/config": "Host new\n HostName 10.0.0.1\n User root\n"})
	entries, _, e := DecodeSSHConfig(filepath.Join(home, ".ssh", "config"), home, "")
	if e != nil {
		t.Fatal(e)
	}
	old := model.Connection{ID: "1", Name: "old", Host: "10.0.0.1", Port: 22, User: "root", Auth: "key", KeyID: "k", Tags: []string{"prod"}, Notes: "n"}
	got := MergeEntry(old, entries[0], nil)
	if got.Name != "new" || got.Auth != "key" || got.KeyID != "k" || got.NeedsKeyRebind || len(got.Tags) != 1 || got.Notes != "n" {
		t.Fatalf("%+v", got)
	}
}
