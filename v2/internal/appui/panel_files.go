package appui

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/transfer"
)

type filesState struct {
	session, path, pathInput string
	requested                string
	followed                 map[string]string // per session: its terminal's folder the list last went to
	asked                    int               // the number of the last request to show a folder: an earlier one's answer moves nothing
	waiting                  time.Time         // when it was asked for, until its answer
	editingPath              bool
	crumb                    int
	sort, sorted             ui.SortOrder
	all                      []sftpfs.Entry    // entries before hiding dotfiles
	hidden                   bool              // show dotfiles
	renaming, renameTo       string            // the path renamed in place
	paths                    map[string]string // last directory per session
	entries                  []sftpfs.Entry
	finding                  bool   // ⌘F in the list opened the search of the folder shown
	find                     string // what the search is for: names without it do not show
	listable                 int    // the entries before the search
	toFind, toList           bool   // the next frame gives the keyboard to the search, or back to the list
	selection                ui.Selection[string]
	list                     ui.ListState
	row                      int
	clipboard                remoteClipboard
	follow                   bool
	hooks                    map[string]error // per session: how the automatic directory hook ended (nil: typed)
	dialog                   fileDialog
	trees                    map[string]*dirTree    // per session
	failed                   map[string]string      // per session: why its first listing could not be read
	counting                 *removalCount          // the delete confirm waits for this count
	removing                 map[string]string      // deletions started here: transfer job -> session
	landing                  map[string]fileSpot    // transfers that put files on a server: job -> where they land
	retryable                map[string]retrySpot   // landing transfers that failed or were cancelled, until 重试 or removed
	ends                     map[string]transferEnd // transfers queued here: job -> where its files end up, to show them once done
	batch                    map[string]string      // transfers queued together: job -> the one toast for their conflicts
	batches                  int
	back, forward            map[string][]string                  // per session: the folders 后退 and 前进 go to, the nearest last
	recent                   map[string][]string                  // per session: folders listed, the latest first
	cache                    map[string]map[string][]sftpfs.Entry // per session: the last listing of the folders in recent, never changed in place
	stepping                 historyStep                          // a 后退 or 前进 on its way
	treeHidden               bool
	treeWidth                float32
}

// historyStep is a 后退 (by -1) or 前进 (by +1) to dir of session, until its listing arrives.
type historyStep struct {
	session, dir string
	by           int
}

const (
	historyDepth = 50 // 后退 goes this many folders back at most
	recentDepth  = 15 // 历史目录 lists this many
)

// went keeps the way back from from to to, the folder a listing of session moved the list to. A 后退 or
// 前进 on its way moves one folder between the two stacks; any other move is a new way, and drops what
// 前进 had. Each folder listed leads 历史目录.
func (s *filesState) went(session, from, to string) {
	if step := s.stepping; step.session == session && step.dir == to && step.by != 0 {
		take, put := &s.back, &s.forward
		if step.by > 0 {
			take, put = &s.forward, &s.back
		}
		if l := (*take)[session]; len(l) > 0 {
			(*take)[session] = l[:len(l)-1]
		}
		(*put)[session] = append((*put)[session], from)
	} else {
		s.back[session] = append(s.back[session], from)
		if l := s.back[session]; len(l) > historyDepth {
			s.back[session] = l[len(l)-historyDepth:]
		}
		delete(s.forward, session)
	}
	s.stepping = historyStep{}
}

// listed puts dir at the head of session's 历史目录. A folder that falls out of it is no longer cached.
func (s *filesState) listed(session, dir string) {
	l := slices.DeleteFunc(slices.Clone(s.recent[session]), func(p string) bool { return p == dir })
	n := min(len(l), recentDepth-1)
	for _, p := range l[n:] {
		delete(s.cache[session], p)
	}
	s.recent[session] = append([]string{dir}, l[:n]...)
}

// keep caches a listing of a folder in its session's 历史目录; the tree's other folders are not kept.
func (s *filesState) keep(l *FileListing) {
	if !slices.Contains(s.recent[l.Session], l.Path) {
		return
	}
	if s.cache[l.Session] == nil {
		s.cache[l.Session] = map[string][]sftpfs.Entry{}
	}
	s.cache[l.Session][l.Path] = l.Entries
}

// cached is the last listing of folder dir of session, nil when it is not kept.
func (s *filesState) cached(session, dir string) *FileListing {
	if entries, ok := s.cache[session][dir]; ok {
		return &FileListing{Session: session, Path: dir, Entries: entries}
	}
	return nil
}

// forget frees what is kept to show a session whose tab closed. A listing still on its way is not kept either.
func (s *filesState) forget(session string) {
	delete(s.cache, session)
	delete(s.recent, session)
	delete(s.followed, session)
}

// step goes back (by -1) or forward (by +1) one folder of session's history.
func (a *App) step(id string, by int) {
	s := &a.files
	l := s.back[id]
	if by > 0 {
		l = s.forward[id]
	}
	if len(l) == 0 {
		return
	}
	dir := l[len(l)-1]
	a.listStep(id, dir, historyStep{id, dir, by})
}

// removalCount is a delete waiting for its count: what the confirm says it takes.
type removalCount struct {
	session string
	targets []sftpfs.Entry
	cancel  func()
}

// dirTree is the SFTP directory tree of a session: what its listings showed, and which folders are open.
type dirTree struct {
	dirs   map[string][]string // a listed folder's subfolders, in order
	open   map[string]*bool
	asked  map[string]bool   // listed, or being listed
	peeks  map[string]bool   // listings asked for the tree alone, not to show in the list
	failed map[string]string // a folder whose listing failed, and why
	shown  string            // the folder the list shows, which the tree follows
	seen   string            // the folder shown that the tree last scrolled to: it scrolls once per change, then the user's
	hidden bool              // dotfolders were kept, as the list shows them
}

type remoteClipboard struct {
	Session string
	Paths   []string
	Cut     bool
}

// fileDialog asks what a file operation needs: a name, a target server, or a mode.
type fileDialog struct {
	open         bool
	kind         string // cross, mkdir, create, chmod
	session, dir string // the server and the folder it was opened on
	entry        sftpfs.Entry
	text, target string // chmod: text is the mode in octal
	overwrite    bool
	targets      []sftpfs.Entry // chmod: the files it changes
	bits         [9]bool        // chmod: rwx of the owner, the group and others, in step with text
	special      uint32         // chmod: setuid, setgid and sticky, which the boxes do not show but keep
}

// modeOfLs is the mode an ls -l string such as drwxr-sr-t stands for: rwx bits, and setuid, setgid and
// sticky from s, S, t and T. ok is false for anything else.
func modeOfLs(s string) (mode uint32, ok bool) {
	if len(s) != 10 {
		return 0, false
	}
	for i := range 9 {
		c, bit := s[1+i], uint32(1)<<uint(8-i)
		switch {
		case c == '-':
		case c == "rwxrwxrwx"[i]:
			mode |= bit
		case i == 2 && (c == 's' || c == 'S'), i == 5 && (c == 's' || c == 'S'), i == 8 && (c == 't' || c == 'T'):
			mode |= 0o4000 >> uint(i/3)
			if c == 's' || c == 't' {
				mode |= bit
			}
		default:
			return 0, false
		}
	}
	return mode, true
}

// octalMode reads a typed mode: three or four octal digits, as chmod takes them.
func octalMode(s string) (uint32, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 3 || len(s) > 4 || strings.Trim(s, "01234567") != "" {
		return 0, false
	}
	m, e := strconv.ParseUint(s, 8, 32)
	return uint32(m), e == nil
}

// setMode puts mode in the chmod boxes and the octal field.
func (d *fileDialog) setMode(mode uint32) {
	d.setModeBoxes(mode)
	d.text = octalText(mode)
}

// setModeBoxes puts mode in the chmod boxes alone, as the octal field is typed in.
func (d *fileDialog) setModeBoxes(mode uint32) {
	for i := range d.bits {
		d.bits[i] = mode&(1<<uint(8-i)) != 0
	}
	d.special = mode & 0o7000
}

// boxesChanged writes what the boxes now say into the octal field.
func (d *fileDialog) boxesChanged() {
	mode := d.special
	for i, on := range d.bits {
		if on {
			mode |= 1 << uint(8-i)
		}
	}
	d.text = octalText(mode)
}

// octalText is a mode as chmod takes it: 644, or 4755 with a special bit.
func octalText(mode uint32) string {
	if mode&0o7000 != 0 {
		return fmt.Sprintf("%04o", mode)
	}
	return fmt.Sprintf("%03o", mode)
}

func (s *filesState) init() {
	s.row = -1
	s.paths = map[string]string{}
	s.trees = map[string]*dirTree{}
	s.failed = map[string]string{}
	s.removing = map[string]string{}
	s.landing = map[string]fileSpot{}
	s.retryable = map[string]retrySpot{}
	s.ends = map[string]transferEnd{}
	s.batch = map[string]string{}
	s.back, s.forward, s.recent = map[string][]string{}, map[string][]string{}, map[string][]string{}
	s.cache, s.followed = map[string]map[string][]sftpfs.Entry{}, map[string]string{}
	s.treeWidth = 200
}

// fileSpot is a folder of a session's server.
type fileSpot struct{ session, dir string }

// retrySpot is where a failed or cancelled transfer would have landed, and the attempt that ended: 重试 runs
// the job again under the same ID with a higher attempt.
type retrySpot struct {
	spot    fileSpot
	attempt int
}

// transferEnd is where a transfer's files end up: a local path (a download), or a server's folder.
type transferEnd struct {
	local string
	spot  fileSpot
}

// endOf is where req puts its files, if it puts them anywhere to show.
func endOf(req TransferRequest) (transferEnd, bool) {
	if req.Kind == "download" || req.Kind == "download-packed" {
		return transferEnd{local: req.Local}, req.Local != ""
	}
	spot, ok := landsIn(req)
	return transferEnd{spot: spot}, ok
}

// forgetEnds drops what is kept of transfers the queue, jobs, no longer lists (cleared, or removed).
func (s *filesState) forgetEnds(jobs []transfer.Job) {
	if len(s.ends) == 0 {
		return
	}
	listed := map[string]bool{}
	for _, j := range jobs {
		listed[j.ID] = true
	}
	for id := range s.ends {
		if !listed[id] {
			delete(s.ends, id)
		}
	}
}

// revealTransfer shows where a finished transfer put its files: the local folder of a download, or the
// server's folder in the SFTP list, on that session's tab. Nothing shows when there is nowhere to go: a
// job queued elsewhere (an agent's, a retry's), or a session since closed or disconnected.
func (a *App) revealTransfer(c *ui.Context, jobID string) {
	end, ok := a.files.ends[jobID]
	switch {
	case !ok:
	case end.local != "":
		if kit.Ghost(c, "打开文件夹", "").Tooltip(filepath.Dir(end.local)).Clicked() {
			a.report(a.P.OpenFolder(filepath.Dir(end.local)), "")
		}
	case a.tabIndex(end.spot.session) >= 0 && !a.P.Exited(end.spot.session):
		if kit.Ghost(c, "查看", "").Label("在 SFTP 中显示").Tooltip("在 SFTP 中显示 " + end.spot.dir).Clicked() {
			spot := end.spot
			a.later(func() {
				a.selectTabID(spot.session)
				a.showBench(benchFiles)
				s := &a.files
				s.followed[spot.session] = a.P.SessionDir(spot.session) // the list goes where asked, not after the terminal
				if l := s.cached(spot.session, s.paths[spot.session]); l != nil && s.session != spot.session {
					s.show(l) // its last folder, until the one asked for comes
				}
				a.listFiles(spot.session, spot.dir)
			})
		}
	}
}

// landsIn is the folder a transfer writes into on a server, if it writes on one.
func landsIn(r TransferRequest) (fileSpot, bool) {
	switch r.Kind {
	case "upload", "upload-packed":
		return fileSpot{r.Session, path.Dir(r.Remote)}, r.Remote != ""
	case "copy", "move", "cross":
		target := r.TargetSession
		if target == "" {
			target = r.Session
		}
		return fileSpot{target, path.Dir(r.Destination)}, r.Destination != ""
	}
	return fileSpot{}, false
}

// rehome gives what is kept of the session old to its replacement next, so SFTP stays in its folder and the
// transfers still say where they go. The list shows from the cache and is asked for again, on the new connection.
func (s *filesState) rehome(old, next string) {
	rekey(s.paths, old, next)
	rekey(s.trees, old, next)
	rekey(s.back, old, next)
	rekey(s.forward, old, next)
	rekey(s.recent, old, next)
	rekey(s.cache, old, next)
	rekey(s.followed, old, next)
	if t := s.trees[next]; t != nil {
		for dir := range t.peeks { // their answers would come from the old connection
			delete(t.asked, dir)
		}
		clear(t.peeks)
	}
	at := func(spot fileSpot) fileSpot {
		if spot.session == old {
			spot.session = next
		}
		return spot
	}
	for id, session := range s.removing {
		if session == old {
			s.removing[id] = next
		}
	}
	for id, spot := range s.landing {
		s.landing[id] = at(spot)
	}
	for id, r := range s.retryable {
		s.retryable[id] = retrySpot{at(r.spot), r.attempt}
	}
	for id, end := range s.ends {
		s.ends[id] = transferEnd{end.local, at(end.spot)}
	}
	if s.clipboard.Session == old {
		s.clipboard.Session = next
	}
	if s.dialog.session == old {
		s.dialog.session = next
	}
	if s.stepping.session == old {
		s.stepping = historyStep{}
	}
}
func rekey[V any](m map[string]V, old, next string) {
	if v, ok := m[old]; ok {
		delete(m, old)
		m[next] = v
	}
}

// refreshLanded lists the folder shown again when a transfer into it has ended, so an upload or a copy
// shows up without pressing refresh. It runs every frame. A failed or cancelled one is kept aside: 重试 runs
// it again under the same ID, and then it lands again.
func (a *App) refreshLanded() {
	s := &a.files
	if len(s.landing) == 0 && len(s.retryable) == 0 {
		return
	}
	refresh := false
	jobs := a.P.Transfers()
	for _, j := range jobs {
		active := j.State == "queued" || j.State == "running"
		// Retried: seen queued or running again, or already ended under a later attempt (a retry can end
		// between two frames).
		if r, ok := s.retryable[j.ID]; ok && (active || j.Attempt > r.attempt) {
			delete(s.retryable, j.ID)
			s.landing[j.ID] = r.spot
		}
		spot, ok := s.landing[j.ID]
		if !ok || active {
			continue
		}
		delete(s.landing, j.ID)
		if j.State == "failed" || j.State == "cancelled" {
			s.retryable[j.ID] = retrySpot{spot, j.Attempt}
		}
		refresh = refresh || s.shows(spot)
	}
	if len(s.retryable) > 0 { // forget the ones removed from the activity column
		known := make(map[string]bool, len(jobs))
		for _, j := range jobs {
			known[j.ID] = true
		}
		for id := range s.retryable {
			if !known[id] {
				delete(s.retryable, id)
			}
		}
	}
	if refresh {
		a.refreshList()
	}
}

// refreshList lists the folder shown again on the app's own account: a folder the user asked for meanwhile
// still shows when it comes.
func (a *App) refreshList() { a.P.ListFiles(a.files.session, a.files.path, 0) }

// shows is whether the list shows the folder spot.
func (s *filesState) shows(spot fileSpot) bool {
	return s.session != "" && s.session == spot.session && s.path == spot.dir
}

func (s *filesState) tree(id string) *dirTree {
	t := s.trees[id]
	if t == nil {
		t = &dirTree{dirs: map[string][]string{}, open: map[string]*bool{}, asked: map[string]bool{}, peeks: map[string]bool{}, failed: map[string]string{}}
		s.trees[id] = t
	}
	return t
}

// learn keeps the subfolders of a listing.
func (t *dirTree) learn(l *FileListing) {
	var dirs []string
	for _, f := range l.Entries {
		if f.Directory && !f.Symlink { // a link may point anywhere: the tree shows real folders alone
			dirs = append(dirs, f.Path)
		}
	}
	slices.SortFunc(dirs, func(x, y string) int { return naturalCompare(path.Base(x), path.Base(y)) })
	t.dirs[l.Path] = dirs
	t.asked[l.Path] = true
}

// follow opens the folders down to dir, as the list went there.
func (t *dirTree) follow(dir string) {
	t.shown = dir
	for p := dir; ; p = path.Dir(p) {
		*t.flag(p) = true
		if p == "/" || p == "." {
			return
		}
	}
}

// pathBelow is the folder inside dir on the way down to sub, or "" when sub is not inside dir.
func pathBelow(dir, sub string) string {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	if !strings.HasPrefix(sub, prefix) || sub == dir {
		return ""
	}
	name, _, _ := strings.Cut(sub[len(prefix):], "/")
	return prefix + name
}

// flag is whether folder p is open, for its TreeItem.
func (t *dirTree) flag(p string) *bool {
	o := t.open[p]
	if o == nil {
		o = new(bool)
		t.open[p] = o
	}
	return o
}

func (s *filesState) handle(a *App, e Event) {
	if f := e.FilesFailed; f != nil {
		s.listFailed(a, f)
		return
	}
	if r := e.Removal; r != nil {
		s.counted(a, r)
		return
	}
	if e.Files == nil {
		return
	}
	s.keep(e.Files)
	last := e.Files.Seq == s.asked
	if last {
		s.waiting = time.Time{}
	}
	if !last || e.Files.Session != a.activeID() { // for the tree, a refresh, or too late to go there
		if last {
			s.requested = "" // its tab asks again once it is back in front
		}
		if tree := s.trees[e.Files.Session]; tree != nil {
			peeked := tree.peeks[e.Files.Path]
			delete(tree.peeks, e.Files.Path)
			tree.learn(e.Files)
			if peeked && pathBelow(e.Files.Path, tree.shown) != "" { // a folder above the one shown arrived: its rows moved the folder
				tree.seen = ""
			}
		}
		if s.shows(fileSpot{e.Files.Session, e.Files.Path}) {
			s.all = e.Files.Entries
			s.filterEntries()
		}
		return
	}
	s.show(e.Files)
}

// show moves the list to the folder of l, the server's answer or a cached listing. The folder shown already
// only gets its rows anew.
func (s *filesState) show(l *FileListing) {
	tree := s.tree(l.Session)
	tree.learn(l)
	tree.follow(l.Path)
	delete(s.failed, l.Session)
	// A move within the session is history; a switch of session or a refresh of the same folder is not.
	// A refresh that lands while a 后退 or 前进 is on its way leaves the step to its own listing.
	if s.session == l.Session && s.path != "" && s.path != l.Path {
		s.went(s.session, s.path, l.Path)
	} else if s.session != l.Session {
		s.stepping = historyStep{}
	}
	s.listed(l.Session, l.Path)
	s.keep(l)
	if s.session != l.Session || s.path != l.Path {
		s.selection.Clear()
		s.row = -1
		s.closeFind()
		s.renaming = ""
		s.pathInput = l.Path // not on a refresh: a path may be being typed
	}
	s.session, s.path = l.Session, l.Path
	s.paths[s.session] = s.path
	s.all = l.Entries
	s.filterEntries()
}

// counted opens the delete confirm with what the count found.
func (s *filesState) counted(a *App, r *RemovalCount) {
	n := s.counting
	if n == nil || n.session != r.Session || len(n.targets) != len(r.Targets) && r.Err == "" { // given up, or another delete's
		return
	}
	s.counting = nil
	if r.Err != "" {
		a.fail(errors.New(r.Err))
		return
	}
	files, dirs := 0, 0
	for _, v := range r.Targets {
		files, dirs = files+v.Files, dirs+v.Dirs
	}
	// The count may end after the tab was switched: the title names the server the files are on.
	a.confirmDanger("删除 "+a.sessionTitle(r.Session)+" 上的文件？", fmt.Sprintf("将删除%s，共 %d 个文件、%d 个目录。\n删除后无法恢复。", fileNames(n.targets), files, dirs)+linksNote(n.targets), fmt.Sprintf("删除 %d 项", len(n.targets)), func() {
		for _, v := range r.Targets {
			id, e := a.P.QueueTransfer(TransferRequest{Session: r.Session, Kind: "remove", Remote: v.Path, Items: v.Files + v.Dirs})
			if e != nil {
				a.fail(e)
				return
			}
			s.removing[id] = r.Session
		}
	})
}

// linksNote is what a delete confirm adds when links are among the targets: they go, what they lead to stays.
func linksNote(files []sftpfs.Entry) string {
	if slices.ContainsFunc(files, func(f sftpfs.Entry) bool { return f.Symlink }) {
		return "\n符号链接仅删除链接本身，不影响目标文件。"
	}
	return ""
}

// fileNames lists up to five names for a confirm, each in 「」 so that a name like 2026-11-01 reads as one.
func fileNames(files []sftpfs.Entry) string {
	var names []string
	for _, f := range files[:min(len(files), 5)] {
		names = append(names, "「"+f.Name+"」")
	}
	if len(files) > 5 {
		return strings.Join(names, "、") + fmt.Sprintf("等 %d 项", len(files))
	}
	return strings.Join(names, "、")
}

// askRemove confirms deleting targets. A folder takes all inside it, so the server is asked to count first:
// the confirm says how much goes. Plain files and links need no count.
func (a *App) askRemove(id string, targets []sftpfs.Entry) {
	s := &a.files
	if !slices.ContainsFunc(targets, func(f sftpfs.Entry) bool { return f.Directory && !f.Symlink }) {
		a.confirmDanger("删除 "+a.sessionTitle(id)+" 上的文件？", "将删除"+fileNames(targets)+"。\n删除后无法恢复。"+linksNote(targets), fmt.Sprintf("删除 %d 项", len(targets)), func() {
			for _, v := range targets {
				a.P.FileAction(id, "remove", v.Path, "")
			}
		})
		return
	}
	s.giveUpCount()
	paths := make([]string, len(targets))
	for i, v := range targets {
		paths[i] = v.Path
	}
	s.counting = &removalCount{session: id, targets: targets}
	s.counting.cancel = a.P.CountRemoval(id, paths)
}
func (s *filesState) giveUpCount() {
	if n := s.counting; n != nil {
		n.cancel()
		s.counting = nil
	}
}

// removalStatus is the path row's word on a delete: the count it waits for, or its progress, and the way
// to stop it. A finished delete refreshes the folder shown.
func (a *App) removalStatus(c *ui.Context, id string) {
	s := &a.files
	if n := s.counting; n != nil && n.session == id {
		kit.Muted(c, "正在统计待删除项…")
		if kit.Ghost(c, "取消", "").Label("取消统计").Clicked() {
			s.giveUpCount()
		}
		return
	}
	var done, total int64
	var running []string
	for _, j := range a.P.Transfers() {
		if s.removing[j.ID] != id {
			continue
		}
		if j.State == "queued" || j.State == "running" {
			done, total = done+j.Bytes, total+j.Total
			running = append(running, j.ID)
		} else {
			delete(s.removing, j.ID)
			if s.session == id {
				a.refreshList()
			}
		}
	}
	if len(running) == 0 {
		return
	}
	text := fmt.Sprintf("正在删除，已删除 %d 项", done)
	if total > 0 {
		text = fmt.Sprintf("正在删除 %d / %d 项", min(done, total), total)
	}
	kit.Muted(c, text)
	if kit.Ghost(c, "取消", "").Label("取消删除").Clicked() {
		for _, j := range running {
			a.P.CancelTransfer(j)
		}
	}
}

// listFailed answers a listing that failed: a folder of the tree shows it in place, a list not shown yet
// takes the pane (its spinner would never end), and a folder opened from a list shown is a toast. One that
// was given up for a later request says nothing.
func (s *filesState) listFailed(a *App, f *FileFailure) {
	reason, detail := listReason(f.Err)
	if !a.P.Exited(f.Session) { // a connection that ended says nothing of the folder
		delete(s.cache[f.Session], f.Path)
	}
	if tree := s.trees[f.Session]; tree != nil && f.Seq == 0 && tree.peeks[f.Path] {
		delete(tree.peeks, f.Path)
		tree.failed[f.Path] = reason
		return
	}
	if f.Seq != s.asked {
		if s.shows(fileSpot{f.Session, f.Path}) { // a refresh
			a.failAs(reason, f.Err)
		}
		return
	}
	s.waiting = time.Time{}
	if step := s.stepping; step.session == f.Session && step.dir == f.Path {
		s.stepping = historyStep{} // a 后退 or 前进 that failed moves nothing
	}
	if f.Session == s.session {
		a.failAs(reason, f.Err)
		return
	}
	s.failed[f.Session] = reason
	if detail != "" {
		s.failed[f.Session] += "\n" + detail
	}
}

// listReason says why a listing failed, in words for the user; detail is the server's own wording
// when it is not one of the known causes.
func listReason(msg string) (reason, detail string) {
	if strings.Contains(strings.ToLower(msg), "subsystem") {
		return "服务器未启用 SFTP 服务", ""
	}
	if title, known := humanize(msg); known {
		return title, ""
	}
	return "读取目录失败", msg
}

// filterEntries puts in the list what is to show of the folder. What does not show is not selected either,
// and the row the keyboard is on stays with its file.
func (s *filesState) filterEntries() {
	at := ""
	if s.row >= 0 && s.row < len(s.entries) {
		at = s.entries[s.row].Path
	}
	s.entries, s.listable = s.entries[:0:0], 0
	find := strings.ToLower(strings.TrimSpace(s.find))
	shown := map[string]bool{}
	for _, f := range s.all {
		if !s.hidden && strings.HasPrefix(f.Name, ".") {
			continue
		}
		s.listable++
		if strings.Contains(strings.ToLower(f.Name), find) {
			s.entries = append(s.entries, f)
			shown[f.Path] = true
		}
	}
	for _, p := range slices.Collect(s.selection.All()) {
		if !shown[p] {
			s.selection.Remove(p)
		}
	}
	s.sortEntries()
	if at != "" {
		s.row = slices.IndexFunc(s.entries, func(f sftpfs.Entry) bool { return f.Path == at })
	}
}

// closeFind ends the search of the folder shown: all of it shows again.
func (s *filesState) closeFind() {
	if s.finding {
		s.finding, s.find = false, ""
		s.filterEntries()
	}
}

// findField is the search ⌘F opens in the path row. Escape closes it, with what was typed, and gives the
// keyboard back to the list.
func (s *filesState) findField(c *ui.Context) {
	field := ui.SearchField(c.Key("files-find"), &s.find).Label("搜索文件").Placeholder("搜索名称").Width(180).MinWidth(90).Shrink(1).Height(28)
	if s.toFind {
		field.Focus()
		s.toFind = false
	}
	if field.Changed() {
		s.filterEntries()
	}
	// The field takes Escape itself while it holds text, to clear it: seen on its way there, one press does both.
	field.ObserveInput(func(e ui.InputEvent) {
		if e.Kind == ui.InputKeyDown && e.Key == ui.KeyEscape && e.Mods == 0 {
			s.closeFind()
			s.toList = true
		}
	})
	field.Shortcut(0, ui.KeyEscape) // taken when it is empty too, or it would go on to the window
}

// sortEntries keeps folders first, then orders by the chosen column with
// names in natural order (file2 before file10); the server's order is arbitrary.
func (s *filesState) sortEntries() {
	s.sorted = s.sort
	slices.SortStableFunc(s.entries, func(x, y sftpfs.Entry) int {
		if x.Directory != y.Directory {
			if x.Directory {
				return -1
			}
			return 1
		}
		r := 0
		switch s.sort.Column {
		case "size":
			r = cmp.Compare(x.Size, y.Size)
		case "modified":
			r = x.Modified.Compare(y.Modified)
		}
		if r == 0 {
			r = naturalCompare(x.Name, y.Name)
		}
		if s.sort.Descending {
			r = -r
		}
		return r
	})
}

// naturalCompare compares case-insensitively, digit runs by their value.
func naturalCompare(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if r := cmp.Or(cmp.Compare(len(na), len(nb)), strings.Compare(na, nb)); r != 0 {
				return r
			}
			a, b = a[da:], b[db:]
			continue
		}
		ra, sa := utf8.DecodeRuneInString(a)
		rb, sb := utf8.DecodeRuneInString(b)
		if r := cmp.Compare(unicode.ToLower(ra), unicode.ToLower(rb)); r != 0 {
			return r
		}
		a, b = a[sa:], b[sb:]
	}
	return cmp.Compare(len(a), len(b))
}
func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

// listFiles asks to show folder dir of session id, in place of any folder still on its way. A cached folder
// shows at once, and the answer brings its rows up to date: call it before the list is built, or with later.
func (a *App) listFiles(id, dir string) { a.listStep(id, dir, historyStep{}) }

// listStep is listFiles as step, a 后退 or 前进, or no step.
func (a *App) listStep(id, dir string, step historyStep) {
	s := &a.files
	s.requested = id
	s.asked++
	s.waiting, s.stepping = time.Time{}, step
	delete(s.failed, id)
	if l := s.cached(id, dir); l != nil {
		s.show(l)
		if a.P.Exited(id) { // there is no server to ask
			return
		}
	}
	s.waiting = a.now()
	delete(s.tree(id).peeks, dir)
	a.P.ListFiles(id, dir, s.asked)
}

// bringFiles turns the list to session id as its tab comes to the front, and to where its terminal went since
// it was last followed. Toolbar and panel both call it before they build, so the first frame is of id's list.
func (a *App) bringFiles(id string) {
	s := &a.files
	if s.session != id && s.requested != id {
		a.listFiles(id, orDefault(s.paths[id], "."))
	}
	if s.follow && !a.P.Exited(id) && (s.session == id || s.failed[id] != "") { // after its first list, which stays when SFTP cannot go there
		if cwd := a.P.SessionDir(id); cwd != "" && cwd != s.followed[id] {
			s.followed[id] = cwd
			a.listFiles(id, cwd)
		}
	}
}

// dirTreeView is the SFTP directory tree: a click opens a folder in the list, and an opened folder
// lists its subfolders the first time.
func (a *App) dirTreeView(c *ui.Context, id string) {
	tree := a.files.tree(id)
	var node func(dir string)
	node = func(dir string) {
		name := path.Base(dir)
		subs, listed := tree.dirs[dir]
		if !listed { // until it is listed, it shows the way down to the folder shown
			if next := pathBelow(dir, tree.shown); next != "" {
				subs = []string{next}
			}
		}
		var children func()
		if !listed || len(subs) > 0 {
			children = func() {
				if !tree.asked[dir] {
					tree.asked[dir], tree.peeks[dir] = true, true
					a.P.ListFiles(id, dir, 0)
				}
				for _, sub := range subs {
					if a.files.hidden || !strings.HasPrefix(path.Base(sub), ".") {
						node(sub)
					}
				}
				if reason, bad := tree.failed[dir]; bad {
					if ui.TreeItem(c.Key("retry-"+dir), "无法读取，点击重试", nil, nil).Label("重试读取 " + dir).Tooltip(reason).TextColor(c.Theme().Danger).Clicked() {
						delete(tree.failed, dir)
						tree.peeks[dir] = true
						a.later(func() { a.P.ListFiles(id, dir, 0) })
					}
				}
			}
		}
		item := ui.TreeItem(c.Key("dir-"+dir), name, tree.flag(dir), children).Label("目录 " + dir).Selected(dir == tree.shown).Tooltip(dir)
		if dir == tree.shown && tree.seen != dir {
			item.ScrollIntoView()
			tree.seen = dir
		}
		if item.Clicked() {
			a.later(func() { a.listFiles(id, dir) })
		}
	}
	ui.Scroll(c.Key("tree-" + id)).Fill().Children(func() {
		ui.Tree(c, func() { node("/") }).FillWidth().Padding(4)
	})
}

// toggleHidden shows or hides dotfiles, in the list and the tree, and remembers it.
func (a *App) toggleHidden() {
	s := &a.files
	s.hidden = !s.hidden
	s.filterEntries()
	a.report(a.P.SaveUIState("sftp-hidden", fmt.Sprint(s.hidden)), "")
}

// filesActions is the SFTP half of the workbench tab row, in three groups: what to do with files (upload,
// download and delete what is selected, the 新建 menu); how the list shows (follow the terminal, dotfiles);
// refresh and the ⋯ menu. Without a remote session the panel only explains itself, so the buttons stay off.
// The path is typed in the address bar itself: a click on its blank end, or a double click.
func (a *App) filesActions(c *ui.Context) {
	sess := a.remote()
	if sess == nil {
		return
	}
	id := sess.ID
	a.bringFiles(id)
	s := &a.files
	t := c.Theme()
	exited := a.P.Exited(id)
	listed := s.session == id // the selection is of the list shown, which is this session's
	var picked []sftpfs.Entry
	if listed {
		picked = a.selectedFiles(nil)
	}
	if kit.IconButtonTip(c, "上传", "上传文件", "upload").Disabled(exited || !listed).Clicked() {
		dir := s.path // the folder clicked in: the list may move while the panel is open
		a.pick(FilePick{Title: "上传文件", Multiple: true}, func(p []string) { a.upload(id, dir, p) })
	}
	fetchable := slices.DeleteFunc(slices.Clone(picked), func(f sftpfs.Entry) bool { return f.Broken }) // a dead link has nothing to fetch
	if kit.IconButtonTip(c, "下载选中项", "下载选中项到…", "download").Disabled(exited || len(fetchable) == 0).Clicked() {
		a.downloadTo(id, fetchable)
	}
	kit.IconButton(c, "新建", "plus").Disabled(exited || !listed).PopoverMenuButton(func(m *ui.Menu) {
		if m.Item("新建目录…").Chosen() {
			a.later(func() { a.openFileDialog("mkdir", sftpfs.Entry{}) })
		}
		if m.Item("新建文件…").Chosen() {
			a.later(func() { a.openFileDialog("create", sftpfs.Entry{}) })
		}
	}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
	if kit.IconButton(c, "删除选中项", "trash").Disabled(exited || len(picked) == 0).Clicked() {
		a.askRemove(id, picked)
	}
	kit.ToolbarDivider(c)
	name, tip, failed := "跟随终端目录", "", false
	if s.follow && !exited {
		tip, failed = a.followTip(id)
	}
	if failed { // not by its color alone
		name = "跟随终端目录（未能配置）"
	}
	follow := kit.IconButtonTip(c, name, orDefault(tip, name), "link")
	switch {
	case failed:
		follow.Background(t.Warning.Alpha(.14)).TextColor(t.Warning)
	case s.follow:
		follow.Background(t.SurfacePressed).TextColor(kit.AccentInk(t))
	}
	if follow.Clicked() {
		s.follow = !s.follow
		delete(s.followed, id)
	}
	dots := kit.IconButton(c, "显示隐藏文件", "eye")
	if s.hidden {
		dots.Background(t.SurfacePressed).TextColor(kit.AccentInk(t))
	}
	if dots.Clicked() {
		a.toggleHidden()
	}
	kit.ToolbarDivider(c)
	if kit.IconButton(c, "刷新", "refresh").Disabled(exited).Clicked() {
		a.listFiles(id, orDefault(s.paths[id], "."))
	}
	kit.MoreMenu(c, "更多操作", func(m *ui.Menu) { a.filesMenuItems(m, id) }).Disabled(exited)
}

func (a *App) filesPanel(c *ui.Context) {
	s := &a.files
	sess := a.remote()
	if sess == nil {
		s.closeFind()
		kit.EmptyState(c, "SFTP 仅支持远程会话", "切换到远程会话的标签页，或连接主机")
		return
	}
	id := sess.ID
	a.bringFiles(id)
	if s.session != id {
		s.closeFind()
	}
	exited := a.P.Exited(id) // the list is what it was when the connection ended
	kit.PanelToolbar(c).Children(func() {
		treeLabel := "隐藏目录树"
		if s.treeHidden {
			treeLabel = "显示目录树"
		}
		if kit.IconButton(c, treeLabel, "panel-left").Clicked() {
			s.treeHidden = !s.treeHidden
			a.report(a.P.SaveUIState("sftp-tree", fmt.Sprint(s.treeHidden)), "")
		}
		if kit.IconButtonTip(c, "后退", "后退", "arrow-left").Disabled(exited || s.session != id || len(s.back[id]) == 0).Clicked() {
			a.later(func() { a.step(id, -1) })
		}
		if kit.IconButtonTip(c, "前进", "前进", "arrow-right").Disabled(exited || s.session != id || len(s.forward[id]) == 0).Clicked() {
			a.later(func() { a.step(id, +1) })
		}
		if kit.IconButton(c, "上级目录", "up").Disabled(exited || s.session != id).Clicked() {
			up := path.Dir(s.path)
			a.later(func() { a.listFiles(id, up) })
		}
		a.pathBar(c, id)
		if s.session == id {
			ui.Row(c).Gap(8).Margin(0, 0, 0, 6).AlignItems(ui.Center).Children(func() {
				if len(s.clipboard.Paths) > 0 && kit.Ghost(c, "粘贴到当前目录", "").Clicked() {
					a.pasteRemoteClipboard(id)
				}
				a.removalStatus(c, id)
				if s.finding {
					s.findField(c)
				}
				if a.listSlow(c) {
					ui.Spinner(c).Label("正在读取目录").FontSize(kit.IconSide)
				} else {
					kit.Muted(c, filesCount(s)).SingleLine()
				}
			})
		}
	})
	if exited {
		kit.EdgeBanner(c, kit.ToneInfo, "连接已断开，文件操作不可用", kit.EdgeBelow, nil).Label("连接已断开的提示")
	}
	if s.session != id {
		if why, bad := s.failed[id]; bad {
			a.listError(c, id, why)
			return
		}
		kit.Loading(c, "")
		return
	}
	if s.treeHidden {
		s.tree(id).seen = "" // shown again, it scrolls to the folder again
		a.fileList(c, id)
	} else {
		ui.Split(c, &s.treeWidth, func() { a.dirTreeView(c, id) }, func() { a.fileList(c, id) }).SplitReset(200).Grow(1).FillWidth().MinHeight(0)
	}
}

// listSlow is whether the folder asked for is long in coming: a click on it must not look lost.
func (a *App) listSlow(c *ui.Context) bool {
	if a.files.waiting.IsZero() {
		return false
	}
	left := 300*time.Millisecond - a.now().Sub(a.files.waiting)
	if left > 0 {
		c.After(left)
	}
	return left <= 0
}

// filesCount is the tally at the end of the path row: how many entries are listed, or how many of them are
// selected; in a search, how many match of how many.
func filesCount(s *filesState) string {
	if s.finding {
		return fmt.Sprintf("%d / %d 项", len(s.entries), s.listable)
	}
	if n := s.selection.Len(); n > 0 {
		return fmt.Sprintf("已选 %d / %d 项", n, len(s.entries))
	}
	return fmt.Sprintf("%d 项", len(s.entries))
}

// followTip is what the follow button's tooltip says while the folder of session's terminal is not known: that
// the hook is on its way, or why there is none and what to do. It is "" when there is nothing to say. failed is
// whether the automatic hook could not be set up, which the button's color shows.
func (a *App) followTip(session string) (tip string, failed bool) {
	if a.P.SessionDir(session) != "" {
		return "", false
	}
	manual := "按 " + appShortcutLabel("K") + " 搜索「跟随终端目录」"
	switch {
	case a.Prefs.ShellIntegration == "off":
		return "目录跟踪已关闭，可在终端设置中开启", false
	case !a.Prefs.ShellAuto():
		return manual, false
	}
	e, done := a.files.hooks[session]
	switch {
	case !done:
		return "正在配置目录跟踪…", false
	case e == nil:
		return "", false // typed: the shell reports its folder at its next prompt
	case strings.Contains(e.Error(), "is not bash or zsh"):
		return "目录跟踪只支持 bash 和 zsh", true
	}
	reason, ok := humanize(e.Error())
	if !ok {
		reason = e.Error()
	}
	return "未能跟随目录，" + reason + "\n" + manual, true
}

// listError takes the pane when the first listing failed: which folder, why, and ways on: ask again, try
// another place (the root when the home folder failed, else home), or type a path.
func (a *App) listError(c *ui.Context, id, why string) {
	reason, detail, _ := strings.Cut(why, "\n")
	retry := orDefault(a.files.paths[id], ".")
	kit.LoadError(c, "无法读取目录 "+shownDir(retry), reason, detail, func() {
		if ui.Button(c, "重试").Clicked() {
			a.later(func() { a.listFiles(id, retry) })
		}
		if retry == "." {
			if ui.Button(c, "前往根目录 /").Clicked() {
				a.later(func() { a.listFiles(id, "/") })
			}
		} else if ui.Button(c, "回到主目录").Clicked() {
			a.later(func() { a.listFiles(id, ".") })
		}
		if kit.Ghost(c, "输入路径…", "").Clicked() {
			a.files.editingPath, a.files.pathInput = true, ""
		}
	})
}

// shownDir is a folder as the user reads it: ~ for the home folder SFTP starts in.
func shownDir(dir string) string {
	if dir == "" || dir == "." {
		return "~"
	}
	return dir
}

// fileList is the SFTP list of the folder shown: a drop uploads to it.
func (a *App) fileList(c *ui.Context, id string) {
	t := c.Theme()
	s := &a.files
	dead := a.P.Exited(id) // nothing can be done to a connection that ended: no menus, no drops
	zone := ui.Column(c).Grow(1).FillWidth().FillHeight().MinWidth(0).MinHeight(0)
	if !dead {
		zone.ContextMenu(func(m *ui.Menu) { a.filesMenuItems(m, id) })
		if dropped := zone.DroppedFiles(); dropped != nil {
			a.upload(id, s.path, dropped)
		}
	}
	if zone.FileDragOver() {
		zone.Border(2, t.Accent)
	}
	toList := s.toList
	s.toList = false
	zone.Children(func() {
		if len(s.entries) == 0 && s.listable > 0 {
			kit.NoMatch(c, "没有匹配的文件")
			return
		}
		if len(s.entries) == 0 {
			kit.EmptyState(c, "空目录", "拖入本地文件即可上传")
			return
		}
		if s.sort != s.sorted {
			s.sortEntries()
		}
		s.list.Sort = &s.sort
		s.list.Selected = &s.row
		s.list.Selection = &s.selection
		entries := s.entries // the table asks for rows until it is laid out, after later may have moved the list
		s.list.Key = func(i int) any { return entries[i].Path }
		s.list.Label = func(i int) string { return entries[i].Name }
		s.list.CellMenu = nil
		if !dead {
			s.list.CellMenu = func(m *ui.Menu, row, col int) {
				if row >= 0 && row < len(entries) {
					a.fileMenuItems(m, id, entries[row])
				}
			}
		}
		cols := []ui.TableColumn{{Title: "名称", ID: "name", Sortable: true}, {Title: "大小", ID: "size", Width: 72, Align: ui.End, Sortable: true}, {Title: "修改时间", ID: "modified", Width: 108, Sortable: true}, {Title: "权限", ID: "mode", Width: 112, MinWidth: 104}}
		table := ui.Table(c.Key("files-"+id), &s.list, cols, len(entries), func(row, col int) {
			f := entries[row]
			faint := kit.MutedOnRow(t, s.selection.Has(f.Path))
			switch col {
			case 0:
				if s.renaming == f.Path {
					a.renameCell(c, id, f)
					return
				}
				icon := "file"
				switch {
				case f.Broken:
					icon = "link"
				case f.Directory:
					icon = "folder"
				}
				label := "选择 " + f.Name
				if f.Directory {
					label = "打开 " + f.Name
				}
				ui.Row(c).Label(label).Gap(6).AlignItems(ui.Center).Tooltip(linkTooltip(f)).Children(func() {
					ui.Icon(c, kit.Icons[icon]).FontSize(kit.IconSide).TextColor(faint)
					ui.Text(c, f.Name).SingleLine()
					if f.Symlink { // where it leads, as the folder or file it is
						ui.Text(c, linkTail(f)).FontSize(kit.FontSmall).TextColor(faint).SingleLine()
					}
				})
			case 1:
				size := "—"
				if !f.Directory && !f.Broken {
					size = humanSize(f.Size)
				}
				ui.Text(c, size).Font("monospace").FontSize(kit.FontSmall).TextColor(faint).SingleLine() // figures line up
			case 2:
				when := ui.Text(c, shortTime(f.Modified)).Font("monospace").FontSize(kit.FontSmall).TextColor(faint).SingleLine()
				if !f.Modified.IsZero() {
					when.Tooltip(f.Modified.Format("2006-01-02 15:04:05"))
				}
			case 3:
				ui.Text(c, orDefault(f.Mode, "—")).Font("monospace").FontSize(kit.FontSmall).TextColor(faint).SingleLine()
			}
		}).Grow(1).FillWidth()
		if toList {
			table.Focus()
		}
		if s.renaming == "" { // a name being typed keeps its keys
			if table.Shortcut(ui.Cmd, ui.KeyF) {
				s.finding, s.toFind = true, true
			}
			if s.finding && table.Shortcut(0, ui.KeyEscape) {
				a.later(s.closeFind)
			}
		}
		if !dead {
			a.fileClipboardKeys(table, id)
			a.fileKeys(table, id)
		}
		if table.Submitted() && !dead && s.row >= 0 && s.row < len(s.entries) {
			f := s.entries[s.row]
			switch {
			case f.Broken:
				a.toast("链接「" + f.Name + "」已失效，目标不存在或无访问权限")
			case f.Directory:
				a.later(func() { a.listFiles(id, f.Path) })
			default:
				a.openEditor(id, f.Path)
			}
		}
	})
}

// linkTail is what follows a link's name in its row: where it points, and 失效 when nothing is there.
func linkTail(f sftpfs.Entry) string {
	tail := "→"
	if f.Target != "" {
		tail += " " + f.Target
	}
	if f.Broken {
		tail += "（失效）"
	}
	return tail
}

// linkTooltip is the tooltip of a link's row: where it leads. Other rows have none: the permissions have
// their own column.
func linkTooltip(f sftpfs.Entry) string {
	if !f.Symlink {
		return ""
	}
	tip := "链接指向 " + orDefault(f.Target, "未知位置")
	if f.Broken {
		tip += "（目标不存在或无访问权限）"
	}
	return tip
}

// pathBar shows the directory as breadcrumbs; a click jumps to a parent,
// and a double click (or the last segment) edits the path as text.
func (a *App) pathBar(c *ui.Context, id string) {
	s := &a.files
	t := c.Theme()
	if s.editingPath {
		in := ui.TextInput(c.Key("files-path"), &s.pathInput).Label("远程目录").Placeholder("输入路径，回车跳转").Grow(1).MinWidth(0).Height(28).FontSize(kit.FontSmall).AutoFocus().OnTextKey(escapeCancels(func() { s.editingPath = false }))
		if in.Submitted() {
			s.editingPath = false
			if dir := addressPath(s.pathInput); dir != "" {
				a.later(func() { a.listFiles(id, dir) })
			}
		}
		if in.FocusLeft() {
			s.editingPath = false
		}
		return
	}
	// The address bar: the folder's crumbs to click, in a box that takes a typed path where it has none.
	// Until this session's list is shown (it is on its way, or failed) the crumbs would be another
	// session's: the box names the folder asked for instead, and a typed path starts from it.
	listed := s.session == id
	dir, typed := s.path, s.path
	if !listed {
		dir, typed = shownDir(s.paths[id]), s.paths[id]
		if typed == "." {
			typed = ""
		}
	}
	box := ui.Row(c).Grow(1).MinWidth(0).Height(28).Padding(0, 2, 0, 4).AlignItems(ui.Center).Border(1, t.Border).Radius(c.Theme().Radius).Label("远程目录 " + dir)
	box.Children(func() {
		if listed {
			parts := crumbs(s.path)
			s.crumb = len(parts) - 1
			if ui.Breadcrumbs(c, parts, &s.crumb).Label("路径").MinWidth(0).Changed() {
				to := crumbPath(parts, s.crumb)
				a.later(func() { a.listFiles(id, to) })
			}
		} else {
			kit.Muted(c, dir).Padding(0, 6).SingleLine().MinWidth(0)
		}
		if ui.Row(c).Grow(1).MinWidth(16).Height(24).Cursor(ui.CursorText).Label("输入路径").Tooltip("点击输入路径").Clicked() {
			s.editingPath, s.pathInput = true, typed
		}
		// 历史目录: the folders this session listed lately, to go back to in one click.
		var others []string
		for _, p := range s.recent[id] {
			if p != s.path || !listed {
				others = append(others, p)
			}
		}
		kit.IconButton(c, "历史目录", "chevron-down").Size(22, 22).Disabled(len(others) == 0).PopoverMenuButton(func(m *ui.Menu) {
			for _, p := range others {
				if m.Item(p).Chosen() {
					a.later(func() { a.listFiles(id, p) })
				}
			}
		}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})
	})
	if box.DoubleClicked() {
		s.editingPath, s.pathInput = true, typed
	}
}

// addressPath is the folder a typed address names: trimmed, and ~ for the home folder, which SFTP
// resolves relative paths against.
func addressPath(typed string) string {
	p := strings.TrimSpace(typed)
	switch {
	case p == "~" || p == "~/":
		return "."
	case strings.HasPrefix(p, "~/"):
		return strings.TrimPrefix(p, "~/")
	}
	return p
}

func crumbs(dir string) []string {
	out := []string{"/"}
	for _, p := range strings.Split(strings.Trim(dir, "/"), "/") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
func crumbPath(parts []string, i int) string { return "/" + strings.Join(parts[1:i+1], "/") }

// pick asks the host for a native panel; without one (tests, browsers) it says so.
func (a *App) pick(o FilePick, done func([]string)) {
	if a.PickFiles == nil {
		a.toast("此环境不支持系统文件选择框")
		return
	}
	a.PickFiles(o, func(paths []string) {
		if len(paths) > 0 {
			done(paths)
		}
	})
}

// upload queues local files into folder dir of session id.
func (a *App) upload(id, dir string, locals []string) {
	var reqs []TransferRequest
	for _, local := range locals {
		reqs = append(reqs, TransferRequest{Session: id, Kind: "upload", Local: local, Remote: path.Join(dir, filepath.Base(local))})
	}
	a.queue(reqs...)
}

// downloadTo asks where to put files: a save panel for one file, a folder otherwise.
func (a *App) downloadTo(id string, files []sftpfs.Entry) {
	if len(files) == 1 && !files[0].Directory {
		f := files[0]
		a.pick(FilePick{Title: "下载到", DefaultPath: filepath.Join(a.Prefs.DownloadDir, f.Name), Save: true}, func(p []string) {
			a.download(id, files, func(sftpfs.Entry) string { return p[0] }, true)
		})
		return
	}
	a.pick(FilePick{Title: "下载到文件夹", DefaultPath: a.Prefs.DownloadDir, Directory: true}, func(p []string) {
		a.download(id, files, func(f sftpfs.Entry) string { return filepath.Join(p[0], f.Name) }, false)
	})
}

func humanSize(n int64) string {
	units := []string{"B", "K", "M", "G", "T"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	// Just under the next unit (1023.96K) rounds up to 1024.0 of this one: read it as 1.0 of the next.
	if s := fmt.Sprintf("%.1f", v); s == "1024.0" && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f%s", v, units[i])
}

// shortTime is a modified time for the list, one width down the column: 01-02 15:04 this year, today too,
// and the date alone for other years.
func shortTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	if at.Year() == time.Now().Year() {
		return at.Format("01-02 15:04")
	}
	return at.Format("2006-01-02")
}

// filesMenuItems is the ⋯ menu and the menu of the directory's blank area.
func (a *App) filesMenuItems(m *ui.Menu, id string) {
	s := &a.files
	listed, dir := s.session == id, s.path // until this session's list shows, dir is another one's
	if m.Item("上传文件…").Disabled(!listed).Chosen() {
		a.later(func() {
			a.pick(FilePick{Title: "上传文件", Multiple: true}, func(p []string) { a.upload(id, dir, p) })
		})
	}
	if m.Item("上传文件夹…").Disabled(!listed).Chosen() {
		a.later(func() {
			a.pick(FilePick{Title: "上传文件夹", Directory: true}, func(p []string) { a.upload(id, dir, p) })
		})
	}
	if m.Item("新建目录…").Disabled(!listed).Chosen() {
		a.later(func() { a.openFileDialog("mkdir", sftpfs.Entry{}) })
	}
	if m.Item("新建文件…").Disabled(!listed).Chosen() {
		a.later(func() { a.openFileDialog("create", sftpfs.Entry{}) })
	}
	if m.Item("粘贴").Disabled(!listed || len(s.clipboard.Paths) == 0).Chosen() {
		a.later(func() { a.pasteRemoteClipboard(id) })
	}
	m.Separator()
	if m.Item("在终端中 cd 到此处").Disabled(!listed).Chosen() {
		a.later(func() { a.cdInTerminal(id, dir) })
	}
	if m.Item("打开默认下载目录").Chosen() {
		a.report(a.P.OpenFolder(a.Prefs.DownloadDir), "")
	}
	if m.Item("前往默认远程目录").Chosen() {
		a.later(func() { a.listFiles(id, a.Prefs.UploadDir) })
	}
	if m.Item("刷新").Chosen() {
		a.later(func() { a.listFiles(id, orDefault(s.paths[id], ".")) })
	}
}

// renameCell edits a name in place: Return renames, Escape or leaving cancels.
func (a *App) renameCell(c *ui.Context, id string, f sftpfs.Entry) {
	s := &a.files
	in := ui.TextInput(c.Key("rename-"+f.Path), &s.renameTo).Label("重命名 " + f.Name).AutoFocus().Grow(1).Height(22).FontSize(kit.FontSmall).OnTextKey(escapeCancels(func() { s.renaming = "" }))
	if in.Submitted() {
		s.renaming = ""
		to := strings.TrimSpace(s.renameTo)
		switch {
		case to == "" || to == f.Name:
		case strings.Contains(to, "/"):
			a.fail(fmt.Errorf("名称不能包含 /"))
		default:
			a.P.FileAction(id, "rename", f.Path, path.Join(path.Dir(f.Path), to))
		}
	} else if in.FocusLeft() {
		s.renaming = ""
	}
}
func (a *App) cdInTerminal(id, dir string) {
	if e := safeTerminalPath(dir); e != nil {
		a.fail(e)
		return
	}
	a.report(a.P.Send(id, "cd -- "+shellQuote(dir)+"\r"), "")
	a.tabs.term.Focus()
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// safeTerminalPath refuses a folder with a control character: C0, DEL and C1 (U+0080–U+009F), and a raw byte
// 0x80–0x9F that is not UTF-8, which a terminal reading 8-bit controls takes as C1. Other bytes that are not
// UTF-8 (a Latin-1 name) are left to the shell's quoting.
func safeTerminalPath(s string) error {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsControl(r) || r == utf8.RuneError && size == 1 && s[i] >= 0x80 && s[i] <= 0x9f {
			return fmt.Errorf("路径包含控制字符，不能发送到终端")
		}
		i += size
	}
	return nil
}

func (a *App) fileMenuItems(m *ui.Menu, id string, f sftpfs.Entry) {
	switch {
	case f.Broken: // nothing to open or download: it can still be renamed and deleted
	case f.Directory:
		if m.Item("打开").Chosen() {
			a.later(func() { a.listFiles(id, f.Path) })
		}
	default:
		if m.Item("编辑").Chosen() {
			a.later(func() { a.openEditor(id, f.Path) })
		}
		if m.Item("远程编辑").Chosen() {
			a.later(func() { a.externalEdit(id, f.Path) })
		}
	}
	targets := a.selectedFiles(&f)
	label := "" // the menu of a row among others selected acts on them all
	if len(targets) > 1 {
		label = fmt.Sprintf("（%d 项）", len(targets))
	}
	if !f.Broken {
		if m.Item("下载到默认目录" + label).Chosen() {
			a.later(func() {
				a.download(id, targets, func(f sftpfs.Entry) string { return filepath.Join(a.Prefs.DownloadDir, f.Name) }, false)
			})
		}
		if m.Item("下载到…" + label).Chosen() {
			a.later(func() { a.downloadTo(id, targets) })
		}
	}
	m.Separator()
	if m.Item("复制").Chosen() {
		a.later(func() { a.setRemoteClipboard(id, &f, false) })
	}
	if m.Item("剪切").Chosen() {
		a.later(func() { a.setRemoteClipboard(id, &f, true) })
	}
	if m.Item("粘贴").Disabled(len(a.files.clipboard.Paths) == 0).Chosen() {
		a.later(func() { a.pasteRemoteClipboard(id) })
	}
	m.Separator()
	if !f.Broken && m.Item("修改权限…"+label).Chosen() { // a dead link has nothing to change: its own mode is fixed
		a.later(func() { a.openFileDialog("chmod", f) })
	}
	if m.Item("重命名").Chosen() {
		a.files.renaming, a.files.renameTo = f.Path, f.Name
	}
	if m.Item("复制路径").Chosen() {
		a.copy(f.Path, "路径")
	}
	if f.Directory && m.Item("在终端中 cd 到此处").Chosen() {
		a.later(func() { a.cdInTerminal(id, f.Path) })
	}
	if !f.Symlink && m.Item("发送到其他主机…").Chosen() {
		a.later(func() { a.openFileDialog("cross", f) })
	}
	m.Separator()
	if m.Item("删除…").Danger().Chosen() {
		a.later(func() { a.askRemove(id, a.selectedFiles(&f)) })
	}
}

// download queues files to the local path to gives each; a name that is not safe to write, and a link that
// leads nowhere, are skipped with a word.
func (a *App) download(id string, files []sftpfs.Entry, to func(sftpfs.Entry) string, overwrite bool) {
	var reqs []TransferRequest
	for _, f := range files {
		if err := model.ValidateDownloadName(f.Name); err != nil {
			a.fail(err)
			continue
		}
		if f.Broken {
			a.toast("链接「" + f.Name + "」已失效，无法下载")
			continue
		}
		reqs = append(reqs, TransferRequest{Session: id, Kind: "download", Remote: f.Path, Local: to(f), Overwrite: overwrite})
	}
	a.queue(reqs...)
}

// transferQueuedID is the one slot of the 已加入 toast: another batch replaces it.
const transferQueuedID = "transfer-queued"

// queue queues the transfers and says so once: a hundred files are one toast, not a hundred. A failure is
// shown once however many requests met it.
func (a *App) queue(reqs ...TransferRequest) {
	n, failed := 0, map[string]bool{}
	a.files.batches++
	batch := fmt.Sprint("transfer-exists-", a.files.batches)
	for _, req := range reqs {
		if id, e := a.P.QueueTransfer(req); e == nil {
			n++
			a.files.batch[id] = batch
			if spot, ok := landsIn(req); ok {
				a.files.landing[id] = spot
			}
			if end, ok := endOf(req); ok {
				a.files.ends[id] = end
			}
		} else if !failed[e.Error()] {
			failed[e.Error()] = true
			a.fail(e)
		}
	}
	if n > 0 {
		msg := fmt.Sprintf("已加入 %d 个传输", n)
		a.log(msg)
		a.addToast(ui.Toast{ID: transferQueuedID, Title: msg, Timeout: 3 * time.Second})
	}
}

func (a *App) openFileDialog(kind string, f sftpfs.Entry) {
	d := fileDialog{open: true, kind: kind, session: a.files.session, dir: a.files.path, entry: f}
	switch kind {
	case "cross":
		d.target = f.Path
	case "chmod":
		d.targets = slices.DeleteFunc(a.selectedFiles(&f), func(e sftpfs.Entry) bool { return e.Broken })
		// The boxes start from the files' mode when they share one. A link's own mode is not what it
		// changes (the server sets its target's), so a link starts blank.
		var mode uint32
		known := true
		for i, t := range d.targets {
			m, ok := modeOfLs(t.Mode)
			known = known && ok && !t.Symlink && (i == 0 || m == mode)
			mode = m
		}
		if known {
			d.setMode(mode)
		}
	}
	a.files.dialog = d
}
func (a *App) fileDialogView(c *ui.Context) {
	d := &a.files.dialog
	if !d.open {
		return
	}
	id := d.session
	if a.tabIndex(id) < 0 { // closed meanwhile
		d.open = false
		return
	}
	titles := map[string]string{"cross": "发送到其他主机", "mkdir": "新建目录", "create": "新建文件", "chmod": "修改权限"}
	title, many := titles[d.kind], d.kind == "chmod" && len(d.targets) > 1
	if many {
		title = fmt.Sprintf("修改 %d 项的权限", len(d.targets))
	}
	valid := strings.TrimSpace(d.text) != ""
	nameProblem := ""
	if strings.Contains(d.text, "/") {
		nameProblem, valid = "名称不能包含 /", false
	}
	if d.kind == "chmod" {
		_, valid = octalMode(d.text)
	}
	kit.FormDialog(c, &d.open, kit.DialogNarrow, title, func() {
		if d.entry.Name != "" && !many {
			kit.Muted(c, d.entry.Path)
		}
		var ok string
		submit := false
		ui.Form(c, func() {
			switch d.kind {
			case "cross":
				var ids, names []string
				for _, t := range a.Tabs {
					if !t.Local && t.ID != id {
						ids = append(ids, t.ID)
						names = append(names, a.tabTitle(t))
					}
				}
				kit.Pick(c, "目标会话", "（选择会话）", &d.text, ids, names)
				kit.Field(c, "目标路径", &d.target)
				kit.Toggle(c, "覆盖同名文件", &d.overwrite)
				ok = "发送"
			case "chmod":
				a.chmodFields(c, d, &submit)
				ok = "应用"
			default:
				ui.Field(c, "名称", func() { submit = ui.TextInput(c, &d.text).Label("名称").AutoFocus().Grow(1).Submitted() }).FillWidth().Error(nameProblem)
				ok = "创建"
			}
		}).FillWidth().Gap(kit.FormGap)
		// Enter in the name field, or ⌘S, does what the button does.
		if kit.DialogButtons(c, &d.open, "", ok, !valid) || (submit || c.Shortcut(ui.Cmd, ui.KeyS)) && valid {
			a.runFileDialog(id)
		}
	})
}

// chmodFields are the chmod dialog's boxes, read / write / execute for the owner, the group and others,
// and the same mode in octal: either one edits the other. submit is set by Enter in the octal field.
func (a *App) chmodFields(c *ui.Context, d *fileDialog, submit *bool) {
	ui.Field(c, "权限", func() {
		ui.Column(c).Gap(8).Children(func() {
			for r, who := range []string{"所有者", "用户组", "其他"} {
				ui.Row(c).Gap(16).AlignItems(ui.Center).Children(func() {
					ui.Text(c, who).FontSize(kit.FontSmall).Width(48)
					for k, what := range []string{"读", "写", "执行"} {
						i := r*3 + k
						if ui.Checkbox(c.Key(fmt.Sprint("mode-", i)), &d.bits[i], what).Label(who + " " + what).Changed() {
							d.boxesChanged()
						}
					}
				})
			}
		})
	}).FillWidth()
	problem := ""
	if _, ok := octalMode(d.text); !ok && strings.TrimSpace(d.text) != "" {
		problem = "请输入 3 到 4 位八进制数，如 644"
	}
	ui.Field(c, "八进制", func() {
		in := ui.TextInput(c, &d.text).Label("八进制").Placeholder("如 644").Font("monospace").Width(96).AutoFocus()
		if in.Changed() {
			if m, ok := octalMode(d.text); ok {
				d.setModeBoxes(m)
			}
		}
		*submit = in.Submitted()
	}).FillWidth().Error(problem)
}
func (a *App) runFileDialog(id string) {
	d := &a.files.dialog
	text := strings.TrimSpace(d.text)
	switch d.kind {
	case "cross":
		a.queue(TransferRequest{Session: id, TargetSession: text, Kind: "cross", Remote: d.entry.Path, Destination: d.target, Overwrite: d.overwrite})
	case "mkdir", "create":
		if strings.Contains(text, "/") { // the field says so and the button waits
			return
		}
		a.P.FileAction(id, d.kind, path.Join(d.dir, text), "")
	case "chmod":
		mode, ok := octalMode(text)
		if !ok {
			return
		}
		for _, t := range d.targets {
			a.P.FileAction(id, "chmod", t.Path, fmt.Sprintf("%o", mode))
		}
	}
	d.open = false
}

// The remote clipboard copies and moves files between directories and servers.

func (a *App) selectedFiles(fallback *sftpfs.Entry) []sftpfs.Entry {
	s := &a.files
	if fallback != nil && !s.selection.Has(fallback.Path) {
		return []sftpfs.Entry{*fallback}
	}
	var out []sftpfs.Entry
	for _, f := range s.entries {
		if s.selection.Has(f.Path) {
			out = append(out, f)
		}
	}
	if len(out) == 0 && fallback != nil {
		return []sftpfs.Entry{*fallback}
	}
	return out
}
func (a *App) setRemoteClipboard(id string, fallback *sftpfs.Entry, cut bool) {
	var paths []string
	for _, f := range a.selectedFiles(fallback) {
		if f.Symlink {
			a.toast("暂不支持复制符号链接")
			return
		}
		if err := model.ValidateDownloadName(f.Name); err != nil {
			a.fail(err)
			return
		}
		paths = append(paths, f.Path)
	}
	if len(paths) == 0 {
		a.toast("请先选择文件")
		return
	}
	a.files.clipboard = remoteClipboard{id, paths, cut}
	verb := "复制"
	if cut {
		verb = "剪切"
	}
	a.toast(fmt.Sprintf("已%s %d 项，可在其他目录或主机粘贴", verb, len(paths)))
}
func (a *App) pasteRemoteClipboard(id string) {
	clip := a.files.clipboard
	if len(clip.Paths) == 0 {
		a.toast("剪贴板为空")
		return
	}
	kind := "copy"
	if clip.Cut {
		kind = "move"
	}
	var reqs []TransferRequest
	for _, src := range clip.Paths {
		reqs = append(reqs, TransferRequest{Session: clip.Session, TargetSession: id, Kind: kind, Remote: src, Destination: path.Join(a.files.path, path.Base(src))})
	}
	a.queue(reqs...)
	// Keep the clipboard on failures; a completed cut then fails safely (source absent).
}

// fileKeys are the keys of the list: Delete (⌘⌫ on a Mac) asks to delete what is selected, F2 renames the
// row, Backspace goes up to the folder above. A name being typed keeps its keys.
func (a *App) fileKeys(e ui.Element, id string) {
	s := &a.files
	if s.renaming != "" {
		return
	}
	row := func() []sftpfs.Entry { // what is selected, or else the row the keyboard is on
		if got := a.selectedFiles(nil); len(got) > 0 {
			return got
		}
		if s.row >= 0 && s.row < len(s.entries) {
			return s.entries[s.row : s.row+1]
		}
		return nil
	}
	switch {
	case e.Shortcut(0, ui.KeyDelete), e.Shortcut(ui.Cmd, ui.KeyBackspace):
		if targets := slices.Clone(row()); len(targets) > 0 {
			a.later(func() { a.askRemove(id, targets) })
		}
	case e.Shortcut(0, ui.KeyF2):
		if s.row >= 0 && s.row < len(s.entries) {
			f := s.entries[s.row]
			s.renaming, s.renameTo = f.Path, f.Name
		} else if got := row(); len(got) == 1 {
			s.renaming, s.renameTo = got[0].Path, got[0].Name
		}
	case e.Shortcut(0, ui.KeyBackspace):
		if s.path != "/" {
			up := path.Dir(s.path)
			a.later(func() { a.listFiles(id, up) })
		}
	}
}
func (a *App) fileClipboardKeys(e ui.Element, id string) {
	if e.Shortcut(ui.Cmd, ui.KeyC) {
		a.setRemoteClipboard(id, nil, false)
	}
	if e.Shortcut(ui.Cmd, ui.KeyX) {
		a.setRemoteClipboard(id, nil, true)
	}
	if e.Shortcut(ui.Cmd, ui.KeyV) {
		a.pasteRemoteClipboard(id)
	}
}
