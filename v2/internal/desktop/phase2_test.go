package desktop

import (
	"encoding/json"
	"fmt"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/exchange"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/testutil"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func phase2SSH(t *testing.T, p *Platform) (string, string) {
	t.Helper()
	root := t.TempDir()
	server, e := testutil.New(root)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	p.Connect(server.Options().Connection)
	s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
	t.Cleanup(func() { p.CloseSession(s.ID) })
	return s.ID, root
}
func waitQueue(t *testing.T, p *Platform, id string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		for _, j := range p.Transfers() {
			if j.ID == id {
				if j.State == "failed" || j.State == "cancelled" {
					t.Fatal(j)
				}
				if j.State == "done" {
					return
				}
			}
		}
		select {
		case <-deadline:
			t.Fatal("queue timeout")
		case <-tick.C:
		}
	}
}

// A server that is not Linux fails every probe: the platform reports it as a quiet result for the panels to
// count, never as a toast every 2 s. The test server runs the probe on this machine, so it needs a non-Linux one.
func TestMonitorFailureIsAResultNotAToast(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	if runtime.GOOS == "linux" {
		t.Skip("this machine passes the probe's Linux guard")
	}
	p := desktopFixture(t)
	session, _ := phase2SSH(t, p)
	p.RefreshMonitor(session)
	// awaitEvent fails the test on a message event.
	e := awaitEvent(t, p, func(e appui.Event) bool { return e.Monitor != nil })
	if e.Monitor.Session != session || e.Monitor.Err == nil || e.Message != "" || e.Monitor.Snapshot.MemoryTotal != 0 {
		t.Fatalf("%+v", e)
	}
}
func TestPhase2PlatformRealSSHWorkflow(t *testing.T) {
	testutil.RequireLinuxRemote(t)
	p := desktopFixture(t)
	session, root := phase2SSH(t, p)
	os.WriteFile(filepath.Join(root, "text"), []byte("initial"), 0600)
	p.ListFiles(session, root, 1)
	ev := awaitEvent(t, p, func(e appui.Event) bool { return e.Files != nil })
	if len(ev.Files.Entries) != 1 || ev.Files.Path != root {
		t.Fatal(ev.Files)
	}
	p.OpenRemote(session, filepath.Join(root, "text"))
	doc := awaitEvent(t, p, func(e appui.Event) bool { return e.Editor != nil }).Editor.Document
	p.SaveRemote(session, doc, "edited through Platform")
	doc = awaitEvent(t, p, func(e appui.Event) bool { return e.Editor != nil }).Editor.Document
	if doc.Text != "edited through Platform" {
		t.Fatal(doc)
	}
	local := filepath.Join(t.TempDir(), "upload")
	os.WriteFile(local, []byte("queue upload"), 0600)
	job, e := p.QueueTransfer(appui.TransferRequest{Session: session, Kind: "upload", Local: local, Remote: filepath.Join(root, "upload")})
	if e != nil {
		t.Fatal(e)
	}
	waitQueue(t, p, job)
	target, targetRoot := phase2SSH(t, p)
	job, e = p.QueueTransfer(appui.TransferRequest{Session: session, TargetSession: target, Kind: "cross", Remote: filepath.Join(root, "upload"), Destination: filepath.Join(targetRoot, "cross")})
	if e != nil {
		t.Fatal(e)
	}
	waitQueue(t, p, job)
	got, _ := os.ReadFile(filepath.Join(targetRoot, "cross"))
	if string(got) != "queue upload" {
		t.Fatal(string(got))
	}
	// A download to "~/Downloads/…" lands in the home directory's folder, made when it is missing.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	job, e = p.QueueTransfer(appui.TransferRequest{Session: session, Kind: "download", Remote: filepath.Join(root, "upload"), Local: "~/Downloads/new/upload"})
	if e != nil {
		t.Fatal(e)
	}
	waitQueue(t, p, job)
	if got, _ := os.ReadFile(filepath.Join(home, "Downloads", "new", "upload")); string(got) != "queue upload" {
		t.Fatal(string(got))
	}
	// Light probe by default; the detail flag switches to the full one, and turning it on refreshes at once.
	p.RefreshMonitor(session)
	snapshot := awaitEvent(t, p, func(e appui.Event) bool { return e.Monitor != nil }).Monitor.Snapshot
	if snapshot.MemoryTotal == 0 || snapshot.Detail || snapshot.Processes != nil {
		t.Fatal("default monitor sample is not light:", snapshot)
	}
	p.WatchMonitorDetail(session, true)
	snapshot = awaitEvent(t, p, func(e appui.Event) bool { return e.Monitor != nil && e.Monitor.Snapshot.Detail }).Monitor.Snapshot
	if snapshot.MemoryTotal == 0 || len(snapshot.Processes) == 0 {
		t.Fatal(snapshot)
	}
	p.WatchMonitorDetail(session, false)
	p.WatchMonitor(session, true) // the 2 s ticker reads the flag per tick, so the next sample is light again
	awaitEvent(t, p, func(e appui.Event) bool { return e.Monitor != nil && !e.Monitor.Snapshot.Detail })
	p.WatchMonitor(session, false)
	command := model.Command{ID: p.NewID(), Name: "inspect", Group: "ops", Text: "printf hello-command"}
	if e = p.SaveCommand(command); e != nil {
		t.Fatal(e)
	}
	if e = p.ExecuteCommand(target, command.Text); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(time.Second)
	for !strings.Contains(p.ScreenText(target), "hello-command") {
		if time.Now().After(deadline) {
			t.Fatal("command not delivered")
		}
		time.Sleep(time.Millisecond)
	}
	snap, _ := p.Snapshot()
	if len(snap.Commands) != 1 {
		t.Fatal(snap.Commands)
	}
	if e = p.Delete("command", command.ID); e != nil {
		t.Fatal(e)
	}
	p.CloseSession(session)
	if _, e = p.QueueTransfer(appui.TransferRequest{Session: session, Kind: "upload"}); e == nil {
		t.Fatal("accepted closed SSH session")
	}
}
func TestPhase2PlatformImportPreviewExportAndFolderSpecs(t *testing.T) {
	p := desktopFixture(t)
	password := "interop-password"
	secret := "中文 confidential"
	entry := exchange.Entry{Name: "test", Host: "host.example", Port: 22, Username: "user", AuthType: "password", Password: &secret, GroupPath: "/server/prod/empty", Encoding: "utf-8"}
	raw, e := exchange.Encode([]exchange.Entry{entry}, &password, time.Unix(0, 0))
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(t.TempDir(), "import.json")
	os.WriteFile(file, append([]byte(" \xef\xbb\xbf"), raw...), 0600)
	preview := func() *appui.ImportPreview {
		p.PreviewImport(file, password, "nextshell")
		ev := awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil })
		return ev.Import
	}
	pv := preview()
	snap, _ := p.Snapshot()
	if len(snap.Connections) != 0 || pv.Count != 1 {
		t.Fatal("preview mutated storage", snap, pv)
	}
	p.CommitImport(pv.Token, "", "skip")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") })
	snap, _ = p.Snapshot()
	if len(snap.Connections) != 1 || len(snap.Folders) != 2 || snap.Connections[0].Secret != "" {
		t.Fatal("import hierarchy/redaction", snap)
	}
	stored, e := p.store.Connection(snap.Connections[0].ID)
	if e != nil || stored.Secret != secret {
		t.Fatal(stored, e)
	}
	pv = preview()
	p.CommitImport(pv.Token, "", "skip")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") })
	snap, _ = p.Snapshot()
	if len(snap.Connections) != 1 || len(snap.Folders) != 2 {
		t.Fatal("reimport skip/reuse failed")
	}
	pv = preview()
	p.CommitImport(pv.Token, "", "rename-copy")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") })
	snap, _ = p.Snapshot()
	if len(snap.Connections) != 2 || len(snap.Folders) != 2 {
		t.Fatal("duplicate/reuse failed")
	}
	export := filepath.Join(t.TempDir(), "export.json")
	p.ExportConnections(export, &password, []string{snap.Connections[0].ID})
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导出 ") })
	encoded, _ := os.ReadFile(export)
	decoded, e := exchange.Decode(encoded, &password)
	if e != nil || len(decoded.Connections) != 1 || *decoded.Connections[0].Password != secret || decoded.Connections[0].GroupPath != "/server/prod/empty" {
		t.Fatal(decoded, e)
	}
	// Windows has no POSIX modes (Perm() reports 0666 whatever was asked for): there the export is as private
	// as the directory's ACL.
	if info, _ := os.Stat(export); runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("unsafe export mode")
	}
	p.ExportConnections(export, nil, nil)
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message == "已导出 2 个主机" })
	after, _ := os.ReadFile(export)
	if decoded, e = exchange.Decode(after, nil); e != nil || len(decoded.Connections) != 2 {
		t.Fatal("the file chosen in the save panel was not replaced", decoded, e)
	}
	if info, _ := os.Stat(export); runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("unsafe export mode after a replace")
	}
	// One that cannot be written leaves nothing behind.
	taken := filepath.Join(t.TempDir(), "taken")
	os.MkdirAll(filepath.Join(taken, "sub"), 0700)
	p.ExportConnections(taken, nil, nil)
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message != "" })
	if left, _ := os.ReadDir(filepath.Dir(taken)); len(left) != 1 {
		t.Fatal("a failed export left files", left)
	}
}
func TestPhase2InvalidCallsAndShutdown(t *testing.T) {
	p := desktopFixture(t)
	if p.ExecuteCommand("missing", "pwd") == nil {
		t.Fatal("missing command target accepted")
	}
	if p.SaveCommand(model.Command{}) == nil {
		t.Fatal("invalid saved command accepted")
	}
	p.PreviewImport("unused", "", "unknown")
	// Tagged for the import dialog, which says it in the host manager's window; a toast would show behind it.
	if e := awaitEvent(t, p, func(e appui.Event) bool { return strings.Contains(e.Message, "unsupported import format") }); !e.ForImport {
		t.Fatal("an import failure not tagged ForImport", e)
	}
	p.CommitImport("no-such-token", "", "skip")
	if e := awaitEvent(t, p, func(e appui.Event) bool { return strings.Contains(e.Message, "import preview expired") }); !e.ForImport {
		t.Fatal("an import failure not tagged ForImport", e)
	}
	p.SignalProcess("missing", 1, "KILL")
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message != "" })

	p.Shutdown()
	p.Shutdown()
}

func TestPhase2FinalShellDirectoryPreviewAndImport(t *testing.T) {
	p := desktopFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "region", "hk")
	os.MkdirAll(dir, 0700)
	raw, e := os.ReadFile("../exchange/testdata/v1-vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	var vectors struct {
		Finals []struct{ Encoded, Plaintext string }
	}
	json.Unmarshal(raw, &vectors)
	for i, v := range vectors.Finals {
		row := map[string]any{"name": fmt.Sprint("legacy-", i), "host": fmt.Sprint("host-", i), "user_name": "admin", "authentication_type": 2, "password": v.Encoded}
		if i == 1 {
			row["secret_key_id"] = "must-rebind"
		}
		encoded, _ := json.Marshal(row)
		os.WriteFile(filepath.Join(dir, fmt.Sprint(i, ".json")), encoded, 0600)
	}
	os.WriteFile(filepath.Join(base, "broken.json"), []byte("invalid"), 0600)
	os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"theme":"dark"}`), 0600) // FinalShell's own settings: passed over
	os.Symlink(filepath.Join(dir, "0.json"), filepath.Join(base, "skip.json"))
	p.PreviewImport(base, "", "finalshell")
	pv := awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil }).Import
	if pv.Count != 2 || pv.KeysNeedRebind != 1 || len(pv.Warnings) != 2 {
		t.Fatal(pv)
	}
	p.CommitImport(pv.Token, "", "rename-copy")
	done := awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") })
	snap, _ := p.Snapshot()
	if len(snap.Folders) != 2 || len(snap.Connections) != 2 {
		t.Fatal(snap)
	}
	// The host that needs a key is handed back, for the batch dialog to open on.
	if len(done.NeedLogin) != 1 {
		t.Fatal(done.NeedLogin)
	}
	if c, _ := p.store.Connection(done.NeedLogin[0]); c.Name != "legacy-1" {
		t.Fatal(c.Name)
	}
	for _, meta := range snap.Connections {
		c, e := p.store.Connection(meta.ID)
		if e != nil || c.Secret != vectors.Finals[0].Plaintext {
			t.Fatal("FinalShell decrypted password not restored", e)
		}
		if c.Name == "legacy-1" && (!c.NeedsKeyRebind || c.Auth != "key") {
			t.Fatal(c)
		}
	}
}

// WatchMonitorDetail is per-session state read by the next sample; no SSH needed to see it set, refresh and clear.
func TestWatchMonitorDetailFlag(t *testing.T) {
	p := desktopFixture(t)
	detail := func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.monitorDetail["s"] }
	p.WatchMonitorDetail("s", true)
	if !detail() {
		t.Fatal("flag not set")
	}
	if ev := awaitEventOrMessage(t, p); ev.Message == "" { // turning it on refreshes at once; "s" has no SSH session to refresh
		t.Fatal("no immediate refresh:", ev)
	}
	p.WatchMonitorDetail("s", false)
	if detail() {
		t.Fatal("flag not cleared")
	}
	p.WatchMonitorDetail("s", true)
	p.CloseSession("s")
	if detail() {
		t.Fatal("closing the session leaves its flag behind")
	}
}

// Import failures the UI words itself: a missing or unreadable source in words of the platform's own
// (the system's are in its language, Chinese on a Chinese Windows), and a folder whose files all failed
// says why instead of only that nothing was found.
func TestImportFailuresSayWhy(t *testing.T) {
	p := desktopFixture(t)
	p.PreviewImport(filepath.Join(t.TempDir(), "missing"), "", "finalshell")
	if e := awaitEvent(t, p, func(e appui.Event) bool { return e.ForImport }); !strings.HasPrefix(e.Message, "import source not found: ") {
		t.Fatal(e.Message)
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "conn"), 0700)
	os.WriteFile(filepath.Join(dir, "conn", "a_connect_config.json"), []byte("{broken"), 0600)
	p.PreviewImport(dir, "", "finalshell")
	if e := awaitEvent(t, p, func(e appui.Event) bool { return e.ForImport }); !strings.HasPrefix(e.Message, "no importable connections (1 files unreadable, first: a_connect_config.json: ") {
		t.Fatal(e.Message)
	}
}

// Previews never imported do not pile up until previewing stops working: past 20, the oldest goes and
// the newest still imports.
func TestOldImportPreviewsAreEvicted(t *testing.T) {
	p := desktopFixture(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "conn"), 0700)
	os.WriteFile(filepath.Join(dir, "conn", "a_connect_config.json"), []byte(`{"name":"web","host":"10.0.0.1","port":22,"user_name":"root","authentication_type":1}`), 0600)
	var tokens []string
	for range 22 {
		p.PreviewImport(dir, "", "finalshell")
		tokens = append(tokens, awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil || e.ForImport }).Import.Token)
	}
	p.CommitImport(tokens[0], "", "skip")
	if e := awaitEvent(t, p, func(e appui.Event) bool { return e.Message != "" }); !strings.Contains(e.Message, "import preview expired") {
		t.Fatal("the oldest preview was kept", e.Message)
	}
	p.CommitImport(tokens[21], "", "skip")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 1 个主机") })
}

// An SSH config is previewed and imported like the other sources, through a link as dotfile managers
// make: the host of a key not here is marked as missing it, and is bound once a key of the file's name is.
func TestImportSSHConfig(t *testing.T) {
	p := desktopFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	os.MkdirAll(filepath.Join(home, ".ssh"), 0700)
	real := filepath.Join(home, "dotfiles")
	os.WriteFile(real, []byte("Host *\n User root\nHost web\n HostName 10.0.0.1\n IdentityFile ~/.ssh/id_work\nHost db\n HostName 10.0.0.2\n Port 2222\n"), 0600)
	if e := os.Symlink(real, filepath.Join(home, ".ssh", "config")); e != nil {
		t.Skip(e)
	}
	preview := func() *appui.ImportPreview {
		p.PreviewImport("~/.ssh/config", "", "sshconfig")
		e := awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil || e.ForImport })
		if e.Import == nil {
			t.Fatal(e.Message)
		}
		return e.Import
	}
	pv := preview()
	if pv.Count != 2 || pv.KeysNeedRebind != 1 || pv.PasswordsUnavailable != 1 || len(pv.Targets) != 0 || len(pv.Warnings) != 2 {
		t.Fatalf("%+v", pv)
	}
	p.CommitImport(pv.Token, "", "skip")
	if done := awaitEvent(t, p, func(e appui.Event) bool { return e.Message != "" }); len(done.NeedLogin) != 2 {
		t.Fatal(done.Message, done.NeedLogin)
	}
	snap, _ := p.Snapshot()
	for _, c := range snap.Connections {
		if key := c.Name == "web"; c.User != "root" || c.NeedsKeyRebind != key || key && c.SourceKeyRef.Name != "id_work" || !key && c.Address() != "10.0.0.2:2222" {
			t.Fatalf("%+v", c)
		}
	}
	if pv = preview(); len(pv.Targets) != 2 {
		t.Fatal("the hosts imported are not found again", pv.Targets)
	}
	if _, e := p.GenerateKey("id_work", "ed25519", model.LocalScope); e != nil {
		t.Fatal(e)
	}
	awaitEvent(t, p, func(e appui.Event) bool { return e.Message == "已为 1 个主机绑定密钥" })
	if pv = preview(); pv.KeysNeedRebind != 0 {
		t.Fatal("the key of the file's name was not found")
	}

	os.WriteFile(real, []byte("Host *\n User root\n"), 0600)
	p.PreviewImport("~/.ssh/config", "", "sshconfig")
	awaitEvent(t, p, func(e appui.Event) bool {
		return e.ForImport && strings.HasPrefix(e.Message, "no importable connections (")
	})
}
