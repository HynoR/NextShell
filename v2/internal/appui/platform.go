// Package appui is native presentation only. All system interaction is injected.
package appui

import (
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sftpfs"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/transfer"
	"time"
)

type Session struct {
	ManualTitle bool
	Replaces    string
	ID, Title   string
	Terminal    *terminal.Terminal
	Connection  model.Connection
	Local       bool
	ByAgent     bool // an MCP client opened it: it joins the strip in the background, with a badge
}

// AgentNotice reports an agent call that changes something (Pending: it waits for the user's decision).
type AgentNotice struct {
	Tool    string
	Pending bool
}

// Prompt asks the user something during a connection. Kind selects the dialog:
// "" (server questions), PromptPassword, PromptHostKey or PromptHostKeyChanged.
// A nil answer cancels; Remember and TrustRest are set before answering and read after.
type Prompt struct {
	Kind, Host                  string
	Fingerprint, OldFingerprint string
	CanRemember, Remember       bool
	ByAgent                     bool // an agent's session_open caused it: the dialog says so
	Many                        bool // its host is one of ConnectMany's or ReconnectMany's
	// TrustRest answers a first-seen key of those with 全部信任: the other hosts in flight pin theirs
	// without asking, a changed key still asks.
	TrustRest bool
	Title     string
	Message   string // the server's instruction, under the host
	Questions []string
	Echo      []bool
	Answers   chan []string
	Done      <-chan struct{}
}

const (
	PromptPassword       = "password"
	PromptHostKey        = "host-key"
	PromptHostKeyChanged = "host-key-changed"
)

type DiagnosticResult struct{ ID, Kind, Text string }

// UpdateResult answers Platform.CheckUpdate: the newer release ("2.0.0-rc11"), "" for none, or why that is unknown.
type UpdateResult struct{ Version, Err string }
type Event struct {
	Link                 string
	Diagnostic           *DiagnosticResult
	Update               *UpdateResult
	FocusID, WorkspaceID string
	Handover             bool         // FocusID came from an agent's session_focus: select it and, rarely, raise the window
	CloseID              string       // an agent closed this session: drop its tab
	Agent                *AgentNotice // an agent call changed (or wants to change) something
	SyncCert             *SyncCert    // what a sync server's certificate is, read for pinning
	Files                *FileListing
	FilesFailed          *FileFailure // a listing that could not be read
	Removal              *RemovalCount
	Editor               *EditorResult
	Monitor              *MonitorResult
	Import               *ImportPreview
	Imported             string   // one of the hosts just imported, to show where they went
	NeedLogin            []string // hosts just imported that cannot log in yet: no password, or a key to choose
	ShellHook            *ShellHookResult
	Session              *Session
	Failed               string // ID of the saved connection whose connect failed
	Reconnect            string // ID of the ended session whose reconnect failed; set with Message, also for an unsaved host
	Host                 string // the name of the connection whose connect failed, for the toast; set with Message
	AuthFailed           bool   // Failed was refused its login (or has no key): the user may fix it and retry
	Message              string
	Synced               bool // background sync changed the data: reload it
	// Moved maps the old ID of each record that moved between scopes to its new one, at a sign-out.
	Moved     map[string]string
	ForEditor bool // Message answers an action of the remote editor, so it belongs in that window
	// EditorSession and EditorPath name the file a ForEditor failure is about, so it shows in that file's window.
	EditorSession, EditorPath string
	ForImport                 bool // Message is why an import preview or import failed: the import dialog says it
	Prompt                    *Prompt
	// Note is a line for 最近操作 alone, no toast, with NoteDetail shown on request.
	Note, NoteDetail string
}

// ShellHookResult is how the platform's automatic shell integration ended for a session: the line typed
// (Err nil), or why it left the session alone. The platform does the work itself: see
// Preferences.ShellIntegration.
type ShellHookResult struct {
	Session string
	Err     error
}
type Snapshot struct {
	Commands    []model.Command
	Connections []model.Connection
	Folders     []model.Folder
	Keys        []model.Key
	Proxies     []model.Proxy
	Credentials []model.Credential
	History     []string
	Passwords   map[string]bool     // the hosts, proxies and credentials with a password saved, as "connection:ID"
	Spaces      []storage.SyncSpace // the sync spaces on this device; their records carry the space ID as scope
}
type Platform interface {
	Snapshot() (Snapshot, error)
	Preferences() model.Preferences
	SavePreferences(model.Preferences) error
	// ImportBackground copies the picture at src into the app's data folder and returns the copy's file name
	// and the picture; a refusal's message is meant for the user. BackgroundPicture reads a copy back, and
	// RemoveBackground deletes one that may already be gone.
	ImportBackground(src string) (string, *ui.Bitmap, error)
	BackgroundPicture(name string) (*ui.Bitmap, error)
	RemoveBackground(name string)
	SaveConnection(model.Connection, *string) error
	// SaveConnections saves hosts, with one password for them all or nil to keep each its own, and
	// DeleteConnections deletes hosts for good: all or none.
	SaveConnections([]model.Connection, *string) error
	DeleteConnections(ids []string) error
	SaveFolder(model.Folder) error
	// MoveItems puts hosts and folders (by ID, all of one scope) into folder into, "" for the top: all or none.
	MoveItems(hosts, folders []string, into string) error
	// DeleteFolders deletes folders with those inside them; the hosts in them go to the recycle bin.
	DeleteFolders(ids []string) error
	SaveKey(model.Key) error
	SaveProxy(model.Proxy, *string) error
	// SaveCredential saves a shared credential; a nil secret keeps its saved password.
	SaveCredential(model.Credential, *string) error
	Delete(kind, id string) error
	NewID() string
	DuplicateConnection(id string) (model.Connection, error)
	RenameKey(id, name string) error
	SaveHistory([]string) error
	HostKeys() ([]model.HostKey, error)
	// HostKeysRevision changes whenever a trusted host key is added, replaced or removed; cheap enough for every
	// frame, unlike HostKeys. ForgetHostKeys removes the keys of addresses, all or none.
	HostKeysRevision() uint64
	ForgetHostKeys(addresses []string) error
	UIState(key string) string
	SaveUIState(key, value string) error
	// GenerateKey and ImportKey save the key in scope, "" for the device's own.
	GenerateKey(name, algorithm, scope string) (model.Key, error)
	// ImportKey and SaveKey fail with *model.KeyExistsError for a key already saved. A new key is bound
	// to the imported hosts waiting for it (by fingerprint or name), which a Message event reports.
	ImportKey(path, name, passphrase, scope string) (model.Key, error) // name "" is the file's name
	// ReplaceKey gives key id a new private key, read from path unless pem is set; it keeps its name.
	ReplaceKey(id, path, pem, passphrase string) error
	Connect(model.Connection)
	// ConnectMany connects to several saved hosts in this order, a few at a time; each ends with the event
	// Connect would give.
	ConnectMany([]model.Connection)
	// ReconnectMany is ConnectMany for ended sessions, each with the event Reconnect would give; the two share
	// their limits and questions.
	ReconnectMany([]*Session)
	// CancelConnect stops the connects in progress to saved connection id, or the reconnect of session id,
	// reporting nothing.
	CancelConnect(id string)
	Local()
	Reconnect(*Session)
	CloneSession(*Session)
	CloseSession(id string)
	Send(id, text string) error
	ScreenText(id string) string
	SessionDir(id string) string
	Exited(id string) bool
	Poll() []Event
	SetWake(func())
	SetClipboard(func(string))
	CopyText(string)
	SetURLopener(func(string))
	OpenURL(string) error
	OpenFolder(dir string) error
	Quit()
	// ListFiles answers with a Files or FilesFailed event carrying seq: the number of a request to show the
	// folder, or 0 for a listing that moves nothing (a refresh, a folder of the tree).
	ListFiles(session, path string, seq int)
	FileAction(session, action, from, to string)
	QueueTransfer(TransferRequest) (string, error)
	// CountRemoval counts, as a Removal event, what deleting paths takes (folders with all inside); the
	// returned func gives it up. A "remove" transfer then deletes one path.
	CountRemoval(session string, paths []string) (cancel func())
	Transfers() []transfer.Job
	CancelTransfer(id string)
	CancelAllTransfers()
	ClearCompletedTransfers() int
	// ClearFailedTransfers drops the failed and cancelled jobs, which stay for a retry until then.
	ClearFailedTransfers() int
	RetryTransfer(id string) error
	// ReplaceTransfer is RetryTransfer for a job that failed on a file at its destination, after the user
	// agreed to replace it: seen is that job's Exists, and only that file, unchanged, is replaced.
	ReplaceTransfer(id string, seen *sftpfs.Existing) error
	// DismissTransfer drops one ended job from the list; a queued or running one stays.
	DismissTransfer(id string)
	OpenRemote(session, path string)
	// ReloadRemote is OpenRemote for the editor's reload button: the same Editor event,
	// and a failure's Message is ForEditor.
	ReloadRemote(session, path string)
	SaveRemote(session string, doc remoteedit.Document, text string)
	// SaveLocalCopy writes text to the local file dest: the editor keeps unsaved edits there when the server's
	// file changed under them. The server is not touched.
	SaveLocalCopy(dest, text string) error
	// ExternalEdit opens path in an outside editor (none: the system's text editor) and keeps every save
	// in sync until StopLiveEdit, whether or not the editor keeps running.
	ExternalEdit(session, path, executable string, args []string)
	// InstalledEditors are the known editors found on this computer, each with the path to store as the
	// external editor. It looks at the disk: call it on a click, not every frame.
	InstalledEditors() []Editor
	LiveEdits() []remoteedit.Live
	StopLiveEdit(id string) // "" stops all
	// ResolveLiveEdit settles a conflict: overwrite replaces the server's file, otherwise the local copy is reloaded.
	ResolveLiveEdit(id string, overwrite bool)
	SaveLiveEditCopy(id, dest string) error
	Diagnose(kind, target string) string
	CancelDiagnostic()
	// CheckUpdate asks GitHub for a release newer than current; it answers with one Update event.
	CheckUpdate(current string)
	RefreshMonitor(session string)
	WatchMonitor(session string, on bool)
	// WatchMonitorDetail: while on, samples for that session use the full probe (processes + network connections); otherwise the light probe.
	WatchMonitorDetail(session string, on bool)
	SignalProcess(session string, pid int, signal string)
	SaveCommand(model.Command) error
	ExecuteCommand(session, text string, appendCR ...bool) error
	// PreviewImport answers with an Import event; it and CommitImport fail with a ForImport Message.
	PreviewImport(path, password, format string)
	CommitImport(token, folder, policy string)
	ExportConnections(path string, password *string, ids []string)
	// SyncOverview is the sync account, its spaces and the background sync's state. SyncSignIn signs in
	// (the outcome comes as an event); SyncSignOut forgets the account and its spaces' records here.
	// SyncCopy copies hosts with what they use into a space, or into this device's own (model.LocalScope).
	SyncOverview() SyncOverview
	// SyncSignIn gives up a sign-in through the browser, but keeps its Only for the same server.
	SyncSignIn(server, pin, user, password, otp string)
	// SyncBrowserSignIn signs in through the system browser: it opens the server's page and waits for its answer,
	// which SyncOverview().Browser reports on. Cancel reports whether there was one to give up, and forgets how
	// the last one ended. Reopen opens the page again. Ticket takes the code the page shows, pasted; its error
	// is for one that cannot be a code, which costs nothing.
	SyncBrowserSignIn(server, pin string)
	SyncBrowserCancel() bool
	SyncBrowserReopen()
	SyncBrowserTicket(ticket string) error
	// SyncReadCertificate reads the certificate the server at that address shows; it comes as an event.
	SyncReadCertificate(server string)
	// With keep, SyncSignOut leaves what the personal space holds here as local records (Event.Moved).
	SyncSignOut(keep bool)
	SyncNow()
	// MoveToScope moves hosts, and folders with what is in them, into folder into ("" for the top) of
	// another scope: all or none. They get new IDs there.
	MoveToScope(to, into string, hosts, folders []string) (storage.Moved, error)
	// MoveCommand moves a snippet to another scope, and returns the ID it has there.
	MoveCommand(to, id string) (string, error)
	SyncCopy(dst string, ids []string) error
	AgentOverview() AgentOverview
	AgentEndpoint(on bool) error
	AgentToken(rotate bool) (string, error)
	AgentHalt(bool)
	AgentRespond(id string, approve bool)
	// AgentBlacklist puts the rules in force and keeps them across restarts; invalid ones change nothing.
	AgentBlacklist(string) error
	// AgentAutoApprove skips the approval prompt for mutating agent calls: d>0 for that long,
	// agent.UntilExit until the app exits, 0 off. Never persisted; errors while MCP is halted/off.
	// Risky calls (sensitive files, dangerous or blacklisted commands) still need manual approval.
	AgentAutoApprove(d time.Duration) error
	// AgentAutoApproval reports on/off and the expiry for a status indicator. Halting turns it off.
	AgentAutoApproval() agent.AutoApproval
	// AgentAutoApproveAlways is whether auto-approval comes back whenever the MCP service starts, off or not now.
	AgentAutoApproveAlways() bool
	// MCPConfigPath is the mcp.json discovery file (port + token) written while MCP is enabled.
	MCPConfigPath() (string, error)
	TerminalTitle(string) string
	ShellCommand(shell string) (string, error)
}

// Editor is an installed editor the settings offer by name.
type Editor struct{ Name, Path string }

type FileListing struct {
	Session, Path string
	Seq           int
	Entries       []sftpfs.Entry
}

// FileFailure is a directory listing that failed. Path is what was asked for; Err is the server's own wording.
type FileFailure struct {
	Session, Path, Err string
	Seq                int
}

// RemovalCount answers Platform.CountRemoval: what deleting each path takes with it, or why that is unknown.
type RemovalCount struct {
	Session string
	Targets []RemovalTally
	Err     string
}
type RemovalTally struct {
	Path        string
	Files, Dirs int
}
type EditorResult struct {
	Saved    bool
	Session  string
	Document remoteedit.Document
}
type MonitorResult struct {
	Session  string
	Snapshot monitor.Snapshot
	Latency  time.Duration // the round trip to the server; 0 when unknown
	// Err is set when this sample failed (Snapshot is empty then). It is not a toast: sampling repeats every
	// 2 s, so the panels count the failures and say so in place. monitor.ErrUnsupported marks a server that
	// can never be read.
	Err error
}
type ImportPreview struct {
	Targets                                     []string
	Warnings                                    []string
	Token                                       string
	Count, PasswordsUnavailable, KeysNeedRebind int
	Names                                       []string
}
type TransferRequest struct {
	Session, TargetSession, Kind, Local, Remote, Destination string
	Overwrite                                                bool // the user agreed beforehand: the 发送到其他主机 dialog's tick, or the save panel
	Items                                                    int  // kind "remove": what was counted, for the progress
}

// SyncCert is the certificate a sync server showed: its SHA-256, and whether the system trusts it.
type SyncCert struct {
	Server, Fingerprint string
	Trusted             bool
}

type SyncOverview struct {
	SignedIn                bool
	Server, Pin, User, Role string
	Spaces                  []storage.SyncSpace
	State                   string // idle, syncing, error, signed_out
	Error, LastSync         string
	ConflictCopies          int                    // still there, in the spaces this account may write
	ConflictOthers          []storage.ConflictCopy // those of them that are no hosts or folders
	Browser                 BrowserSignIn          // while signed out, or signing in again
}

// BrowserSignIn is a sign-in through the browser at Server: the one in progress (State is set), or how the last
// try there ended.
type BrowserSignIn struct {
	Server string
	State  string // "" or one of the states below
	Error  string // why the last one failed, for the user
	Only   string // the one way to sign in the server turned out to take: syncapi.LoginPassword or LoginBrowser
}

// The states of a sign-in through the browser.
const (
	BrowserChecking   = "checking" // asking the server whether it can
	BrowserWaiting    = "waiting"  // the page is open
	BrowserExchanging = "exchanging"
)

type AgentOverview struct {
	URL      string
	Halted   bool
	Pending  []agent.Pending
	Activity []agent.Activity
	// Blacklist is the rules in force, a line each.
	Blacklist string
}
