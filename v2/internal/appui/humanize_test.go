package appui

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/transfer"
)

type pipeEnds struct {
	io.Reader
	io.WriteCloser
}

// memoryClient is a client of an SFTP server in memory that holds the file /f.
func memoryClient(t *testing.T) *sftpfs.Client {
	t.Helper()
	upR, upW := io.Pipe()
	downR, downW := io.Pipe()
	server := sftp.NewRequestServer(pipeEnds{upR, downW}, sftp.InMemHandler())
	go server.Serve()
	raw, e := sftp.NewClientPipe(downR, upW)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { downW.Close(); upR.Close(); raw.Close(); server.Close() })
	c := &sftpfs.Client{Client: raw}
	if e = c.UploadReader(t.Context(), strings.NewReader("x"), "/f", false, 0o600, nil); e != nil {
		t.Fatal(e)
	}
	return c
}

// answer serves one TCP connection with reply, once it has read something.
func answer(t *testing.T, reply []byte) (host string, port int) {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		c.Read(make([]byte, 256))
		c.Write(reply)
		io.Copy(io.Discard, c) // until the client is done: closing on unread data drops the reply on Windows
	}()
	return "127.0.0.1", l.Addr().(*net.TCPAddr).Port
}

// remoteTar is a server whose tar sends one entry, h, without its contents.
type remoteTar struct{ h tar.Header }

func (r remoteTar) Run(_ context.Context, _ string, _ io.Reader, out, _ io.Writer) error {
	gz := gzip.NewWriter(out)
	if e := tar.NewWriter(gz).WriteHeader(&r.h); e != nil {
		return e
	}
	return gz.Close()
}

// The errors are the ones the packages really return, so that a change of their wording shows here.
func TestHumanizeRealErrors(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	there := filepath.Join(dir, "there")
	if e := os.WriteFile(there, nil, 0o600); e != nil {
		t.Fatal(e)
	}
	c := memoryClient(t)

	if e := c.UploadReader(ctx, strings.NewReader("x"), "/g", false, 0o600, nil); e != nil {
		t.Fatal(e)
	}

	_, private, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	block, e := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("secret"))
	if e != nil {
		t.Fatal(e)
	}
	locked := string(pem.EncodeToMemory(block))
	inspect := func(pem, pass string) error { _, e := sshclient.InspectKey(pem, pass); return e }

	dial := func(o sshclient.Options) error {
		o.Connection.Name, o.Connection.User = "h", "u"
		if o.Connection.Host == "" {
			o.Connection.Host, o.Connection.Port = "127.0.0.1", 22
		}
		s, e := sshclient.Dial(ctx, o)
		if e == nil {
			s.Close()
		}
		return e
	}
	viaProxy := func(kind string, reply ...byte) error {
		p := &model.Proxy{Name: "p", Kind: kind}
		p.Host, p.Port = answer(t, reply)
		return dial(sshclient.Options{Connection: model.Connection{Auth: "password"}, Proxy: p})
	}
	oldServer := func() error {
		signer, _ := ssh.NewSignerFromKey(private)
		cfg := &ssh.ServerConfig{NoClientAuth: true, Config: ssh.Config{KeyExchanges: []string{ssh.InsecureKeyExchangeDH1SHA1}}}
		cfg.AddHostKey(signer)
		l, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		defer l.Close()
		go func() {
			if c, e := l.Accept(); e == nil {
				ssh.NewServerConn(c, cfg)
				c.Close()
			}
		}()
		at := l.Addr().(*net.TCPAddr)
		return dial(sshclient.Options{Connection: model.Connection{Auth: "password", Host: "127.0.0.1", Port: at.Port}})
	}
	unpack := func(h tar.Header) error {
		h.Name = "a"
		return transfer.DownloadPacked(ctx, remoteTar{h}, "/d", filepath.Join(dir, "new"), nil)
	}
	noOverwrite := func() error {
		all := []string{"hardlink@openssh.com", "posix-rename@openssh.com", "statvfs@openssh.com"}
		if e := sftp.SetSFTPExtensions(); e != nil {
			t.Fatal(e)
		}
		defer sftp.SetSFTPExtensions(all...)
		return memoryClient(t).UploadReader(ctx, strings.NewReader("y"), "/f", true, 0o600, nil)
	}

	const exists = "目标已存在"
	for _, v := range []struct {
		name string
		err  error
		want string
	}{
		{"no agent there", dial(sshclient.Options{Connection: model.Connection{Auth: "agent"}, AgentSocket: filepath.Join(dir, "none")}), "SSH Agent 未运行或无法连接"},
		{"SOCKS4 refuses", viaProxy("socks4", 0, 91, 0, 0, 0, 0, 0, 0), "代理拒绝了连接"},
		{"SOCKS5 fails", viaProxy("socks5", 5, 0, 5, 1, 0, 1, 0, 0, 0, 0, 0, 0), "代理拒绝了连接"},
		{"SOCKS5 has a rule against it", viaProxy("socks5", 5, 0, 5, 2, 0, 1, 0, 0, 0, 0, 0, 0), "代理拒绝了连接"},
		{"SOCKS5 wants a password", viaProxy("socks5", 5, 255), "代理认证失败，请检查用户名和密码"},
		{"old algorithms", oldServer(), "没有双方都支持的加密算法，服务器可能过旧"},
		{"locked key", inspect(locked, ""), "私钥有口令，请填写口令"},
		{"wrong passphrase", inspect(locked, "x"), "口令不正确"},
		{"wrong passphrase, PEM", x509.IncorrectPasswordError, "口令不正确"},
		{"PuTTY key", inspect("PuTTY-User-Key-File-3: ssh-ed25519\n", ""), "不是可用的私钥，.ppk 请先转换成 OpenSSH 格式"},
		{"no overwrite", noOverwrite(), "服务器不支持覆盖写入，原文件未改动"},
		{"upload", c.UploadReader(ctx, strings.NewReader("y"), "/f", false, 0o600, nil), exists},
		{"upload folder", c.UploadTree(ctx, dir, "/f", nil), exists},
		{"download", c.Download(ctx, "/f", there, false, nil), exists},
		{"download folder", c.DownloadTree(ctx, "/", there, nil), exists},
		{"download packed", transfer.DownloadPacked(ctx, nil, "/d", there, nil), exists},
		{"upload onto a folder", c.UploadReader(ctx, strings.NewReader("y"), "/", false, 0o600, nil), "目标位置已有同名文件夹"},
		{"download onto a folder", c.Download(ctx, "/f", dir, false, nil), "目标位置已有同名文件夹"},
		{"folder onto a folder", transfer.DownloadPacked(ctx, nil, "/d", dir, nil), "目标位置已有同名文件夹"},
		{"rename", c.RenamePath("/f", "/g"), exists},
		{"onto itself", c.RenamePath("/f", "/f"), "源和目标是同一个文件"},
		{"hard link", unpack(tar.Header{Typeflag: tar.TypeLink, Linkname: "b"}), "文件夹里有硬链接等特殊文件，无法打包下载"},
		{"too large", unpack(tar.Header{Typeflag: tar.TypeReg, Size: 11 << 30}), "文件夹超过 10 GiB，无法打包下载"},
	} {
		if v.err == nil {
			t.Errorf("%s: no error", v.name)
		} else if got, ok := humanize(v.err.Error()); !ok || got != v.want {
			t.Errorf("%s: %q reads %q", v.name, v.err, got)
		}
	}
	// Too slow to cause for real: a hundred thousand entries, or 64 MiB of headers.
	for _, msg := range []string{"archive entry/metadata limit exceeded", "archive metadata exceeds limit", "SSH_AUTH_SOCK 未设置"} {
		if _, ok := humanize(msg); !ok {
			t.Errorf("%q is not known", msg)
		}
	}
}
