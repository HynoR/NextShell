package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/testutil"
)

// sftpFake is the fake backend with real SFTP from the in-process test server.
type sftpFake struct {
	*fake
	client *sftpfs.Client
}

func (f *sftpFake) SFTP(ctx context.Context, _ string, fn func(*sftpfs.Client) error) error {
	return fn(f.client)
}
func (*sftpFake) AgentDownloadDir() string { return "" }

// fileGateway serves a gateway whose "remote" session reaches a temp dir over SFTP; it returns the
// remote root and the local download directory.
func fileGateway(t *testing.T) (*Gateway, string, string) {
	t.Helper()
	testutil.RequirePOSIXRemote(t)
	root := t.TempDir()
	server, e := testutil.New(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	session, e := sshclient.Dial(context.Background(), server.Options())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { session.Close() })
	c, cleanup, e := session.OpenSFTPContext(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(cleanup)
	g := New(&sftpFake{fake: &fake{}, client: &sftpfs.Client{Client: c}}, nil)
	down := filepath.Join(t.TempDir(), "dl")
	g.SetDownloadDir(down)
	return g, root, down
}

func wantCode(t *testing.T, r Result, want string) {
	t.Helper()
	if r.OK || r.Error.Code != want {
		t.Fatalf("want %s, got %+v %+v", want, r.Error, r.Data)
	}
}

func TestFileReadTailAndSHA(t *testing.T) {
	g, root, _ := fileGateway(t)
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.WriteString("password=TOPSECRET\n")
	body := b.String()
	p := filepath.Join(root, "app.log")
	if e := os.WriteFile(p, []byte(body), 0o644); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256([]byte(body))
	d := data(t, invoke(g, "o", "file_read", Arguments{Target: "remote", Path: p, Offset: 2, Limit: 3}))
	if d["content"] != "line 3\nline 4\nline 5" || d["truncated"] != true || d["sha256"] != hex.EncodeToString(sum[:]) || d["totalLines"] != 51 || d["startLine"] != 3 {
		t.Fatal(d)
	}
	d = data(t, invoke(g, "o", "file_read", Arguments{Target: "remote", Path: p, Tail: 2}))
	c := d["content"].(string)
	if !strings.HasPrefix(c, "line 50\npassword=") || strings.Contains(c, "TOPSECRET") || d["totalBytes"] != len(body) {
		t.Fatal(d)
	}
	wantCode(t, invoke(g, "o", "file_read", Arguments{Target: "remote", Path: p, Tail: 2, Limit: 1}), "invalid_argument")
	wantCode(t, invoke(g, "o", "file_read", Arguments{Target: "remote", Path: filepath.Join(root, "nope")}), "not_found")

	st := data(t, invoke(g, "o", "file_stat", Arguments{Target: "remote", Path: p}))
	if st["type"] != "file" || st["size"] != int64(len(body)) || st["isDir"] != false {
		t.Fatal(st)
	}
	os.Mkdir(filepath.Join(root, "sub"), 0o755)
	ls := data(t, invoke(g, "o", "file_list", Arguments{Target: "remote", Path: root, Limit: 1}))
	entries := ls["entries"].([]map[string]any)
	if ls["total"] != 2 || len(entries) != 1 || entries[0]["name"] != "app.log" || ls["truncated"] != true {
		t.Fatal(ls)
	}
}

func TestFileReadCredentialNeedsConsentAndManualApproval(t *testing.T) {
	g, root, _ := fileGateway(t)
	env := filepath.Join(root, ".env")
	os.WriteFile(env, []byte("X=1\n"), 0o600)
	link := filepath.Join(root, "innocent.txt")
	os.Symlink(env, link)
	g.SetAutoApprove(UntilExit)
	for _, p := range []string{env, link} {
		wantCode(t, invoke(g, "o", "file_read", Arguments{Target: "remote", Path: p}), "consent_required")
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: "download", LocalName: "x"}), "consent_required")
	}
	a := Arguments{Target: "remote", Path: env, AllowSensitive: true}
	id := pendingID(t, invoke(g, "o", "file_read", a)) // manual even under auto-approve
	g.Respond(id, true)
	if d := data(t, invoke(g, "o", "file_read", a)); d["content"] != "X=1" {
		t.Fatal(d)
	}
}

func TestFileTransferDownload(t *testing.T) {
	g, root, down := fileGateway(t)
	body := strings.Repeat("中文 data\n", 5000)
	p := filepath.Join(root, "big.txt")
	os.WriteFile(p, []byte(body), 0o644)
	a := Arguments{Target: "remote", Path: p, Direction: "download", LocalName: "logs/big.txt"}
	id := pendingID(t, invoke(g, "o", "file_transfer", a))
	g.Respond(id, true)
	d := data(t, invoke(g, "o", "file_transfer", a))
	sum := sha256.Sum256([]byte(body))
	local := filepath.Join(down, "logs", "big.txt")
	got, _ := os.ReadFile(local)
	if d["localPath"] != local || d["bytes"] != int64(len(body)) || d["sha256"] != hex.EncodeToString(sum[:]) || string(got) != body {
		t.Fatal(d)
	}
	// no overwrite without asking; with overwrite it is replaced
	g.SetAutoApprove(UntilExit)
	wantCode(t, invoke(g, "o", "file_transfer", a), "invalid_argument")
	a.Overwrite = true
	data(t, invoke(g, "o", "file_transfer", a))
	// the size cap
	g.SetMaxDownload(10)
	a.LocalName = "small.txt"
	wantCode(t, invoke(g, "o", "file_transfer", a), "invalid_argument")
}

func TestFileTransferRefusesEscapes(t *testing.T) {
	g, root, down := fileGateway(t)
	p := filepath.Join(root, "f")
	os.WriteFile(p, []byte("x"), 0o644)
	g.SetAutoApprove(UntilExit)
	for _, name := range []string{"/etc/passwd", "../x", "a/../../x", "..", ".", "a/..", `..\x`} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: "download", LocalName: name}), "invalid_argument")
	}
	outside := t.TempDir()
	os.MkdirAll(down, 0o755)
	os.Symlink(outside, filepath.Join(down, "out"))
	os.Symlink(filepath.Join(outside, "t"), filepath.Join(down, "file-link"))
	for _, name := range []string{"out/x", "file-link"} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: "download", LocalName: name, Overwrite: true}), "forbidden")
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Fatal("wrote outside", left)
	}
}

func TestFileToolsHaltedAndListed(t *testing.T) {
	g, root, _ := fileGateway(t)
	p := filepath.Join(root, "f")
	os.WriteFile(p, []byte("x"), 0o644)
	g.Halt(true)
	for _, tool := range []string{"file_stat", "file_list", "file_read", "file_transfer"} {
		wantCode(t, invoke(g, "o", tool, Arguments{Target: "remote", Path: p, Direction: "download", LocalName: "f"}), "forbidden")
	}
	for _, tool := range []string{"file_stat", "file_list", "file_read", "file_transfer"} {
		s := spec(tool)
		if s == nil || s.ReadOnly == (tool == "file_transfer") || s.Gated != (tool == "file_transfer") {
			t.Fatal(tool, s)
		}
	}
	// without SFTP in the backend the tools are unavailable, and local shells are refused
	plain := New(&fake{}, nil)
	wantCode(t, invoke(plain, "o", "file_stat", Arguments{Target: "remote", Path: "/"}), "unavailable")
	wantCode(t, invoke(plain, "o", "file_stat", Arguments{Target: "local", Path: "/"}), "unavailable")
}
