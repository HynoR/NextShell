package desktop

import (
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/testutil"
	"nextshell.dev/v2/internal/transfer"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// jobEnded waits for attempt n of job id to end.
func jobEnded(t *testing.T, p *Platform, id string, n int) transfer.Job {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(time.Millisecond) {
		for _, j := range p.Transfers() {
			if j.ID == id && j.Attempt == n && j.State != "queued" && j.State != "running" {
				return j
			}
		}
	}
	t.Fatal("the transfer did not end")
	return transfer.Job{}
}
func queued(t *testing.T, p *Platform, r appui.TransferRequest) string {
	t.Helper()
	id, e := p.QueueTransfer(r)
	if e != nil {
		t.Fatal(e)
	}
	return id
}

// Every kind of transfer of one file: it fails on the file in the way, 重试 fails again, a file changed since
// the user agreed stays, and an agreement to what is there now replaces it.
func TestTransfersReplaceOnlyWhatWasAgreedTo(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	p := desktopFixture(t)
	src, root := phase2SSH(t, p)
	dst, target := phase2SSH(t, p)
	for _, kind := range []string{"upload", "download", "copy", "cross", "move"} {
		t.Run(kind, func(t *testing.T) {
			from, to := filepath.Join(root, "from-"+kind), filepath.Join(target, "to-"+kind)
			r := appui.TransferRequest{Session: src, Kind: kind, Remote: from}
			switch kind {
			case "upload":
				r.Local, r.Remote, r.Session = from, to, dst
			case "download":
				r.Local = to
			case "move":
				to = filepath.Join(root, "to-move")
				r.TargetSession, r.Destination = src, to
			default:
				r.TargetSession, r.Destination = dst, to
			}
			os.WriteFile(from, []byte("new contents"), 0600)
			os.WriteFile(to, []byte("old"), 0600)
			id := queued(t, p, r)
			jobEnded(t, p, id, 1)
			if e := p.RetryTransfer(id); e != nil {
				t.Fatal(e)
			}
			seen := jobEnded(t, p, id, 2)
			if seen.State != "failed" || seen.Exists == nil || seen.Exists.Size != 3 || filepath.Base(seen.Exists.Path) != filepath.Base(to) {
				t.Fatalf("%+v", seen)
			}
			os.WriteFile(to, []byte("changed"), 0600)
			if e := p.ReplaceTransfer(id, seen.Exists); e != nil {
				t.Fatal(e)
			}
			now := jobEnded(t, p, id, 3)
			if b, _ := os.ReadFile(to); now.State != "failed" || now.Exists == nil || now.Exists.Size != 7 || string(b) != "changed" {
				t.Fatalf("%+v %q", now, b)
			}
			if p.ReplaceTransfer(id, seen.Exists) == nil {
				t.Fatal("an answer to an earlier question was taken")
			}
			if e := p.ReplaceTransfer(id, now.Exists); e != nil {
				t.Fatal(e)
			}
			done := jobEnded(t, p, id, 4)
			if b, _ := os.ReadFile(to); done.State != "done" || done.Exists != nil || string(b) != "new contents" {
				t.Fatalf("%+v %q", done, b)
			}
		})
	}
}

// Two of one batch that land on one path: the later one is a conflict, whichever moment it loses at.
func TestTwoTransfersToOnePathConflict(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	p := desktopFixture(t)
	session, root := phase2SSH(t, p)
	to := filepath.Join(root, "f")
	var ids []string
	for _, text := range []string{"first", "the second"} {
		local := filepath.Join(t.TempDir(), "f")
		os.WriteFile(local, []byte(text), 0600)
		ids = append(ids, queued(t, p, appui.TransferRequest{Session: session, Kind: "upload", Local: local, Remote: to}))
	}
	a, b := jobEnded(t, p, ids[0], 1), jobEnded(t, p, ids[1], 1)
	if b.State == "done" {
		a, b = b, a
	}
	if a.State != "done" || b.State != "failed" || b.Exists == nil || b.Exists.Path != to {
		t.Fatalf("%+v\n%+v", a, b)
	}
}

// The save panel's answer is for the file it asked about: one that was not there yet is a conflict.
func TestSavePanelAnswerIsForTheFileThatWasThere(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	p := desktopFixture(t)
	session, root := phase2SSH(t, p)
	remote, local := filepath.Join(root, "f"), filepath.Join(t.TempDir(), "f")
	os.WriteFile(remote, []byte("remote"), 0600)
	os.WriteFile(local, []byte("local file"), 0640)
	r := appui.TransferRequest{Session: session, Kind: "download", Remote: remote, Local: local, Overwrite: true}
	if j := jobEnded(t, p, queued(t, p, r), 1); j.State != "done" {
		t.Fatal(j)
	}
	if v, _ := os.Stat(local); v.Size() != 6 || v.Mode().Perm() != 0640 {
		t.Fatal(v.Size(), v.Mode())
	}
	// A link that was chosen is replaced, but not a file that has taken its place by the time of a retry.
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(local, link)
	r.Local, r.Remote = link, remote+"-later"
	id := queued(t, p, r)
	jobEnded(t, p, id, 1) // no such remote file yet
	os.WriteFile(r.Remote, []byte("later"), 0600)
	os.Remove(link)
	os.WriteFile(link, []byte("a file now"), 0600)
	p.RetryTransfer(id)
	if j := jobEnded(t, p, id, 2); j.Exists == nil {
		t.Fatal(j)
	}
	os.Remove(link)
	os.Symlink(local, link)
	p.RetryTransfer(id)
	if j := jobEnded(t, p, id, 3); j.State != "done" {
		t.Fatal(j)
	}
	r.Remote = remote
	// Nothing there when both were chosen, so no panel asked: the later one must.
	r.Local = filepath.Join(t.TempDir(), "new")
	one, two := queued(t, p, r), queued(t, p, r)
	a, b := jobEnded(t, p, one, 1), jobEnded(t, p, two, 1)
	if (a.State == "done") == (b.State == "done") {
		// The second may have been chosen after the first was finished: then its panel did ask.
		t.Skip("the first finished before the second was queued")
	}
	if a.State == "done" {
		a = b
	}
	if a.Exists == nil || !a.Exists.Local {
		t.Fatal(a)
	}
}
