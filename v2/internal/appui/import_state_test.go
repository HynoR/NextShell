package appui

import "testing"

// importP records the previews and imports the import dialog asks for; their answers are events the
// test sends, in the order it chooses.
type importP struct {
	shellP
	previews, commits []string
}

func (p *importP) PreviewImport(path, _, _ string) { p.previews = append(p.previews, path) }
func (p *importP) CommitImport(token, _, _ string) { p.commits = append(p.commits, token) }

func newImportApp() (*App, *importP, *dataState) {
	p := &importP{shellP: shellP{exited: map[string]bool{}}}
	a := New(p)
	return a, p, &a.hosts.records.data
}

// Only the last preview sent is shown: one sent before, cancelled, and answered after a file dropped
// on the manager started another, must not show as the dropped file's preview (its import button would
// import the old folder), nor end the newer one's 正在读取….
func TestImportShowsOnlyTheLastPreviewSent(t *testing.T) {
	for _, fail := range []bool{false, true} {
		a, p, d := newImportApp()
		a.openImport("")
		d.format, d.path = "finalshell", "/A"
		d.send(false)
		a.P.PreviewImport(d.path, "", d.format)
		d.importOpen = false // 取消
		a.openImport("/B.json")
		if len(p.previews) != 2 || d.pending != 2 {
			t.Fatal(p.previews, d.pending)
		}
		if fail {
			p.events = []Event{{ForImport: true, Message: "no importable connections"}}
		} else {
			p.events = []Event{{Import: &ImportPreview{Token: "A", Count: 7}}}
		}
		a.poll()
		if d.preview != nil || d.err != "" || d.pending != 1 || len(shellToasts(a)) != 0 {
			t.Fatalf("fail=%v: the old preview's answer was taken: %+v %q %d %v", fail, d.preview, d.err, d.pending, shellToasts(a))
		}
		p.events = []Event{{Import: &ImportPreview{Token: "B", Count: 1}}}
		a.poll()
		if d.preview == nil || d.preview.Token != "B" || d.pending != 0 {
			t.Fatal("the last preview's answer not shown", d.preview, d.pending)
		}
	}
}

// The host manager window closed with the import dialog open: a failure arriving later is a toast, as
// there is no dialog left to say it.
func TestImportFailureAfterTheManagerClosedIsToasted(t *testing.T) {
	a, p, d := newImportApp()
	a.openImport("/B.json")
	if !a.ManagerMayClose() || d.importOpen {
		t.Fatal("the manager closed with the import dialog still open")
	}
	p.events = []Event{{ForImport: true, Message: "no importable connections"}}
	a.poll()
	if len(shellToasts(a)) != 1 || d.pending != 0 {
		t.Fatal("the failure was not toasted", shellToasts(a), d.pending)
	}
}

// An import refused because its preview expired drops the preview: its button would only fail again.
// Another failure keeps it, for a retry.
func TestExpiredImportDropsItsPreview(t *testing.T) {
	for _, c := range []struct {
		msg  string
		keep bool
	}{{"import preview is stale; preview again", false}, {"import preview expired", false}, {"disk I/O error", true}} {
		a, p, d := newImportApp()
		a.openImport("/B.json")
		p.events = []Event{{Import: &ImportPreview{Token: "B", Count: 2}}}
		a.poll()
		d.send(true)
		a.P.CommitImport(d.preview.Token, "", "skip")
		p.events = []Event{{ForImport: true, Message: c.msg}}
		a.poll()
		if (d.preview != nil) != c.keep || d.err == "" || d.pending != 0 {
			t.Fatalf("%q: preview %v, err %q, pending %d", c.msg, d.preview, d.err, d.pending)
		}
	}
}
