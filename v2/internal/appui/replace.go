package appui

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/transfer"
)

// A transfer never replaces a file by itself: it fails, and 「覆盖…」 asks. The user agrees to the files the
// confirmation lists, as they were when their transfers failed; the queue checks that they still are.

// conflicts are the jobs that failed on a file they may replace.
func conflicts(jobs []transfer.Job) []transfer.Job {
	var out []transfer.Job
	for _, j := range jobs {
		if j.State == "failed" && j.Exists != nil {
			out = append(out, j)
		}
	}
	return out
}

// inTheWay is the machine and the full path of the file j failed on.
func (a *App) inTheWay(j transfer.Job) (host, file string) {
	if j.Exists.Local {
		return "本机", j.Exists.Path
	}
	host = "服务器"
	if id := cmp.Or(j.Target, j.Session); a.tabIndex(id) >= 0 {
		host = a.sessionTitle(id)
	} else if _, to, ok := strings.Cut(j.Label, " → "); ok { // its tab is closed: as the list calls it
		if h, _, ok := strings.Cut(to, ":/"); ok {
			host = h
		}
	}
	return host, host + ":" + j.Exists.Path
}

// askReplace confirms replacing the files that jobs failed on, then runs those jobs again.
func (a *App) askReplace(jobs []transfer.Job) {
	const warning = "覆盖后，原文件无法恢复。"
	run := func() {
		skipped := 0
		for _, j := range jobs {
			if a.P.ReplaceTransfer(j.ID, j.Exists) != nil {
				skipped++
			}
		}
		if skipped > 0 {
			a.toast(fmt.Sprintf("%d 个任务已有变化，未覆盖", skipped))
		}
	}
	switch len(jobs) {
	case 0:
		a.toast("没有需要覆盖的文件")
	case 1:
		x := jobs[0].Exists
		host, file := a.inTheWay(jobs[0])
		title := "覆盖 " + host + " 上的「" + path.Base(x.Path) + "」？"
		if x.Local {
			title = "覆盖本机的「" + filepath.Base(x.Path) + "」？"
		}
		a.confirmDanger(title, fmt.Sprintf("%s\n已有文件：%s，修改于 %s\n%s", file, humanSize(x.Size), shortTime(x.ModTime), warning), "覆盖", run)
	default:
		var lines []string
		for _, j := range jobs[:min(len(jobs), 8)] {
			_, file := a.inTheWay(j)
			lines = append(lines, file)
		}
		if len(jobs) > 8 {
			lines = append(lines, fmt.Sprintf("等 %d 个", len(jobs)))
		}
		what := fmt.Sprintf("覆盖 %d 个文件", len(jobs))
		a.confirmDanger(what+"？", strings.Join(append(lines, warning), "\n"), what, run)
	}
}

// conflictSlot is the toast that tells of job id's conflict: one for all that were queued together.
func (a *App) conflictSlot(id string) string { return cmp.Or(a.files.batch[id], "transfer-"+id) }

// conflictToasts tells of the jobs just failed on a file in the way. Those of a batch may fail in different
// frames: its toast counts all that still wait for an answer.
func (a *App) conflictToasts(failed, jobs []transfer.Job) (out []ui.Toast) {
	told := map[string]bool{}
	for _, j := range failed {
		slot := a.conflictSlot(j.ID)
		if told[slot] {
			continue
		}
		told[slot] = true
		waiting := func(jobs []transfer.Job) []transfer.Job {
			return slices.DeleteFunc(conflicts(jobs), func(j transfer.Job) bool { return a.conflictSlot(j.ID) != slot })
		}
		title := transferFailure(j)
		if n := len(waiting(jobs)); n > 1 {
			title = fmt.Sprintf("%d 个文件在目标位置已存在", n)
		}
		out = append(out, ui.Toast{ID: slot, Title: title, Type: "error", Timeout: toastTimeout(title, 6*time.Second), Action: "覆盖…", OnAction: func() { a.askReplace(waiting(a.P.Transfers())) }})
	}
	return out
}

// forgetBatches drops what is kept of transfers that are no longer listed.
func (a *App) forgetBatches() {
	maps.DeleteFunc(a.files.batch, func(id, _ string) bool { _, listed := a.transfers.seen[id]; return !listed })
}
