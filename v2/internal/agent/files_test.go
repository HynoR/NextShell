package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	before func() // when set, runs before each use of SFTP
}

func (f *sftpFake) SFTP(ctx context.Context, _ string, fn func(*sftpfs.Client) error) error {
	if f.before != nil {
		f.before()
	}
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

func TestFileTransferCredentialNeedsConsentAndManualApproval(t *testing.T) {
	g, root, _ := fileGateway(t)
	env := filepath.Join(root, ".env")
	os.WriteFile(env, []byte("X=1\n"), 0o600)
	link := filepath.Join(root, "innocent.txt")
	os.Symlink(env, link)
	g.SetAutoApprove(UntilExit)
	for _, p := range []string{env, link} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: "download", LocalName: "x"}), "consent_required")
	}
	a := Arguments{Target: "remote", Path: link, Direction: "download", LocalName: "x", AllowSensitive: true}
	r := invoke(g, "o", "file_transfer", a) // manual even under auto-approve
	id := pendingID(t, r)
	if r.Data.(map[string]any)["tier"] != "sensitive" {
		t.Fatal(r.Data)
	}
	g.Respond(id, true)
	data(t, invoke(g, "o", "file_transfer", a))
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

func TestFileTransferHaltedAndListed(t *testing.T) {
	g, root, down := fileGateway(t)
	p := filepath.Join(root, "f")
	os.WriteFile(p, []byte("x"), 0o644)
	os.MkdirAll(down, 0o755)
	os.WriteFile(filepath.Join(down, "f"), []byte("x"), 0o644)
	g.SetAutoApprove(UntilExit)
	g.Halt(true)
	for _, dir := range []string{"download", "upload"} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: dir, LocalName: "f", Overwrite: true}), "forbidden")
	}
	if s := spec("file_transfer"); s == nil || s.ReadOnly || !s.Gated {
		t.Fatal(s)
	}
	for _, gone := range []string{"file_stat", "file_list", "file_read"} {
		if spec(gone) != nil {
			t.Fatal(gone, "is still served")
		}
	}
	// without SFTP in the backend the tool is unavailable, and local shells are refused
	plain := New(&fake{}, nil)
	a := Arguments{Target: "remote", Path: "/x", Direction: "download", LocalName: "x"}
	wantCode(t, invoke(plain, "o", "file_transfer", a), "unavailable")
	a.Target = "local"
	wantCode(t, invoke(plain, "o", "file_transfer", a), "unavailable")
}

// The emergency stop ends a transfer that is running, and one that is about to start.
func TestHaltEndsARunningTransfer(t *testing.T) {
	for _, dir := range []string{"download", "upload"} {
		g, root, down := fileGateway(t)
		remote, local := filepath.Join(root, "f"), filepath.Join(down, "f")
		from, to := remote, local
		if dir == "upload" {
			from, to = local, remote
		}
		os.MkdirAll(down, 0o755)
		if e := os.WriteFile(from, make([]byte, 1<<20), 0o644); e != nil {
			t.Fatal(e)
		}
		g.SetAutoApprove(UntilExit)
		g.backend.(*sftpFake).before = func() {
			g.mu.Lock()
			running := len(g.running) > 0
			g.mu.Unlock()
			if running { // the transfer itself, not the look at its path before
				g.Halt(true)
			}
		}
		if r := invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: remote, Direction: dir, LocalName: "f"}); r.OK {
			t.Fatal(dir, "went on after the stop", r.Data)
		}
		if !g.Halted() {
			t.Fatal(dir, "was never registered as running")
		}
		if _, e := os.Stat(to); e == nil {
			t.Fatal(dir, "left a file")
		}
	}
	g, _, _ := fileGateway(t)
	g.Halt(true)
	if _, ok := g.start(func() {}); ok || len(g.running) != 0 {
		t.Fatal("a run started after the stop")
	}
	wantCode(t, g.open(context.Background(), "h"), "forbidden")
}

func remoteSHA(t *testing.T, p string) string {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestFileTransferUpload(t *testing.T) {
	g, root, down := fileGateway(t)
	os.MkdirAll(filepath.Join(down, "up"), 0o755)
	body := strings.Repeat("新内容 line\n", 30000)
	os.WriteFile(filepath.Join(down, "up", "app.log"), []byte(body), 0o600)
	sum := sha256.Sum256([]byte(body))
	want := hex.EncodeToString(sum[:])
	remote := filepath.Join(root, "app.log")
	os.WriteFile(remote, []byte("old\n"), 0o640)

	// an existing remote file is kept without overwrite
	a := Arguments{Target: "remote", Path: remote, Direction: "upload", LocalName: "up/app.log"}
	id := pendingID(t, invoke(g, "o", "file_transfer", a))
	g.Respond(id, true)
	wantCode(t, invoke(g, "o", "file_transfer", a), "invalid_argument")
	if got, _ := os.ReadFile(remote); string(got) != "old\n" {
		t.Fatal("replaced without overwrite")
	}
	// with overwrite: approved and replaced in place, keeping the old permissions
	a.Overwrite = true
	id = pendingID(t, invoke(g, "o", "file_transfer", a))
	g.Respond(id, true)
	d := data(t, invoke(g, "o", "file_transfer", a))
	st, _ := os.Stat(remote)
	if d["sha256"] != want || remoteSHA(t, remote) != want || d["bytes"] != int64(len(body)) || d["overwritten"] != true || st.Mode().Perm() != 0o640 {
		t.Fatal(d, st.Mode())
	}
	// through a link the target is written and the link stays a link
	g.SetAutoApprove(UntilExit)
	link := filepath.Join(root, "link.log")
	os.Symlink(remote, link)
	data(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: link, Direction: "upload", LocalName: "up/app.log", Overwrite: true}))
	if v, _ := os.Lstat(link); v.Mode()&os.ModeSymlink == 0 {
		t.Fatal("link replaced")
	}
	// a new remote file takes the local permissions
	fresh := filepath.Join(root, "fresh.log")
	d = data(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: fresh, Direction: "upload", LocalName: "up/app.log"}))
	if d["overwritten"] != false || d["sha256"] != want || remoteSHA(t, fresh) != want {
		t.Fatal(d)
	}
	if st, _ := os.Stat(fresh); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(root, "*.part")); len(left) != 0 {
		t.Fatal("temporary files left", left)
	}
	// the size cap
	g.SetMaxDownload(10)
	wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: filepath.Join(root, "big"), Direction: "upload", LocalName: "up/app.log"}), "invalid_argument")
}

func TestFileTransferUploadRefusesLocalEscapes(t *testing.T) {
	g, root, down := fileGateway(t)
	g.SetAutoApprove(UntilExit)
	dest := filepath.Join(root, "dest")
	for _, name := range []string{"/etc/passwd", "../x", "a/../../x", ".."} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: dest, Direction: "upload", LocalName: name}), "invalid_argument")
	}
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0o644)
	os.MkdirAll(down, 0o755)
	os.Symlink(outside, filepath.Join(down, "out"))
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(down, "file-link"))
	os.Mkdir(filepath.Join(down, "dir"), 0o755)
	for _, name := range []string{"out/secret", "file-link", "dir"} {
		wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: dest, Direction: "upload", LocalName: name}), "forbidden")
	}
	wantCode(t, invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: dest, Direction: "upload", LocalName: "missing"}), "not_found")
	if _, e := os.Lstat(dest); e == nil {
		t.Fatal("uploaded from outside the download directory")
	}
}

func TestFileTransferUploadTiers(t *testing.T) {
	g, root, down := fileGateway(t)
	os.MkdirAll(down, 0o755)
	os.WriteFile(filepath.Join(down, "f"), []byte("x"), 0o644)
	g.SetAutoApprove(UntilExit)
	up := func(p string, sensitive bool) Result {
		return invoke(g, "o", "file_transfer", Arguments{Target: "remote", Path: p, Direction: "upload", LocalName: "f", Overwrite: true, AllowSensitive: sensitive})
	}
	// system directories and SSH/sudo access files: manual even under auto-approve, nothing written yet
	os.Mkdir(filepath.Join(root, ".ssh"), 0o700)
	keys := filepath.Join(root, ".ssh", "authorized_keys")
	sys := filepath.Join(root, "sys")
	os.Symlink("/etc/nextshell-agent-upload-test", sys) // a link into /etc is judged by where it leads
	for _, p := range []string{"/etc/nextshell-agent-upload-test", "/usr/local/nextshell-agent-upload-test", keys, sys} {
		r := up(p, false)
		pendingID(t, r)
		if d := r.Data.(map[string]any); d["tier"] != "risky" {
			t.Fatal(p, d)
		}
	}
	if _, e := os.Lstat(keys); e == nil {
		t.Fatal("written before approval")
	}
	wantCode(t, up("/etc/passwd", false), "forbidden")
	// an ordinary path is auto-approved
	if d := data(t, up(filepath.Join(root, "plain"), false)); d["bytes"] != int64(1) {
		t.Fatal(d)
	}
	// credential paths need consent, then a manual approval
	env := filepath.Join(root, ".env")
	wantCode(t, up(env, false), "consent_required")
	if d := data(t, up(env, true)); d["status"] != "pending" || d["tier"] != "sensitive" {
		t.Fatal(d)
	}
	// halted refuses
	g.Halt(true)
	wantCode(t, up(filepath.Join(root, "plain2"), false), "forbidden")
}
