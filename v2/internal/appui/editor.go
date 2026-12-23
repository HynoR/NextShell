package appui

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/remoteedit"
)

// editorState holds the open remote documents. A document is a tab of the main window, or shows in an
// editor window (see remoteDocument.Window). Each owns an official editor State (undo, selections, folds, scroll).
type editorState struct {
	documents []*remoteDocument
	shown     string              // the document the main window's tab shows; "" while a terminal or a tool does
	closeSave map[string]bool     // closes when its save is acknowledged
	savingKey string              // the only document with a save in flight, which a refusal is about; "" when none or several
	saves     map[string]int      // saves in flight by document key, closed documents' too: a refusal may name no file
	refused   int                 // refusals not yet tied to a file: several files had a save in flight
	sent      map[string][]string // doc keys of the saves in flight by session and path, in the order sent: an ack counts off the key its save went under
	resultIn  Window              // where the last save or reload was asked for: a result that names no open file shows there
	windows   []*editorWin        // the editor windows, oldest first; one leaves the list as it closes
	lastOwn   Window              // the last id given to a window of one file; ids are not reused
}

// editorWin is an editor window: the shared one (EditorWindow), with a strip of the documents moved out
// of the main window, or one of its own for a single file.
type editorWin struct {
	id       Window
	shown    string // the document it shows
	popOut   bool   // it is to open, or come forward
	open     bool   // it is showing
	closeAll bool   // closing the shared one asks about its unsaved documents
	wake     func()
}

// remoteDocument follows its host, as a tool tab does: Host is the host's key, and it saves through
// whichever session of the host is connected (see docSession).
type remoteDocument struct {
	Key, Host, Session, Text, Source string
	Conn                             model.Connection // the host as opened, for its colour
	Document                         remoteedit.Document
	Code                             *editor.State
	Version                          uint64
	Window                           Window // where it shows: mainWindow (a tab), or an editor window
	closing                          bool   // asking before it closes
	reload                           bool   // asking before it is reloaded
	again                            bool   // asked to save while a save was in flight: saves again after it
	reloading, discard               string // the reload in flight (an editID; "" when none), and the text it was to discard
	conflict                         bool   // its save was refused: the remote file changed since it was opened
}

func documentKey(host, path string) string { return host + "\x00" + path }

// editID names a save or a reload by what it was sent with, which its answer repeats.
func editID(session, path string) string { return session + "\x00" + path }

func (s *editorState) document(key string) *remoteDocument {
	for _, d := range s.documents {
		if d.Key == key {
			return d
		}
	}
	return nil
}

// window is the editor window w, or nil once it closed.
func (s *editorState) window(w Window) *editorWin {
	for _, v := range s.windows {
		if v.id == w {
			return v
		}
	}
	return nil
}

// ensure is the editor window w, listed if it was not.
func (s *editorState) ensure(w Window) *editorWin {
	v := s.window(w)
	if v == nil {
		v = &editorWin{id: w}
		s.windows = append(s.windows, v)
	}
	return v
}

// drop forgets a window that closes, its wake with it.
func (s *editorState) drop(w Window) {
	s.windows = slices.DeleteFunc(s.windows, func(v *editorWin) bool { return v.id == w })
}

// showing is w, or the main window when w is an editor window that is not open.
func (s *editorState) showing(w Window) Window {
	if v := s.window(w); w.isEditor() && (v == nil || !v.open) {
		return mainWindow
	}
	return w
}

// wake draws the editor windows again: only the main window hears the platform.
func (s *editorState) wake() {
	for _, v := range s.windows {
		call(v.wake)
	}
}

// sync reads the buffer back; WriteTo (not String) keeps the buffer's CRLF.
func (d *remoteDocument) sync() {
	if d.Code == nil || d.Code.Buffer == nil || d.Code.Buffer.Version() == d.Version {
		return
	}
	var out bytes.Buffer
	d.Code.Buffer.WriteTo(&out)
	d.Text = out.String()
	d.Source = d.Text
	d.Version = d.Code.Buffer.Version()
}

// prepare makes the buffer match Text: a new one when Text changed behind it.
func (d *remoteDocument) prepare() {
	if d.Code == nil || d.Code.Buffer == nil || d.Source != d.Text {
		d.Code = &editor.State{Buffer: editor.NewBuffer(d.Text), Label: "远程文本"}
		d.Code.Buffer.SetLanguage(editor.LanguageFor(d.Document.Path))
		d.Source = d.Text
		d.Version = d.Code.Buffer.Version()
	}
}
func (d *remoteDocument) dirty() bool {
	d.sync()
	return d.Text != d.Document.Text
}

// openEditor shows the document if it is open, else asks for it; receiveDocument shows it then.
func (a *App) openEditor(session, remote string) {
	if d := a.editor.document(documentKey(a.hostKeyOf(session), remote)); d != nil {
		a.showDocument(d)
		return
	}
	a.P.OpenRemote(session, remote)
}

// externalEdit opens remote in the chosen editor, or the system's text editor, and lists it under 实时编辑.
func (a *App) externalEdit(session, remote string) {
	var args []string
	if a.Prefs.EditorCommand != "" { // the system's text editor takes none, and the settings hide them
		var err error
		if args, err = splitArgs(a.Prefs.EditorArgs); err != nil {
			a.fail(err)
			return
		}
	}
	a.P.ExternalEdit(session, remote, a.Prefs.EditorCommand, args)
	a.layout.rightOpen = true // its state shows in the activity bar
}

// splitArgs splits the arguments typed for the external editor at spaces. Single or double quotes
// keep spaces inside one argument; a backslash is no escape, so Windows paths stay as typed.
func splitArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	var quote rune
	started := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, started = r, true
		case unicode.IsSpace(r):
			if started {
				args, started = append(args, cur.String()), false
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, errors.New("外部编辑器参数引号未闭合")
	}
	if started {
		args = append(args, cur.String())
	}
	return args, nil
}

// saveLocalCopy writes d's text, with the edits not saved yet, to a file the user picks: the way out of a
// conflict that keeps the edits. It is no overwrite: the server's file is not touched.
func (a *App) saveLocalCopy(d *remoteDocument) {
	d.sync()
	text := d.Text
	a.pick(FilePick{Title: "另存本地副本", DefaultPath: filepath.Join(a.Prefs.DownloadDir, path.Base(d.Document.Path)), Save: true}, func(p []string) {
		a.inEditor(d.Window, func() { a.report(a.P.SaveLocalCopy(p[0], text), "已另存到 "+p[0]) })
	})
}

// hostSession is the host's connected session, else any session of it.
func (a *App) hostSession(host string) *Session {
	var found *Session
	for _, s := range a.Tabs {
		if !s.Local && hostKey(s) == host {
			if !a.P.Exited(s.ID) {
				return s
			}
			if found == nil {
				found = s
			}
		}
	}
	return found
}

// docSession is the session d saves and reloads through: its host's, which a reconnect replaced.
func (a *App) docSession(d *remoteDocument) string {
	if s := a.hostSession(d.Host); s != nil {
		d.Session = s.ID
	}
	return d.Session
}

// activeEditor is the document the main window's tab shows, or nil while a terminal or a tool shows.
// Like a tool tab it shows with its host's session active; a document whose host has none is shown anyway.
func (a *App) activeEditor() *remoteDocument {
	s := &a.editor
	if d := s.document(s.shown); d != nil && d.Window == mainWindow {
		if cur := a.current(); cur == nil || hostKey(cur) == d.Host || a.hostSession(d.Host) == nil {
			return d
		}
	}
	s.shown = ""
	return nil
}

// documentsIn are the documents that show in w.
func (a *App) documentsIn(w Window) []*remoteDocument {
	var out []*remoteDocument
	for _, d := range a.editor.documents {
		if d.Window == w {
			out = append(out, d)
		}
	}
	return out
}

// showDocument brings d forward: its tab, with its host's session, or its editor window.
func (a *App) showDocument(d *remoteDocument) {
	s := &a.editor
	if d.Window != mainWindow {
		v := s.ensure(d.Window)
		v.shown, v.popOut = d.Key, true
		return
	}
	if cur := a.current(); cur == nil || hostKey(cur) != d.Host {
		if sess := a.hostSession(d.Host); sess != nil {
			a.Active = a.tabIndex(sess.ID)
		}
	}
	a.monitor.tool = ""
	s.shown = d.Key
}

// focusEditor is the palette's 远程编辑器: the first document's tab, or the first window when none is a tab.
func (a *App) focusEditor() {
	if docs := append(a.documentsIn(mainWindow), a.editor.documents...); len(docs) > 0 {
		a.showDocument(docs[0])
	}
}

// ownWindows is whether files get an editor window each (设置 → 文件).
func (a *App) ownWindows() bool { return a.Prefs.EditorWindows && a.ShowEditor != nil }

// windowFor is the editor window a document goes to: a new one of its own, or the shared one.
func (a *App) windowFor() Window {
	if !a.ownWindows() {
		return EditorWindow
	}
	a.editor.lastOwn = max(a.editor.lastOwn, managerWindow) + 1
	return a.editor.lastOwn
}

// popOutDocument moves d to an editor window, keeping its state; the main window goes back to its terminal.
func (a *App) popOutDocument(d *remoteDocument) {
	d.Window = a.windowFor()
	if a.editor.shown == d.Key {
		a.editor.shown = ""
	}
	a.showDocument(d)
}

// popBackDocument moves d from its editor window back to a tab.
func (a *App) popBackDocument(d *remoteDocument) {
	d.Window = mainWindow
	a.showDocument(d)
	a.raiseMain()
}

// inEditor runs fn as if the editor window w were building, while it is open: what it toasts belongs to
// that window. For the main window, or a window that closed, fn just runs.
func (a *App) inEditor(w Window, fn func()) {
	if a.editor.showing(w) == mainWindow {
		fn()
		return
	}
	a.inWindow(w, fn)
}

// resultWindow is where the message of the editor's event e shows: with the file it names, else where the
// last save or reload was asked for.
func (a *App) resultWindow(e Event) Window {
	session, file := e.EditorSession, e.EditorPath
	if e.Editor != nil {
		session, file = e.Editor.Session, e.Editor.Document.Path
	}
	if d := a.editor.document(documentKey(a.hostKeyOf(session), file)); d != nil {
		return d.Window
	}
	return a.editor.resultIn
}

func (a *App) receiveDocument(r *EditorResult) {
	s := &a.editor
	host := a.hostKeyOf(r.Session)
	key := documentKey(host, r.Document.Path)
	id := editID(r.Session, r.Document.Path)
	if d := s.reloadOf(id); d != nil && !r.Saved {
		key = d.Key
	}
	if r.Saved { // acknowledged: a later refusal is not about this save
		if q := s.sent[id]; len(q) > 0 { // the key its save went under, though its tab closed since
			if s.sent[id] = q[1:]; len(q) == 1 {
				delete(s.sent, id)
			}
			if s.document(q[0]) != nil {
				key = q[0]
			}
			s.saveAcked(q[0])
		} else {
			s.saveAcked(key)
		}
	}
	d := s.document(key)
	fresh := d == nil
	if fresh {
		if len(s.documents) >= 32 {
			a.toast("最多同时打开 32 个远程文件")
			return
		}
		d = &remoteDocument{Key: key, Host: host, Session: r.Session, Document: r.Document, Text: r.Document.Text}
		if i := a.tabIndex(r.Session); i >= 0 {
			d.Conn = a.Tabs[i].Connection
		}
		if a.ownWindows() {
			d.Window = a.windowFor()
		}
		d.prepare()
		s.documents = append(s.documents, d)
	} else {
		d.Session = r.Session
		dirty := d.dirty()
		switch {
		case r.Saved:
			// The list shows the file's size and time: list its folder again when it is the one shown.
			if a.files.shows(fileSpot{r.Session, path.Dir(r.Document.Path)}) {
				a.refreshList()
			}
			d.Document = r.Document
			if d.Text == r.Document.Text && d.Code != nil {
				d.Code.Buffer.MarkSaved()
			}
		case dirty && (d.reloading == "" || d.Text != d.discard): // typed since the reload was asked for, too
			a.inEditor(d.Window, func() { a.toast("远程文件已变更，已保留本地未保存的修改") })
		default:
			d.Document = r.Document
			d.Text = r.Document.Text
		}
	}
	if !r.Saved {
		d.reloading, d.discard = "", ""
	}
	if d.conflict { // saved or reloaded since: the conflict is over, and so is the banner it opened
		d.conflict = false
		if r.Saved {
			d.reload = false
		}
	}
	if r.Saved && d.again {
		d.again = false
		if d.dirty() { // closeSave waits for this one
			a.saveDocument(d)
			return
		}
	}
	if r.Saved && s.closeSave[key] {
		delete(s.closeSave, key)
		if !d.dirty() { // typing since the save asked keeps it open
			s.removeDocument(key)
			return
		}
	}
	// Save acknowledgements never steal focus from another document.
	if fresh || !r.Saved {
		a.showDocument(d)
	}
}

func (a *App) requestDocumentClose(key string) {
	s := &a.editor
	if d := s.document(key); d != nil {
		if d.dirty() {
			d.closing = true
		} else {
			s.removeDocument(key)
		}
	}
}
func (s *editorState) removeDocument(key string) {
	s.documents = slices.DeleteFunc(s.documents, func(d *remoteDocument) bool { return d.Key == key })
	delete(s.closeSave, key)
	for _, k := range s.pointers() {
		if *k == key {
			*k = ""
		}
	}
	s.wake() // a window left empty closes itself
}

// pointers are the places that name a document by its key.
func (s *editorState) pointers() []*string {
	out := []*string{&s.shown, &s.savingKey}
	for _, v := range s.windows {
		out = append(out, &v.shown)
	}
	return out
}

// dropDocuments closes the documents whose host has no session left, as the tool tabs go; unsaved ones
// stay, so an agent closing a session never costs the user an edit.
func (a *App) dropDocuments() {
	for _, d := range slices.Clone(a.editor.documents) {
		if a.hostSession(d.Host) == nil && !d.dirty() {
			a.editor.removeDocument(d.Key)
		}
	}
}

// dirtyWith lists the unsaved documents that closing the session tabs ids leaves without a session.
func (a *App) dirtyWith(ids []string) []*remoteDocument {
	gone := map[string]bool{}
	for _, id := range ids {
		if i := a.tabIndex(id); i >= 0 && !a.Tabs[i].Local {
			gone[hostKey(a.Tabs[i])] = true
		}
	}
	for _, s := range a.Tabs {
		if !s.Local && !slices.Contains(ids, s.ID) {
			delete(gone, hostKey(s))
		}
	}
	var out []*remoteDocument
	for _, d := range a.editor.documents {
		if gone[d.Host] && d.dirty() {
			out = append(out, d)
		}
	}
	return out
}

// rehome gives the documents of the session old to its replacement next: a reconnect of a host with
// no saved connection is a session with a new ID, hence a new host key.
func (a *App) rehome(old, next *Session) {
	s := &a.editor
	for _, d := range s.documents {
		if d.Host != hostKey(old) {
			continue
		}
		from := d.Key
		d.Session, d.Host = next.ID, hostKey(next)
		d.Key = documentKey(d.Host, d.Document.Path)
		for _, k := range s.pointers() {
			if *k == from {
				*k = d.Key
			}
		}
		if n, ok := s.saves[from]; ok {
			delete(s.saves, from)
			s.saves[d.Key] += n
			for _, q := range s.sent { // an ack of a save sent before counts off under the new key
				for i := range q {
					if q[i] == from {
						q[i] = d.Key
					}
				}
			}
		}
	}
}

// DirtyDocumentCount is the number of remote documents with unsaved changes.
func (a *App) DirtyDocumentCount() int {
	n := 0
	for _, d := range a.editor.documents {
		if d.dirty() {
			n++
		}
	}
	return n
}

// saveDocument uploads d, which checks that the remote file did not change since it was opened.
func (a *App) saveDocument(d *remoteDocument) {
	d.sync()
	session := a.docSession(d)
	if a.tabIndex(session) < 0 {
		delete(a.editor.closeSave, d.Key) // not sent: a later save does not close it by surprise
		a.toast("连接已断开，请重新连接后再保存")
		return
	}
	if d.reloading != "" {
		delete(a.editor.closeSave, d.Key)
		a.toast("正在重新载入，未保存")
		return
	}
	if a.editor.saves[d.Key] > 0 { // its answer brings the hash the next save has to go with
		d.again = true
		return
	}
	a.editor.resultIn = d.Window
	a.editor.saveSent(session, d.Document.Path, d.Key)
	a.P.SaveRemote(session, d.Document, d.Text)
}

// saveSent counts a save of the document key in flight, sent through session for path.
func (s *editorState) saveSent(session, path, key string) {
	if s.saves == nil {
		s.saves = map[string]int{}
	}
	if s.sent == nil {
		s.sent = map[string][]string{}
	}
	s.saves[key]++
	id := editID(session, path)
	s.sent[id] = append(s.sent[id], key)
	s.aim()
}

// saveAcked counts off an acknowledged save of key.
func (s *editorState) saveAcked(key string) {
	if s.saves[key] > 0 {
		if s.saves[key]--; s.saves[key] == 0 {
			delete(s.saves, key)
		}
	}
	s.settle()
}

// reloadOf is the document that waits for the reload id.
func (s *editorState) reloadOf(id string) *remoteDocument {
	for _, d := range s.documents {
		if d.reloading == id {
			return d
		}
	}
	return nil
}

// reloadFailed takes a failure of the editor that is a reload's: the text stays as it is.
func (s *editorState) reloadFailed(e Event) bool {
	d := s.reloadOf(editID(e.EditorSession, e.EditorPath))
	if d != nil {
		d.reloading, d.discard = "", ""
	}
	return d != nil
}

// saveRefused takes a failure of the editor and returns the document it is about: the one of the file it
// names, or, when it names none, the only one with a save in flight; that one's save no longer closes it.
// With several in flight an unnamed failure waits until the acknowledgements tell which ones failed (see
// settle). A close-on-save whose save is not in flight (it was never sent) is dropped either way, so
// nothing closes later by surprise.
func (s *editorState) saveRefused(e Event) string {
	key := ""
	named := s.sent[editID(e.EditorSession, e.EditorPath)]
	switch {
	case e.EditorPath != "" && len(named) == 0: // no save's: a reload whose document closed
	case len(named) > 0, len(s.saves) == 1 && s.refused == 0:
		for k := range s.saves {
			key = k
		}
		if len(named) > 0 {
			key = named[0]
		}
		if s.saves[key]--; s.saves[key] == 0 {
			delete(s.saves, key)
		}
		for id, q := range s.sent { // its save is answered: no ack is to count it off
			if i := slices.Index(q, key); i >= 0 {
				if s.sent[id] = slices.Delete(q, i, i+1); len(s.sent[id]) == 0 {
					delete(s.sent, id)
				}
				break
			}
		}
		delete(s.closeSave, key)
		if d := s.document(key); d != nil {
			d.again = false
		}
	case len(s.saves) > 0: // several files, or one waiting refusal already: which save failed is not known yet
		s.refused++
	}
	for k := range s.closeSave {
		if s.saves[k] == 0 {
			delete(s.closeSave, k)
		}
	}
	s.settle()
	return key
}

// settle ties the refusals waiting to the saves still in flight once there are no more of those than
// of these: each failed, so each document stays open.
func (s *editorState) settle() {
	n := 0
	for _, c := range s.saves {
		n += c
	}
	if s.refused > 0 && s.refused >= n {
		for k := range s.saves {
			delete(s.closeSave, k)
			if d := s.document(k); d != nil {
				d.again = false
			}
		}
		clear(s.saves)
		s.refused = 0
	}
	if len(s.saves) == 0 {
		clear(s.sent)
	}
	s.aim()
}

// aim points savingKey at the document a refusal would be about: the only one with a save in flight.
func (s *editorState) aim() {
	s.savingKey = ""
	if len(s.saves) == 1 && s.refused == 0 {
		for k := range s.saves {
			if s.document(k) != nil {
				s.savingKey = k
			}
		}
	}
}

// editorDialogs opens the editor windows that documents went to, and asks before a document of the main
// window closes.
func (a *App) editorDialogs(c *ui.Context) {
	for _, v := range slices.Clone(a.editor.windows) {
		if v.popOut && a.ShowEditor != nil {
			v.popOut, v.open = false, true
			a.ShowEditor(v.id)
		}
	}
	a.documentCloseDialog(c, mainWindow)
}

// EditorTitle is the title of the editor window w: the shared one's is fixed, a file's own window names the
// file and its host, by the full path when another open file would read the same. "" once its file closed.
func (a *App) EditorTitle(w Window) string {
	if w == EditorWindow {
		return "远程编辑器"
	}
	docs := a.documentsIn(w)
	if len(docs) == 0 {
		return ""
	}
	d := docs[0]
	name := a.docTitle(d)
	for _, o := range a.editor.documents {
		if o != d && docHostName(o) == docHostName(d) && a.docTitle(o) == name {
			name = d.Document.Path
		}
	}
	return name + " — " + docHostName(d)
}

// EditorView is the view of the editor window w: the documents moved out of the main window, or the one
// file the window is for.
func (a *App) EditorView(w Window) func(*ui.Context) {
	return func(c *ui.Context) { a.editorView(c, w) }
}

func (a *App) editorView(c *ui.Context, w Window) {
	s := &a.editor
	a.view = w
	defer func() { a.view = mainWindow }()
	a.theme(c)
	win := s.window(w) // nil before a document goes to it, and in its last frames
	if win != nil {
		win.wake = c.Services().Invalidate
	}
	t := c.Theme()
	docs := a.documentsIn(w)
	var shown *remoteDocument
	if len(docs) > 0 {
		shown = docs[0]
		if win != nil {
			if d := s.document(win.shown); d != nil && d.Window == w {
				shown = d
			}
		}
	}
	ui.Column(c).Fill().Background(a.content(t)).Children(func() {
		// The window's title strip, under its controls: the shared window's is its strip of tabs, on the
		// frame as the main window's; a file's own window names the file.
		bar := kit.WindowBar(c, a.frame(t))
		switch {
		case shown == nil:
		case w == EditorWindow:
			bar.AlignItems(ui.End).BorderWidth(0).Draw(kit.StripRule(t)).Children(func() { a.documentTabs(c, docs, shown) })
		default:
			bar.Children(func() {
				ui.Spacer(c).Grow(1).Basis(0)
				kit.HostBar(c, a.hostColor(shown.Conn))
				ui.Text(c, a.EditorTitle(w)).FontSize(kit.FontSmall).Bold().SingleLine().MinWidth(0)
				ui.Spacer(c).Grow(1).Basis(0)
			})
		}
		if shown == nil {
			kit.EmptyState(c, "暂无打开的远程文件", "在 SFTP 面板中双击文件即可打开")
			return
		}
		ui.Column(c).Grow(1).FillWidth().MinHeight(0).Children(func() { a.editorBody(c, shown) })
	})
	if shown == nil && win != nil && win.open && a.HideEditor != nil {
		s.drop(w)
		a.HideEditor(w)
	}
	a.documentCloseDialog(c, w)
	if win != nil && win.closeAll {
		open := true
		var names []string
		var dirty []*remoteDocument
		for _, d := range docs {
			if d.dirty() {
				names = append(names, a.docTitle(d))
				dirty = append(dirty, d)
			}
		}
		// 全部保存 has the focus, as 保存 has when one file closes: Enter loses nothing. The question is
		// that dialog's too; one file is named by its path, as there, not as a list of one.
		msg := fmt.Sprintf("%d 个文件的修改尚未保存，是否保存更改？\n%s", len(names), listNames(names, 5))
		if len(dirty) == 1 {
			msg = dirty[0].Document.Path + "\n修改尚未保存，是否保存更改？"
		}
		switch kit.Alert(c, &open, "关闭编辑器？", msg, kit.AlertButton{Label: "取消"}, kit.AlertButton{Label: "全部不保存", Risk: true}, kit.AlertButton{Label: "全部保存", Primary: true, Focus: true}) {
		case 1:
			a.discardWindow(w)
		case 2:
			a.saveWindow(w)
		}
		if !open {
			win.closeAll = false
		}
	}
	a.detailView(c, w)
	a.runActions(c)
	a.flushToasts(c, w)
	a.wake()
}

// EditorMayClose guards closing the editor window w: with unsaved documents in it, it asks in the window
// and returns false; otherwise it lets them go. The documents of other windows and in tabs stay. Once the
// user confirmed quitting without saving, no window asks again.
func (a *App) EditorMayClose(w Window) bool {
	if a.ExitConfirmed {
		return true
	}
	for _, d := range a.documentsIn(w) {
		if d.dirty() {
			if w == EditorWindow {
				a.editor.ensure(w).closeAll = true
			} else {
				d.closing = true // one file: the question a tab's close asks
			}
			return false
		}
	}
	a.discardWindow(w)
	a.editor.drop(w)
	return true
}

// saveWindow saves the documents of the editor window w and closes each as its save is acknowledged;
// the clean ones close now. The window hides once the last is gone. A failed save or a conflict keeps
// its document, and the window, open; one whose host has no session stays too, unsaved, and says so.
func (a *App) saveWindow(w Window) {
	s := &a.editor
	offline := 0
	for _, d := range a.documentsIn(w) {
		key := d.Key
		switch {
		case !d.dirty():
			a.later(func() { s.removeDocument(key) })
		case a.tabIndex(a.docSession(d)) < 0:
			offline++
		default:
			if s.closeSave == nil {
				s.closeSave = map[string]bool{}
			}
			s.closeSave[key] = true
			a.saveDocument(d)
		}
	}
	// With several saves in flight a refusal does not say which file it is about: no banner guesses (see
	// saveRefused), the toast says it.
	if offline > 0 {
		a.toast(fmt.Sprintf("%d 个文件的连接已断开，未保存", offline))
	}
}

// discardWindow closes the documents of the editor window w, saved or not.
func (a *App) discardWindow(w Window) {
	for _, d := range a.documentsIn(w) {
		a.editor.removeDocument(d.Key)
	}
}

// editorTab is the main window's centre while a document's tab shows.
func (a *App) editorTab(c *ui.Context, d *remoteDocument) {
	ui.Column(c).Fill().MinWidth(0).MinHeight(0).Background(a.content(c.Theme())).Children(func() { a.editorBody(c, d) })
}

func (a *App) editorBody(c *ui.Context, d *remoteDocument) {
	t := c.Theme()
	kit.PanelToolbar(c).Children(func() {
		// Which host the file is on, as its tab marks it: the same path on two hosts is two files. The bar
		// leads and the dot follows, in the tabs' order.
		kit.HostBar(c, a.hostColor(d.Conn))
		ui.Text(c, docHostName(d)).SingleLine().Bold().FontSize(kit.FontSmall).MaxWidth(200).Shrink(0)
		if d.dirty() {
			dot := kit.DirtyDot(c)
			if d.Window == mainWindow || d.Window == EditorWindow {
				dot.Label("") // the tab says it
			}
		}
		ui.Text(c, d.Document.Path).SingleLine().Grow(1).MinWidth(0).TextColor(t.TextMuted)
		if ui.Button(c, "重新载入").Clicked() {
			d.reload = true
		}
		if ui.Button(c, "用外部编辑器打开").Clicked() {
			if d.dirty() {
				a.toast("请先保存或放弃修改")
			} else {
				a.externalEdit(a.docSession(d), d.Document.Path)
			}
		}
		switch {
		case d.Window != mainWindow:
			if ui.Button(c, "回到主窗口").Clicked() {
				a.later(func() { a.popBackDocument(d) })
			}
		case a.ShowEditor != nil:
			if ui.Button(c, "在新窗口打开").Clicked() {
				a.later(func() { a.popOutDocument(d) })
			}
		}
		if ui.PrimaryButton(c, "保存").Disabled(d.reloading != "").KeyShortcuts(ui.Cmd, ui.KeyS).Clicked() || c.Shortcut(ui.Cmd, ui.KeyS) {
			a.saveDocument(d)
		}
	})
	if d.reload {
		// A warning strip under the toolbar: what happened (a refused save opens it by itself), and the
		// way out that loses the edits in red.
		msg := "重新载入会丢弃未保存的修改"
		if d.conflict {
			msg = "远程文件已在别处修改，当前修改无法直接保存，" + msg
		}
		kit.EdgeBanner(c, kit.ToneWarning, msg, kit.EdgeBelow, func() {
			if kit.Ghost(c, "取消", "").Clicked() {
				d.reload, d.conflict = false, false
			}
			if ui.Button(c, "另存本地副本…").Clicked() {
				a.saveLocalCopy(d)
			}
			if kit.DangerButton(c, "丢弃并重新载入").Disabled(a.editor.saves[d.Key] > 0).Clicked() {
				d.sync()
				session := a.docSession(d)
				d.reloading, d.discard = editID(session, d.Document.Path), d.Text // the text stays until the answer
				a.editor.resultIn = d.Window
				a.P.ReloadRemote(session, d.Document.Path)
				d.reload, d.conflict = false, false
			}
		}).Label("重新载入确认")
	}
	d.prepare()
	editor.View(c.Key(d.Key), d.Code).Grow(1).FillWidth().AutoFocus().Border(1, t.Border).BorderWidth(1, 0, 1, 0)
	d.sync()
	// The status bar: where the caret is, and what the file is written in.
	p := d.Code.CursorPos()
	col := p.Col
	if line := d.Code.Buffer.Line(p.Line); col <= len(line) {
		col = utf8.RuneCountInString(line[:col]) // Col counts bytes; a column is a character
	}
	eol := "LF"
	if d.Code.Buffer.LineEnding() == "\r\n" {
		eol = "CRLF"
	}
	lang := docLanguageName(d.Document.Path, d.Code.Buffer.Language())
	ui.Row(c).FillWidth().Padding(4, 12).Gap(12).Children(func() {
		kit.Muted(c, fmt.Sprintf("行 %d，列 %d", p.Line+1, col+1)).SingleLine()
		ui.Spacer(c).Grow(1)
		kit.Muted(c, eol+" · UTF-8 · "+lang).SingleLine()
	})
}

// docLanguageName is the language the status bar names for a file. MyGo borrows TOML's highlighter for
// ini-like configs (.conf, .ini, .cfg, .gitconfig…): those are named as config files, not as TOML.
func docLanguageName(file string, l *editor.Language) string {
	if l == nil || l.Name == "" {
		return "纯文本"
	}
	if l.Name != "TOML" {
		return l.Name
	}
	base := path.Base(strings.ReplaceAll(file, "\\", "/"))
	switch ext := strings.ToLower(path.Ext(base)); {
	case ext == ".toml" || base == "Cargo.lock":
		return "TOML"
	case ext == ".ini":
		return "INI"
	case ext == ".properties":
		return "Properties"
	}
	return "配置文件"
}

// docHostName names the host a document is on: its saved name, else its address.
func docHostName(d *remoteDocument) string {
	return orDefault(d.Conn.Name, orDefault(d.Conn.Host, d.Host))
}

// docTitle is the name on a document's tab: the file's, with its folder when another tab has the same name.
func (a *App) docTitle(d *remoteDocument) string {
	name := path.Base(d.Document.Path)
	for _, o := range a.editor.documents {
		if o != d && path.Base(o.Document.Path) == name {
			return path.Base(path.Dir(d.Document.Path)) + "/" + name
		}
	}
	return name
}

// editorTabs are the document tabs of the strip, after the sessions' and the tools'; first is the index of the first.
func (a *App) editorTabs(c *ui.Context, tabs ui.TabsParts, first int) {
	shown := a.activeEditor()
	for n, d := range a.documentsIn(mainWindow) {
		on := d == shown
		title := a.docTitle(d)
		dirty := d.dirty()
		tab := tabs.Tab(first + n).Label(title).SnapAlignY(ui.Start)
		if a.tabs.reveal == "doc:"+d.Key {
			tab.ScrollIntoView()
		}
		if a.middleClicked(tab, "doc:"+d.Key) {
			a.later(func() { a.requestDocumentClose(d.Key) })
		}
		tab.ContextMenu(func(m *ui.Menu) {
			if m.Item("保存").Disabled(!dirty).Chosen() {
				a.later(func() { a.saveDocument(d) })
			}
			if a.ShowEditor != nil && m.Item("在新窗口打开").Chosen() {
				a.later(func() { a.popOutDocument(d) })
			}
			m.Separator()
			if m.Item("关闭").Chosen() {
				a.later(func() { a.requestDocumentClose(d.Key) })
			}
		})
		a.documentTab(c, tab, d, on)
	}
}

// documentTab draws tab, a document's tab in the main window's strip or the editor window's, the one way:
// its host's bar, the file icon, its name, and the close button, which shows the unsaved dot until the
// pointer is over the tab.
func (a *App) documentTab(c *ui.Context, tab ui.Element, d *remoteDocument, on bool) {
	t := c.Theme()
	title := a.docTitle(d)
	dirty := d.dirty()
	kit.Tab(t, tab, on, a.content(t)).Tooltip(d.Document.Path + "\n" + docHostName(d))
	tab.Children(func() {
		color := t.TextMuted
		if on {
			color = t.Text
		}
		kit.HostBar(c, a.hostColor(d.Conn))
		ui.Icon(c, kit.Icons["file"]).FontSize(kit.IconTiny).TextColor(color)
		kit.TabText(c, t, title, on)
		x := kit.MiniButton(c, "关闭标签页 "+title, "关闭标签页")
		hover := tab.Hovered() || x.Hovered()
		x.Children(func() {
			if dirty && !hover { // the unsaved dot gives way to the × the pointer is after
				kit.DirtyDot(c)
			} else {
				ui.Icon(c, kit.Icons["close"]).FontSize(kit.IconTiny).TextColor(t.TextMuted)
			}
		})
		if x.Clicked() {
			a.later(func() { a.requestDocumentClose(d.Key) })
		}
	})
}

// documentTabs is the strip of the shared editor window, over the documents moved to it.
func (a *App) documentTabs(c *ui.Context, docs []*remoteDocument, shown *remoteDocument) {
	selected := slices.Index(docs, shown)
	ui.ScrollHorizontal(c).Height(kit.StripH).Grow(1).MinWidth(0).Children(func() {
		tabs := ui.TabsBase(c.Key("remote-documents"), &selected, len(docs))
		kit.TabStrip(tabs.List).Children(func() {
			for i, d := range docs {
				a.documentTab(c, tabs.Tab(i).Label("文档 "+docHostName(d)+" "+d.Document.Path), d, d == shown)
			}
		})
	})
	if docs[selected] != shown {
		a.editor.ensure(EditorWindow).shown = docs[selected].Key
	}
}

// documentCloseDialog asks before closing an unsaved document, in the window that shows it.
func (a *App) documentCloseDialog(c *ui.Context, w Window) {
	s := &a.editor
	docs := a.documentsIn(w)
	i := slices.IndexFunc(docs, func(d *remoteDocument) bool { return d.closing })
	if i < 0 {
		return
	}
	d := docs[i]
	open := true
	// 保存 has the focus: Enter saves, and a failed save or a conflict leaves the file open; nothing is lost.
	switch kit.Alert(c, &open, "关闭未保存的文件？", d.Document.Path+"\n修改尚未保存，是否保存更改？", kit.AlertButton{Label: "取消"}, kit.AlertButton{Label: "不保存", Risk: true}, kit.AlertButton{Label: "保存", Primary: true, Focus: true}) {
	case 1:
		key := d.Key
		a.later(func() { s.removeDocument(key) })
	case 2:
		if s.closeSave == nil {
			s.closeSave = map[string]bool{}
		}
		s.closeSave[d.Key] = true
		a.saveDocument(d)
	}
	if !open {
		d.closing = false
	}
}
