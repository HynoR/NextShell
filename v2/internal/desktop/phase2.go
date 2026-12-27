package desktop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/pkg/sftp"
	"io"
	"io/fs"
	"nextshell.dev/v2/finalshell"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/exchange"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/transfer"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (p *Platform) ssh(id string) (*sshclient.Session, error) {
	p.mu.Lock()
	s := p.sshSessions[id]
	p.mu.Unlock()
	if s == nil {
		return nil, errors.New("请先切换到一个远程 SSH 会话")
	}
	return s, nil
}

// withSFTP gives fn an SFTP channel of its own, so that long work never holds up browsing.
func (p *Platform) withSFTP(ctx context.Context, id string, fn func(*sftpfs.Client) error) error {
	s, e := p.ssh(id)
	if e != nil {
		return e
	}
	c, cleanup, e := s.OpenSFTPContext(ctx)
	if e != nil {
		return e
	}
	defer cleanup()
	fs := &sftpfs.Client{Client: c}
	if e = ctx.Err(); e != nil {
		return e
	}
	return fn(fs)
}

// readSFTP gives fn the session's shared SFTP channel, which saves the round trips of opening one. It is
// for short reads only: fn may run a second time when the channel was lost.
func (p *Platform) readSFTP(ctx context.Context, id string, fn func(*sftpfs.Client) error) error {
	s, e := p.ssh(id)
	if e != nil {
		return e
	}
	return s.ReadSFTP(ctx, func(c *sftp.Client) error { return fn(&sftpfs.Client{Client: c}) })
}
func (p *Platform) operation(fn func(context.Context) error) { p.operationAs(appui.Event{}, fn) }

// operationAs is operation whose failure is reported as failure with its Message set: tagged ForEditor
// or ForImport, the UI shows it where the action was taken.
func (p *Platform) operationAs(failure appui.Event, fn func(context.Context) error) {
	p.launch(func() {
		ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
		defer cancel()
		if e := fn(ctx); e != nil {
			failure.Message = e.Error()
			p.emit(failure)
		}
	})
}
func (p *Platform) ListFiles(session, remote string, seq int) {
	p.launch(func() {
		ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
		defer cancel()
		var files *appui.FileListing
		e := p.readSFTP(ctx, session, func(c *sftpfs.Client) error {
			dir := remote
			if dir == "" {
				dir = "."
			}
			if dir == "~" || strings.HasPrefix(dir, "~/") {
				home, err := c.RealPath(".")
				if err != nil {
					return err
				}
				dir = path.Join(home, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), "/"))
			}
			resolved, e := c.RealPath(dir)
			if e != nil {
				return e
			}
			entries, e := c.List(resolved)
			if e != nil {
				return e
			}
			files = &appui.FileListing{Session: session, Seq: seq, Path: resolved, Entries: entries}
			return nil
		})
		if e != nil { // the pane shows why in place of the list: nothing else would end its spinner
			p.emit(appui.Event{FilesFailed: &appui.FileFailure{Session: session, Seq: seq, Path: remote, Err: e.Error()}})
			return
		}
		p.emit(appui.Event{Files: files})
	})
}
func (p *Platform) FileAction(session, action, from, to string) {
	p.operation(func(ctx context.Context) error {
		return p.withSFTP(ctx, session, func(c *sftpfs.Client) error {
			if e := sftpfs.CheckPath(from); e != nil {
				return e
			}
			var e error
			switch action {
			case "create":
				var f *sftp.File
				f, e = c.OpenFile(from, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
				if e == nil {
					e = f.Close()
				}
			case "mkdir":
				e = c.Mkdir(from)
			case "rename":
				e = c.MoveOver(ctx, from, to, nil)
			case "remove":
				e = c.RemovePath(from)
			case "chmod": // to is the mode in octal, as chmod takes it: 644, 0755, 4755
				m, pe := strconv.ParseUint(to, 8, 32)
				if pe != nil || m > 0o7777 {
					return errors.New("权限值无效")
				}
				e = c.Chmod(from, os.FileMode(m)) // setuid, setgid and sticky go as their POSIX bits
			default:
				return errors.New("unsupported file action")
			}
			if e == nil {
				msg := "文件操作完成"
				if action == "chmod" {
					msg = "权限已修改"
				}
				p.emit(appui.Event{Message: msg})
				p.ListFiles(session, path.Dir(from), 0)
			}
			return e
		})
	})
}

// standsIn is the session that took session id's place by reconnecting, else id itself.
func (p *Platform) standsIn(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now, ok := p.replaced[id]; ok {
		return now
	}
	return id
}
func (p *Platform) QueueTransfer(req appui.TransferRequest) (string, error) {
	local, err := LocalPath(req.Local)
	if err != nil {
		return "", err
	}
	req.Local = local
	if _, e := p.ssh(req.Session); e != nil {
		return "", e
	}
	switch req.Kind {
	case "upload", "download", "upload-packed", "download-packed", "cross", "copy", "move", "remove":
	default:
		return "", errors.New("unsupported transfer kind")
	}
	sameServer := req.Session == req.TargetSession
	if req.Kind == "cross" || req.Kind == "copy" || req.Kind == "move" {
		if _, e := p.ssh(req.TargetSession); e != nil {
			return "", e
		}
		p.mu.Lock()
		src, srcOK := p.credentials[req.Session]
		dst, dstOK := p.credentials[req.TargetSession]
		p.mu.Unlock()
		sameServer = sameServer || (srcOK && dstOK && src.Address() == dst.Address() && src.User == dst.User && src.ProxyID == dst.ProxyID && src.Fingerprint != "" && src.Fingerprint == dst.Fingerprint)
		if req.Kind == "move" && !sameServer {
			return "", errors.New("cut/paste is only available on the same server/account")
		}
	}
	// The save panel asked about the file that is there now, not about one that comes before this ends.
	var saved *sftpfs.Existing
	if req.Kind == "download" && req.Overwrite {
		v, e := os.Lstat(req.Local)
		if e == nil && v.Mode().IsRegular() {
			saved = &sftpfs.Existing{Path: req.Local, Local: true, Size: v.Size(), ModTime: v.ModTime()}
		}
		req.Overwrite = e == nil && v.Mode()&os.ModeSymlink != 0
	}
	job := transfer.Job{Label: p.transferLabel(req), Items: req.Kind == "remove", Session: req.Session, Target: req.TargetSession}
	id, e := p.queue.AddJob(job, func(ctx context.Context, progress func(int64)) error {
		req := req // a retry may run after a reconnect: its sessions are those that stand in for them now
		req.Session, req.TargetSession = p.standsIn(req.Session), p.standsIn(req.TargetSession)
		for _, id := range []string{req.Session, req.TargetSession} {
			if id == "" {
				continue
			}
			if _, e := p.ssh(id); e != nil {
				return errors.New("原会话已关闭，请重新连接后再操作")
			}
		}
		agreed := transfer.Agreed(ctx)
		if req.Kind == "upload-packed" || req.Kind == "download-packed" {
			s, e := p.ssh(req.Session)
			if e != nil {
				return e
			}
			if req.Kind == "upload-packed" {
				return transfer.UploadPacked(ctx, s, req.Local, req.Remote, progress)
			}
			return transfer.DownloadPacked(ctx, s, req.Remote, req.Local, progress)
		}
		return p.withSFTP(ctx, req.Session, func(c *sftpfs.Client) error {
			switch req.Kind {
			case "upload":
				info, e := os.Stat(req.Local)
				if e != nil {
					return e
				}
				if info.IsDir() {
					if e = c.Free(req.Remote); e != nil {
						return e
					}
					// Directories go as one tar stream when the server has tar.
					if s, e := p.ssh(req.Session); e == nil && p.canPack(ctx, req.Session, s) {
						return transfer.UploadPacked(ctx, s, req.Local, req.Remote, progress)
					}
					transfer.SetTotal(ctx, localSize(req.Local))
					return c.UploadTree(ctx, req.Local, req.Remote, progress)
				}
				transfer.SetTotal(ctx, info.Size())
				if req.Overwrite {
					return c.Upload(ctx, req.Local, req.Remote, true, progress)
				}
				return c.UploadOver(ctx, req.Local, req.Remote, agreed, progress)
			case "download":
				// A link the user chose gives what it points to: a folder is packed by its real path (tar
				// would take the link itself), and a link inside a folder is still skipped.
				remote, info, e := c.Resolve(req.Remote)
				if e != nil {
					return e
				}
				if info.IsDir() {
					if s, e := p.ssh(req.Session); e == nil && p.canPack(ctx, req.Session, s) {
						return transfer.DownloadPacked(ctx, s, remote, req.Local, progress)
					}
					return c.DownloadTree(ctx, remote, req.Local, progress)
				}
				if e = os.MkdirAll(filepath.Dir(req.Local), 0o755); e != nil { // a default folder that does not exist yet
					return e
				}
				transfer.SetTotal(ctx, info.Size())
				if v, e := os.Lstat(req.Local); req.Overwrite && e == nil && v.Mode()&os.ModeSymlink != 0 { // a link chosen in the save panel, and still one
					return c.Download(ctx, remote, req.Local, true, progress)
				}
				return c.DownloadOver(ctx, remote, req.Local, cmp.Or(agreed, saved), progress)
			case "move":
				return c.MoveOver(ctx, req.Remote, req.Destination, agreed)
			case "remove":
				transfer.SetTotal(ctx, int64(req.Items))
				return c.RemoveTree(ctx, req.Remote, func(n int) { progress(int64(n)) })
			case "cross", "copy":
				if info, e := c.Lstat(req.Remote); e == nil && info.Mode().IsRegular() {
					transfer.SetTotal(ctx, info.Size())
				}
				return p.withSFTP(ctx, req.TargetSession, func(target *sftpfs.Client) error {
					if req.Kind == "cross" && req.Overwrite {
						info, err := c.Lstat(req.Remote)
						if err != nil {
							return err
						}
						if info.Mode().IsRegular() {
							return sftpfs.Cross(ctx, c, target, req.Remote, req.Destination, true, progress)
						}
					}
					return sftpfs.CopyOver(ctx, c, target, req.Remote, req.Destination, sameServer, agreed, progress)
				})
			}
			return errors.New("invalid transfer")
		})
	})
	return id, e
}

// canPack reports whether the server has tar and a GNU-style `mv -T -n`
// (packed uploads rely on both); a failed probe means recursive SFTP.
func (p *Platform) canPack(ctx context.Context, id string, s *sshclient.Session) bool {
	p.mu.Lock()
	v, ok := p.tar[id]
	p.mu.Unlock()
	if ok {
		return v
	}
	v = s.Run(ctx, packProbe, nil, io.Discard, io.Discard) == nil
	p.mu.Lock()
	p.tar[id] = v
	p.mu.Unlock()
	return v
}
func localSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, e := d.Info(); e == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// hostName is what a transfer's label calls the server of session: the connection's name.
func (p *Platform) hostName(session string) string {
	p.mu.Lock()
	c := p.credentials[session]
	p.mu.Unlock()
	if c.Name != "" {
		return c.Name
	}
	return c.Host
}

// transferLabel is the line of a transfer in the list: what moves, and the servers it touches, written
// "host:/path" (a failed row says which server it was, among a hundred alike). ← names the source.
func (p *Platform) transferLabel(r appui.TransferRequest) string {
	at := func(session, dir string) string {
		if host := p.hostName(session); host != "" {
			return host + ":" + dir
		}
		return dir
	}
	switch r.Kind {
	case "upload", "upload-packed":
		return "上传 " + filepath.Base(r.Local) + " → " + at(r.Session, path.Dir(r.Remote))
	case "download", "download-packed":
		return "下载 " + path.Base(r.Remote) + " ← " + at(r.Session, path.Dir(r.Remote))
	case "remove":
		return "删除 " + at(r.Session, r.Remote)
	case "move":
		return "移动 " + path.Base(r.Remote) + " → " + at(r.TargetSession, path.Dir(r.Destination))
	}
	label := "复制 " + path.Base(r.Remote)
	if r.TargetSession != r.Session { // from one server to another: the source too
		label += " ← " + at(r.Session, path.Dir(r.Remote))
	}
	return label + " → " + at(r.TargetSession, path.Dir(r.Destination))
}

// CountRemoval tells, by a Removal event, what deleting paths takes. A big tree takes a while, so it runs
// beyond the 30 s of a plain operation, until the returned func gives it up.
func (p *Platform) CountRemoval(session string, paths []string) func() {
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Minute)
	p.launch(func() {
		defer cancel()
		count := &appui.RemovalCount{Session: session}
		e := p.withSFTP(ctx, session, func(c *sftpfs.Client) error {
			for _, v := range paths {
				files, dirs, e := c.Tally(ctx, v)
				if e != nil {
					return e
				}
				count.Targets = append(count.Targets, appui.RemovalTally{Path: v, Files: files, Dirs: dirs})
			}
			return nil
		})
		if errors.Is(ctx.Err(), context.Canceled) { // given up: nobody waits for it
			return
		}
		if e != nil {
			count.Err = e.Error()
		}
		p.emit(appui.Event{Removal: count})
	})
	return cancel
}
func (p *Platform) Transfers() []transfer.Job {
	jobs := p.queue.List()
	for i := range jobs {
		jobs[i].Session, jobs[i].Target = p.standsIn(jobs[i].Session), p.standsIn(jobs[i].Target)
	}
	return jobs
}
func (p *Platform) CancelTransfer(id string)      { p.queue.Cancel(id) }
func (p *Platform) RetryTransfer(id string) error { return p.queue.Retry(id) }
func (p *Platform) ReplaceTransfer(id string, seen *sftpfs.Existing) error {
	return p.queue.Replace(id, seen)
}
func (p *Platform) DismissTransfer(id string)           { p.queue.Dismiss(id) }
func (p *Platform) OpenRemote(session, remote string)   { p.openRemote(session, remote, false) }
func (p *Platform) ReloadRemote(session, remote string) { p.openRemote(session, remote, true) }
func (p *Platform) openRemote(session, remote string, forEditor bool) {
	p.operationAs(appui.Event{ForEditor: forEditor, EditorSession: session, EditorPath: remote}, func(ctx context.Context) error {
		var doc remoteedit.Document
		e := p.readSFTP(ctx, session, func(c *sftpfs.Client) (e error) {
			doc, e = remoteedit.Open(c, remote)
			return e
		})
		if e != nil {
			return e
		}
		p.emit(appui.Event{Editor: &appui.EditorResult{Session: session, Document: doc}})
		return nil
	})
}
func (p *Platform) SaveRemote(session string, doc remoteedit.Document, text string) {
	p.operationAs(appui.Event{ForEditor: true, EditorSession: session, EditorPath: doc.Path}, func(ctx context.Context) error {
		return p.withSFTP(ctx, session, func(c *sftpfs.Client) error {
			next, e := remoteedit.Save(ctx, c, doc, text)
			if e != nil {
				return e
			}
			p.emit(appui.Event{Editor: &appui.EditorResult{Session: session, Document: next, Saved: true}, Message: "已保存远程文件", ForEditor: true})
			return nil
		})
	})
}
func (p *Platform) RefreshMonitor(session string) {
	p.mu.Lock()
	if p.monitorBusy[session] || p.closed {
		p.mu.Unlock()
		return
	}
	p.monitorBusy[session] = true
	previous, have := p.monitorPrevious[session]
	detail := p.monitorDetail[session]
	p.mu.Unlock()
	p.launch(func() {
		light := false // this probe was light: if detail was switched on meanwhile, its refresh was refused as busy
		defer func() {
			p.mu.Lock()
			delete(p.monitorBusy, session)
			again := light && p.monitorDetail[session]
			p.mu.Unlock()
			if again {
				p.RefreshMonitor(session)
			}
		}()
		s, e := p.ssh(session)
		if e != nil {
			p.emit(appui.Event{Message: e.Error()})
			return
		}
		var old *monitor.Snapshot
		if have {
			old = &previous
		}
		latency, _ := s.Latency(p.ctx) // unknown (0) when the server does not answer in time
		next, e := monitor.Collect(p.ctx, s, old, detail)
		if e != nil {
			p.emit(appui.Event{Monitor: &appui.MonitorResult{Session: session, Err: e}})
			return
		}
		p.mu.Lock()
		p.monitorPrevious[session] = next
		light = !next.Detail
		p.mu.Unlock()
		p.emit(appui.Event{Monitor: &appui.MonitorResult{Session: session, Snapshot: next, Latency: latency}})
	})
}

// WatchMonitorDetail makes this session's samples use the full probe (processes and connections) while on,
// the light one otherwise. Turning it on refreshes at once; the 2 s ticker of WatchMonitor reads the flag per tick.
func (p *Platform) WatchMonitorDetail(session string, on bool) {
	p.mu.Lock()
	was := p.monitorDetail[session]
	if on {
		p.monitorDetail[session] = true
	} else {
		delete(p.monitorDetail, session)
	}
	p.mu.Unlock()
	if on && !was {
		p.RefreshMonitor(session)
	}
}
func (p *Platform) WatchMonitor(session string, on bool) {
	p.mu.Lock()
	if cancel := p.monitorWatches[session]; cancel != nil {
		cancel()
		delete(p.monitorWatches, session)
	}
	if !on || p.closed {
		p.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.monitorWatches[session] = cancel
	p.mu.Unlock()
	p.launch(func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		p.RefreshMonitor(session)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.RefreshMonitor(session)
			}
		}
	})
}
func (p *Platform) SignalProcess(session string, pid int, signal string) {
	p.operation(func(ctx context.Context) error {
		cmd, e := monitor.SignalCommand(pid, signal)
		if e != nil {
			return e
		}
		s, e := p.ssh(session)
		if e != nil {
			return e
		}
		_, e = s.Output(ctx, cmd, 4096)
		if e == nil {
			p.emit(appui.Event{Message: "已发送进程信号"})
			p.RefreshMonitor(session)
		}
		return e
	})
}
func (p *Platform) SaveCommand(c model.Command) error { return p.store.SaveCommand(c) }

// ExecuteCommand sends text, and a carriage return unless appendCR says no, to one session. Sending to
// several is the caller's loop over the sessions it showed the user.
func (p *Platform) ExecuteCommand(session, text string, appendCR ...bool) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("命令为空")
	}
	suffix := "\r"
	if len(appendCR) > 0 && !appendCR[0] {
		suffix = ""
	}
	return p.Send(session, text+suffix)
}
func readImportFile(file string) ([]byte, error) {
	info, e := os.Lstat(file)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("import source must be a regular file")
	}
	return readLimited(file, 64<<20, "import file exceeds 64 MiB")
}

// walkImportJSON calls visit for each .json file under root. Symlinks are skipped with a warning, and the
// walk stops once ctx ends.
func walkImportJSON(ctx context.Context, root string, warnings *[]string, visit func(name string, d os.DirEntry) error) error {
	return filepath.WalkDir(root, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 { // a Windows junction is irregular
			*warnings = append(*warnings, "skipped symlink "+d.Name())
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
			return nil
		}
		return visit(name, d)
	})
}

// importFailure names a missing or unreadable source in words of its own: the system's are in the
// system's language (Chinese on a Chinese Windows), which the UI cannot tell apart.
func importFailure(e error) error {
	switch {
	case e == nil:
		return nil
	case errors.Is(e, fs.ErrNotExist):
		return fmt.Errorf("import source not found: %w", e)
	case errors.Is(e, fs.ErrPermission):
		return fmt.Errorf("import source permission denied: %w", e)
	}
	return e
}

func (p *Platform) PreviewImport(file, password, format string) {
	p.operationAs(appui.Event{ForImport: true}, func(ctx context.Context) error { return importFailure(p.previewImport(ctx, file, password, format)) })
}
func (p *Platform) previewImport(ctx context.Context, file, password, format string) error {
	if format == "sshconfig" {
		return p.previewSSHConfig(file)
	}
	if format != "nextshell" && format != "finalshell" {
		return errors.New("unsupported import format")
	}
	info, e := os.Lstat(file)
	if e != nil {
		return e
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("import source cannot be a symlink")
	}
	if info.Mode()&os.ModeIrregular != 0 {
		// A Windows directory junction (as D:\finalshell may be) is neither a folder nor a link to Lstat.
		// The user chose it: read what it points at.
		if file, e = filepath.EvalSymlinks(file); e != nil {
			return e
		}
		if info, e = os.Lstat(file); e != nil {
			return e
		}
	}
	var entries []exchange.Entry
	plainCredentials := false
	parse := func(file, override string) error {
		raw, e := readImportFile(file)
		if e != nil {
			return e
		}
		var parsed []exchange.Entry
		if format == "finalshell" {
			parsed, e = exchange.DecodeFinalShell(raw, override)
		} else {
			var f exchange.File
			f, e = exchange.Decode(raw, &password)
			parsed = f.Connections
			if f.PlainCredentials {
				plainCredentials = true
			}
			if override != "" {
				for i := range parsed {
					parsed[i].GroupPath = override
				}
			}
		}
		if e != nil {
			return e
		}
		if len(entries)+len(parsed) > 100000 {
			return errors.New("import exceeds 100000 total connections")
		}
		entries = append(entries, parsed...)
		return nil
	}
	var warnings []string
	if info.IsDir() && format == "finalshell" {
		// All of FinalShell's configuration may be chosen: finalshell.Collect reads its conn folder
		// and passes over its settings files.
		var files []finalshell.File
		total := int64(0)
		e = walkImportJSON(ctx, file, &warnings, func(name string, d os.DirEntry) error {
			if len(files) >= 5000 {
				return errors.New("import directory exceeds 5000 files")
			}
			raw, e := readImportFile(name)
			if e != nil {
				warnings = append(warnings, filepath.Base(name)+": "+e.Error())
				return nil
			}
			if total += int64(len(raw)); total > 64<<20 {
				return errors.New("import directory exceeds 64 MiB")
			}
			rel, _ := filepath.Rel(file, name)
			files = append(files, finalshell.File{Path: filepath.ToSlash(rel), Data: raw})
			return nil
		})
		if e != nil {
			return e
		}
		res := finalshell.Collect(files)
		entries = exchange.FromFinalShell(res.Conns, "/import")
		warnings = append(warnings, res.Warnings...)
	} else if info.IsDir() {
		files := 0
		total := int64(0)
		e = walkImportJSON(ctx, file, &warnings, func(name string, d os.DirEntry) error {
			files++
			if files > 5000 {
				return errors.New("import directory exceeds 5000 files")
			}
			stat, e := d.Info()
			if e != nil {
				return e
			}
			total += stat.Size()
			if total > 64<<20 {
				return errors.New("import directory exceeds 64 MiB")
			}
			rel, _ := filepath.Rel(file, filepath.Dir(name))
			override := "/import"
			if rel != "." {
				override += "/" + filepath.ToSlash(rel)
			}
			if e = parse(name, override); e != nil {
				warnings = append(warnings, filepath.Base(name)+": "+e.Error())
			}
			return nil
		})
		if e != nil {
			return e
		}
	} else if e = parse(file, ""); e != nil {
		return e
	}
	if len(entries) == 0 {
		if len(warnings) > 0 { // why the files found gave nothing
			return fmt.Errorf("no importable connections (%d files unreadable, first: %s)", len(warnings), warnings[0])
		}
		return errors.New("no importable connections")
	}
	if plainCredentials {
		warnings = append(warnings, "此文件含明文密码，确认后会用设备密钥加密保存")
	}
	return p.showImport(entries, warnings)
}

// previewSSHConfig previews an OpenSSH configuration; a link to one is followed, as ssh does.
func (p *Platform) previewSSHConfig(file string) error {
	file, e := LocalPath(file)
	if e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	name := ""
	if u, e := user.Current(); e == nil {
		name = u.Username[strings.LastIndexByte(u.Username, '\\')+1:] // Windows: DOMAIN\user
	}
	entries, warnings, e := exchange.DecodeSSHConfig(file, home, name)
	if e != nil {
		return e
	}
	if len(entries) == 0 {
		return fmt.Errorf("no importable connections (%s)", strings.Join(warnings, "; "))
	}
	return p.showImport(entries, warnings)
}

// showImport keeps entries for CommitImport and shows what importing them would do.
func (p *Platform) showImport(entries []exchange.Entry, warnings []string) error {
	generation, e := p.store.Generation()
	if e != nil {
		return e
	}
	keys, e := p.store.Keys()
	if e != nil {
		return e
	}
	keys = keysIn(keys, model.LocalScope)
	existing, e := p.store.Connections()
	if e != nil {
		return e
	}
	preview := &appui.ImportPreview{Token: p.NewID(), Count: len(entries), Warnings: warnings}
	for _, entry := range entries {
		candidate := exchange.FromEntry(entry, keys)
		for _, old := range existing {
			if old.ScopeID() == model.LocalScope && !old.Deleted && endpoint(old) == endpoint(candidate) {
				preview.Targets = append(preview.Targets, old.ID+" · "+old.Name)
			}
		}
		preview.Names = append(preview.Names, entry.Name)
		if entry.PasswordUnavailable {
			preview.PasswordsUnavailable++
		}
		if candidate.NeedsKeyRebind {
			preview.KeysNeedRebind++
		}
	}
	p.mu.Lock()
	if len(p.imports) >= 20 { // previews never imported: the oldest goes
		oldest := ""
		for k, v := range p.imports {
			if oldest == "" || v.seq < p.imports[oldest].seq {
				oldest = k
			}
		}
		delete(p.imports, oldest)
	}
	after, e := p.store.Generation()
	if e != nil {
		p.mu.Unlock()
		return e
	}
	if after != generation {
		p.mu.Unlock()
		return errors.New("profile changed during preview; retry")
	}
	p.importSeq++
	p.imports[preview.Token] = importPlan{Entries: entries, Generation: generation, seq: p.importSeq}
	p.mu.Unlock()
	p.emit(appui.Event{Import: preview})
	return nil
}

type importPlan struct {
	Entries    []exchange.Entry
	Generation int64
	seq        int // the order previews were made in
}

func endpoint(c model.Connection) string { return c.User + "\x00" + c.Address() }
func (p *Platform) CommitImport(token, folder, policy string) {
	p.operationAs(appui.Event{ForImport: true}, func(ctx context.Context) error {
		return importFailure(p.commitImport(token, folder, policy))
	})
}
func (p *Platform) commitImport(token, folder, policy string) error {
	if policy == "" {
		policy = "skip"
	}
	if policy != "skip" && policy != "rename-copy" && policy != "overwrite" {
		return errors.New("import policy must be skip, rename-copy or overwrite")
	}
	p.mu.Lock()
	plan, ok := p.imports[token]
	p.mu.Unlock()
	if !ok {
		return errors.New("import preview expired")
	}
	g, e := p.store.Generation()
	if e != nil {
		return e
	}
	if g != plan.Generation {
		return errors.New("import preview is stale; preview again")
	}
	snapshot, e := p.Snapshot()
	if e != nil {
		return e
	}
	folders := map[string]model.Folder{}
	byName := map[string]string{}
	for _, f := range snapshot.Folders {
		if f.ScopeID() != model.LocalScope {
			continue
		}
		folders[f.ID] = f
		byName[f.ParentID+"\x00"+f.Name] = f.ID
	}
	if folder != "" {
		if _, ok := folders[folder]; !ok {
			return errors.New("target import folder not found in local scope")
		}
	}
	keys := keysIn(snapshot.Keys, model.LocalScope)
	b := storage.Bundle{Overwrite: map[string]bool{}, ExpectedGeneration: &plan.Generation}
	conflicts := map[string][]model.Connection{}
	names := map[string]bool{}
	for _, c := range snapshot.Connections {
		if c.ScopeID() == model.LocalScope && !c.Deleted {
			conflicts[endpoint(c)] = append(conflicts[endpoint(c)], c)
			names[c.Name] = true
		}
	}
	usedTargets := map[string]bool{}
	skipped := 0
	credentials := map[string]model.Credential{} // local credentials by name
	for _, cr := range snapshot.Credentials {
		if cr.ScopeID() == model.LocalScope {
			credentials[cr.Name] = cr
		}
	}
	imported := map[exchange.CredentialRef]string{} // a credential the file repeats per host is created once
	for _, entry := range plan.Entries {
		c := exchange.FromEntry(entry, keys)
		matches := conflicts[endpoint(c)]
		if policy == "skip" && len(matches) > 0 {
			skipped++
			continue
		}
		c.ID = p.NewID()
		overwriting := policy == "overwrite" && len(matches) > 0
		if overwriting {
			if len(matches) != 1 || usedTargets[matches[0].ID] {
				return errors.New("ambiguous overwrite endpoint; choose rename-copy or skip")
			}
			old, e := p.store.Connection(matches[0].ID)
			if e != nil {
				return e
			}
			c = exchange.MergeEntry(old, entry, keys)
			b.Overwrite[c.ID] = true
			usedTargets[c.ID] = true
		} else {
			if policy == "rename-copy" {
				base := c.Name
				for n := 2; names[c.Name]; n++ {
					c.Name = fmt.Sprintf("%s（导入 %d）", base, n)
				}
			}
			names[c.Name] = true
		}
		if !overwriting || entry.Has("groupPath") {
			parent := folder
			for _, name := range exchange.Segments(entry.GroupPath) {
				k := parent + "\x00" + name
				id := byName[k]
				if id == "" {
					id = p.NewID()
					byName[k] = id
					b.Folders = append(b.Folders, model.Folder{ID: id, Name: name, ParentID: parent})
				}
				parent = id
			}
			c.FolderID = parent
		}
		if r := entry.Credential; r != nil {
			same := *r
			same.Password, same.KeyRef = nil, nil
			if id := imported[same]; id != "" {
				c.CredentialID = id
			} else if cr, ok := exchange.FromCredential(*r, keys); ok {
				old, found := credentials[cr.Name]
				if found && old.User == cr.User && old.Auth == cr.Auth {
					c.CredentialID = old.ID
				} else {
					for n := 2; found; n++ {
						cr.Name = fmt.Sprintf("%s（导入 %d）", r.Name, n)
						_, found = credentials[cr.Name]
					}
					cr.ID = p.NewID()
					credentials[cr.Name] = cr
					b.Credentials = append(b.Credentials, cr)
					c.CredentialID = cr.ID
				}
				imported[same] = c.CredentialID
			}
		}
		b.Connections = append(b.Connections, c)
		if !overwriting {
			conflicts[endpoint(c)] = append(conflicts[endpoint(c)], c)
		}
	}
	if e = p.store.ApplyBundle(b); e != nil {
		return e
	}
	p.mu.Lock()
	delete(p.imports, token)
	p.mu.Unlock()
	var needLogin []string
	for _, c := range b.Connections {
		if c.NeedsKeyRebind || c.CredentialID == "" && c.Secret == "" && (c.Auth == "password" || c.Auth == "keyboard") {
			needLogin = append(needLogin, c.ID)
		}
	}
	one := ""
	if len(b.Connections) > 0 {
		one = b.Connections[0].ID
	}
	p.emit(appui.Event{Message: fmt.Sprintf(importedFormat, len(b.Connections), skipped), Imported: one, NeedLogin: needLogin})
	return nil
}

// importedFormat is the message CommitImport emits when an import lands; ParseImported reads it back, so
// callers that wait for it (devtools --import) follow the copy instead of keeping their own copy of it.
const importedFormat = "已导入 %d 个主机，跳过 %d 个"

// ParseImported reports whether msg is CommitImport's success message, and the hosts imported and skipped.
func ParseImported(msg string) (imported, skipped int, ok bool) {
	if _, e := fmt.Sscanf(msg, importedFormat, &imported, &skipped); e != nil || fmt.Sprintf(importedFormat, imported, skipped) != msg {
		return 0, 0, false
	}
	return imported, skipped, true
}

func (p *Platform) ExportConnections(file string, password *string, ids []string) {
	ids = append([]string{}, ids...)
	var pass *string
	if password != nil {
		copy := *password
		pass = &copy
	}
	p.operation(func(ctx context.Context) error {
		snap, e := p.Snapshot()
		if e != nil {
			return e
		}
		selected := map[string]bool{}
		for _, id := range ids {
			selected[id] = true
		}
		folderMap := map[string]model.Folder{}
		for _, f := range snap.Folders {
			folderMap[f.ID] = f
		}
		keyMap := map[string]model.Key{}
		for _, k := range snap.Keys {
			keyMap[k.ID] = k
		}
		var entries []exchange.Entry
		for _, meta := range snap.Connections {
			if meta.Deleted || (len(ids) > 0 && !selected[meta.ID]) {
				continue
			}
			c, e := p.store.Connection(meta.ID)
			if e != nil {
				return e
			}
			var segments []string
			for id := c.FolderID; id != ""; {
				f, ok := folderMap[id]
				if !ok {
					return errors.New("missing folder during export")
				}
				segments = append([]string{f.Name}, segments...)
				id = f.ParentID
			}
			group := "/server"
			if len(segments) > 0 {
				group += "/" + strings.Join(segments, "/")
			}
			var ref *exchange.CredentialRef
			if c.CredentialID != "" { // by reference: the host keeps its own user and auth
				cr, e := p.store.Credential(c.CredentialID)
				if e != nil {
					return e
				}
				var ck *model.Key
				if v, ok := keyMap[cr.KeyID]; ok {
					ck = &v
				}
				ref = exchange.ToCredential(cr, ck)
			}
			var k *model.Key
			if v, ok := keyMap[c.KeyID]; ok {
				k = &v
			}
			entry := exchange.ToEntry(c, group, k)
			entry.Credential = ref
			entries = append(entries, entry)
		}
		if len(entries) == 0 {
			return errors.New("没有可导出的主机")
		}
		raw, e := exchange.Encode(entries, pass, time.Now())
		if e != nil {
			return e
		}
		// The save panel has asked about a file already there: it is replaced once the new one is whole.
		f, e := os.CreateTemp(filepath.Dir(file), ".nextshell-export-*") // 0600
		if e != nil {
			return e
		}
		_, e = f.Write(raw)
		if ce := f.Close(); e == nil {
			e = ce
		}
		if e == nil {
			e = os.Rename(f.Name(), file)
		}
		if e != nil {
			os.Remove(f.Name())
			return e
		}
		p.emit(appui.Event{Message: fmt.Sprintf("已导出 %d 个主机", len(entries))})
		return nil
	})
}

func (p *Platform) SessionDir(id string) string {
	t := p.terminal(id)
	if t == nil {
		return ""
	}
	return t.Dir()
}

func (p *Platform) CancelAllTransfers()          { p.queue.CancelAll() }
func (p *Platform) ClearCompletedTransfers() int { return p.queue.ClearCompleted() }
func (p *Platform) ClearFailedTransfers() int    { return p.queue.ClearFailed() }

const packProbe = `command -v tar >/dev/null 2>&1 && d=$(mktemp -d 2>/dev/null) && { mv -T -n -- "$d" "$d.t" 2>/dev/null; r=$?; rm -rf -- "$d" "$d.t"; exit $r; }`
