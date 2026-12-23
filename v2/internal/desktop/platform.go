// Package desktop is the composition boundary between UI and the operating system.
package desktop

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/egoist/mygo/plugins/terminal"
	"golang.org/x/crypto/ssh"
	"io"
	"maps"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/exchange"
	"nextshell.dev/v2/internal/mcpendpoint"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/remoteedit"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/transfer"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Platform struct {
	urlOpener        func(string)
	browserOpen      func(string) error // see SetBrowser
	browserRaise     func()
	diagnosticCancel context.CancelFunc
	clipboard        func(string)
	preferences      model.Preferences
	featureMu        sync.Mutex
	sync             *syncService
	gateway          *agent.Gateway
	endpoint         *mcpendpoint.Endpoint
	endpointURL      string
	endpointPort     int
	agentPort        string // listen port; tests use "0"
	dbPath           string
	dataDir          string // the app's own files; the profile's folder unless it is in memory
	mcpPath          string // discovery file; see discoveryPathLocked
	mcpTemp          string // per-process directory for an in-memory profile
	sshSessions      map[string]*sshclient.Session
	dialSlots        map[string]chan struct{}   // handshake limiter per endpoint; see dial
	connects         map[string]*connectAttempt // connects in progress by attemptKey; see CancelConnect
	manySlots        chan struct{}              // the hosts of ConnectMany and ReconnectMany being connected to now
	manyAsking       chan struct{}              // the one of them whose question is up
	manyLive         int                        // those not ended yet; see trustRest
	trustMany        bool                       // 全部信任 was answered: those hosts pin first-seen keys without asking
	trustNewHosts    atomic.Bool                // development builds only (see devtrust_development.go): pin first-seen host keys without asking
	tar              map[string]bool            // whether each session's server has tar
	replaced         map[string]string          // a reconnected session -> the open one in its place now; see standsIn
	queue            *transfer.Queue
	edits            *remoteedit.LiveEdits // files open in an outside editor; see ExternalEdit
	imports          map[string]importPlan
	importSeq        int // numbers the previews in imports
	monitorPrevious  map[string]monitor.Snapshot
	monitorBusy      map[string]bool
	monitorDetail    map[string]bool // sessions whose samples use the full probe; see WatchMonitorDetail
	monitorWatches   map[string]context.CancelFunc
	quit             func()
	credentials      map[string]model.Connection
	store            *storage.Store
	ctx              context.Context
	cancel           context.CancelFunc
	agentIO          agentIO // what agent tools read: output, typing, closed ids
	mu               sync.Mutex
	events           []appui.Event
	sessions         map[string]*terminal.Terminal
	moved            map[string]string // old → new ID of records that moved between scopes in this run; see renamed
	order            []string          // session ids in creation order; see agentBackend.Sessions
	wake             func()
	notice           func(session, text string) // see SetTerminalNotice
	closed           bool
	wg               sync.WaitGroup
}

// KeyLocation is where the profile's device key is kept: storage.KeyInKeychain or KeyInDatabase.
func (p *Platform) KeyLocation() string { return p.store.KeyLocation() }

// KeychainAvailable says the device key could be kept in the system keychain here.
func (p *Platform) KeychainAvailable() bool { return p.store.KeychainAvailable() }

// UseKeychain moves the device key into the system keychain (on) or back into the profile (off).
func (p *Platform) UseKeychain(on bool) error { return p.store.UseKeychain(on) }

// BackupDeviceKey writes the backup of the profile's device key to file, readable by the user only.
func (p *Platform) BackupDeviceKey(file string) error {
	b, e := p.store.DeviceKeyBackup()
	if e != nil {
		return e
	}
	if e = os.WriteFile(file, append(b, '\n'), 0600); e != nil {
		return e
	}
	return os.Chmod(file, 0600) // WriteFile keeps the mode of a file it replaces
}

// Open opens a profile with its device key in the database (tests and tools).
func Open(path string) (*Platform, error) { return OpenWith(path, nil) }

// OpenWith opens a profile with its device key kept in keys (the system keychain), see storage.OpenWith.
func OpenWith(path string, keys storage.KeyStore) (*Platform, error) {
	s, e := storage.OpenWith(path, keys)
	if e != nil {
		return nil, e
	}
	prefs, e := s.Preferences()
	if e != nil {
		s.Close()
		return nil, e
	}
	ctx, c := context.WithCancel(context.Background())
	p := &Platform{dbPath: path, dataDir: dataFolder(path), agentPort: mcpendpoint.DefaultPort, preferences: prefs, store: s, ctx: ctx, cancel: c, credentials: map[string]model.Connection{}, sessions: map[string]*terminal.Terminal{}}
	p.sshSessions = map[string]*sshclient.Session{}
	p.tar = map[string]bool{}
	p.replaced = map[string]string{}
	p.imports = map[string]importPlan{}
	p.monitorPrevious = map[string]monitor.Snapshot{}
	p.monitorBusy = map[string]bool{}
	p.monitorDetail = map[string]bool{}
	p.monitorWatches = map[string]context.CancelFunc{}
	p.connects = map[string]*connectAttempt{}
	p.moved = map[string]string{}
	p.dialSlots = map[string]chan struct{}{}
	p.manySlots, p.manyAsking = make(chan struct{}, manySlots), make(chan struct{}, 1)
	p.agentIO.recorders = map[*sshclient.Session]*recorder{}
	p.agentIO.typed = map[*terminal.Terminal]*atomic.Int64{}
	p.agentIO.closed = map[string]bool{}
	p.agentIO.execs = map[string][]*execRun{}
	p.sync = &syncService{quitGrace: quitGrace}
	p.gateway = agent.New(agentBackend{p}, p.Invalidate)
	p.gateway.SetNotify(func(n agent.Notice) { p.emit(appui.Event{Agent: &appui.AgentNotice{Tool: n.Tool, Pending: n.Pending}}) })
	p.gateway.Halt(true)
	p.restoreAgentBlacklist()
	p.queue = transfer.New(2, p.Invalidate)
	p.edits = newLiveEdits(p)
	p.startSync() // a device signed in to a sync server keeps syncing across restarts
	return p, nil
}

// dataFolder is the folder the profile at path lives in, "" for one in memory.
func dataFolder(path string) string {
	if path == "" || path == ":memory:" {
		return ""
	}
	return filepath.Dir(path)
}
func DefaultPath() (string, error) {
	d, e := os.UserConfigDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(d, "NextShell-v2", "nextshell.db"), nil
}
func (p *Platform) SetWake(f func()) { p.mu.Lock(); p.wake = f; p.mu.Unlock() }
func (p *Platform) emit(e appui.Event) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if m := e.Monitor; m != nil {
		// Only frames drain the queue, and a hidden window draws none while a watched panel adds a snapshot
		// every few seconds: the newest per session is all anyone sees.
		p.events = slices.DeleteFunc(p.events, func(o appui.Event) bool { return o.Monitor != nil && o.Monitor.Session == m.Session })
	}
	p.events = append(p.events, e)
	f := p.wake
	p.mu.Unlock()
	if f != nil {
		f()
	}
}
func (p *Platform) Poll() []appui.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.events
	p.events = nil
	return out
}
func (p *Platform) Snapshot() (appui.Snapshot, error) {
	var s appui.Snapshot
	var e error
	if s.Connections, e = p.store.Connections(); e != nil {
		return s, e
	}
	if s.Folders, e = p.store.Folders(); e != nil {
		return s, e
	}
	if s.Keys, e = p.store.Keys(); e != nil {
		return s, e
	}
	s.Proxies, e = p.store.Proxies()
	if e != nil {
		return s, e
	}
	if s.Credentials, e = p.store.Credentials(); e != nil {
		return s, e
	}
	s.History, e = p.store.History()
	if e != nil {
		return s, e
	}
	if s.Commands, e = p.store.Commands(); e != nil {
		return s, e
	}
	if s.Passwords, e = p.store.SavedPasswords(); e != nil {
		return s, e
	}
	s.Spaces, e = p.store.SyncSpaces()
	return s, e
}
func (p *Platform) SaveConnection(c model.Connection, secret *string) error {
	return p.store.SaveConnection(c, secret)
}
func (p *Platform) SaveConnections(cs []model.Connection, secret *string) error {
	return p.store.SaveConnections(cs, secret)
}
func (p *Platform) DeleteConnections(ids []string) error { return p.store.DeleteConnections(ids) }
func (p *Platform) SaveFolder(f model.Folder) error      { return p.store.SaveFolder(f) }
func (p *Platform) MoveItems(hosts, folders []string, into string) error {
	return p.store.MoveItems(hosts, folders, into)
}
func (p *Platform) DeleteFolders(ids []string) error   { return p.store.DeleteFolders(ids) }
func (p *Platform) HostKeys() ([]model.HostKey, error) { return p.store.HostPins() }
func (p *Platform) HostKeysRevision() uint64           { return p.store.HostPinsRevision() }
func (p *Platform) ForgetHostKeys(addresses []string) error {
	return p.store.DeleteHostPins(addresses...)
}

// pinHost trusts a first-seen key, and has the windows redraw: one may be listing the trusted keys, and the
// connection can take long to end in an event.
func (p *Platform) pinHost(addr, fp string) error {
	defer p.Invalidate()
	return p.store.PinHost(addr, fp)
}
func (p *Platform) SaveUIState(key, value string) error { return p.store.SaveUIState(key, value) }
func (p *Platform) UIState(key string) string {
	v, _ := p.store.UIState(key)
	return v
}
func (p *Platform) SaveProxy(a model.Proxy, s *string) error { return p.store.SaveProxy(a, s) }
func (p *Platform) SaveCredential(c model.Credential, s *string) error {
	return p.store.SaveCredential(c, s)
}

// inspectKey is the public half of a private key, or which of model's key errors it has.
func inspectKey(private, pass string) (string, error) {
	pub, e := sshclient.InspectKey(private, pass)
	var missing *ssh.PassphraseMissingError
	switch {
	case e == nil:
		return pub, nil
	case errors.As(e, &missing):
		return "", model.ErrPassphraseMissing
	case errors.Is(e, x509.IncorrectPasswordError):
		return "", model.ErrPassphraseWrong
	}
	if pass != "" {
		if _, e := sshclient.InspectKey(private, ""); e == nil {
			return "", model.ErrPassphraseUnused
		}
	}
	return "", model.ErrNotPrivateKey
}
func (p *Platform) SaveKey(k model.Key) error {
	pub, e := inspectKey(k.Private, k.Passphrase)
	if e != nil {
		return e
	}
	k.Public = pub
	if e = p.store.SaveKey(k); e != nil {
		return e
	}
	if n := p.rebindKeys(); n > 0 {
		p.emit(appui.Event{Message: fmt.Sprintf("已为 %d 个主机绑定密钥", n)})
	}
	return nil
}

// rebindKeys binds the imported hosts still missing their key to the key their reference names
// (fingerprint first, else a unique name), and returns how many it bound.
func (p *Platform) rebindKeys() int {
	keys, e := p.store.Keys()
	if e != nil {
		return 0
	}
	cs, e := p.store.Connections()
	if e != nil {
		return 0
	}
	n := 0
	for _, c := range cs {
		if !c.NeedsKeyRebind || c.KeyID != "" || c.SourceKeyRef == nil {
			continue
		}
		id := exchange.MatchKey(&exchange.KeyRef{Name: c.SourceKeyRef.Name, Fingerprint: c.SourceKeyRef.Fingerprint}, keysIn(keys, c.ScopeID()))
		if id == "" {
			continue
		}
		c.BindKey(id)
		if p.store.SaveConnection(c, nil) == nil {
			n++
		}
	}
	return n
}

// keysIn returns the keys that belong to scope.
func keysIn(keys []model.Key, scope string) []model.Key {
	var in []model.Key
	for _, k := range keys {
		if k.ScopeID() == scope {
			in = append(in, k)
		}
	}
	return in
}
func (p *Platform) Delete(kind, id string) error { return p.store.Delete(kind, id) }
func (p *Platform) NewID() string                { return storage.ID() }
func (p *Platform) GenerateKey(name, algorithm, scope string) (model.Key, error) {
	k := model.Key{Meta: model.Meta{Scope: scope}, ID: p.NewID(), Name: name}
	var e error
	k.Private, k.Public, e = sshclient.GenerateKeyWithType(algorithm, "")
	if e != nil {
		return k, e
	}
	return k, p.SaveKey(k)
}
func readKeyFile(path string) (string, error) {
	b, e := readLimited(path, 1024*1024, "key file too large")
	return string(b), e
}

// readLimited reads the file at path, failing with the error tooBig when it holds more than limit bytes.
func readLimited(path string, limit int64, tooBig string) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New(tooBig)
	}
	return b, e
}
func (p *Platform) ReplaceKey(id, path, pem, pass string) error {
	k, e := p.store.Key(id)
	if e != nil {
		return e
	}
	if pem == "" {
		if pem, e = readKeyFile(path); e != nil {
			return e
		}
	}
	k.Private, k.Passphrase = pem, pass
	return p.SaveKey(k)
}

// ImportKey saves the private key in the file at path in scope as name, or under the file's name without one.
func (p *Platform) ImportKey(path, name, pass, scope string) (model.Key, error) {
	b, e := readKeyFile(path)
	if e != nil {
		return model.Key{}, e
	}
	if name = strings.TrimSpace(name); name == "" {
		name = filepath.Base(path)
	}
	k := model.Key{Meta: model.Meta{Scope: scope}, ID: p.NewID(), Name: name, Private: b, Passphrase: pass}
	k.Public, e = inspectKey(k.Private, pass)
	if e != nil {
		return k, e
	}
	e = p.SaveKey(k)
	var dup *model.KeyExistsError
	if errors.As(e, &dup) {
		return dup.Key, e
	}
	return k, e
}
func (p *Platform) ask(title string, questions []string, echo []bool) ([]string, error) {
	return p.prompt(p.ctx, &appui.Prompt{Title: title, Questions: questions, Echo: echo})
}

// prompt shows req and waits for the answer; a nil answer cancels.
func (p *Platform) prompt(ctx context.Context, req *appui.Prompt) ([]string, error) {
	if h := manyFrom(ctx); h != nil {
		if e := h.ask(ctx); e != nil {
			return nil, e
		}
		req.Many = true
		req.Host = h.label(req.Host)
	}
	defer userAction(ctx, req)() // an agent's session_open learns that the user has a dialog to answer
	done := make(chan struct{})
	defer func() { close(done); p.emit(appui.Event{}) }()
	req.Done = done
	req.Answers = make(chan []string, 1)
	req.ByAgent = fromAgent(ctx)
	p.emit(appui.Event{Prompt: req})
	// A dialog an agent caused stays until the user answers or cancels (or the app closes); one the user
	// asked for gives up after two minutes.
	var timeout <-chan time.Time
	if req.ByAgent {
		askAttention()
	} else {
		t := time.NewTimer(2 * time.Minute)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case a := <-req.Answers:
		if a == nil || len(a) != len(req.Questions) {
			return nil, errors.New("已取消")
		}
		return a, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timeout:
		return nil, errors.New("等待输入超时")
	}
}

// launch runs fn on a goroutine Shutdown waits for; false means the platform is closed and fn does not run.
func (p *Platform) launch(fn func()) bool {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false
	}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() { defer p.wg.Done(); fn() }()
	return true
}
func (p *Platform) Connect(c model.Connection) { p.attempt(c, "") }

// attemptKey is what CancelConnect knows a connect by: the session it reconnects, else the saved connection.
// Two ended sessions of one host are two attempts.
func attemptKey(c model.Connection, replace string) string { return cmp.Or(replace, c.ID) }

// connectAttempt is the context the connects of one attemptKey share until they end or are cancelled.
type connectAttempt struct {
	ctx    context.Context
	cancel context.CancelFunc
	n      int
}

// attempt connects to c in the background, in place of session replace when that is not "". CancelConnect
// stops it from now on.
func (p *Platform) attempt(c model.Connection, replace string) {
	at := p.beginAttempt(attemptKey(c, replace))
	if !p.launch(func() { p.runAttempt(at.ctx, at, c, replace) }) { // quitting
		p.endAttempt(at)
	}
}

// beginAttempt makes a connect one CancelConnect(id) stops, until endAttempt.
func (p *Platform) beginAttempt(id string) *connectAttempt {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := p.connects[id]
	if at == nil {
		ctx, cancel := context.WithCancel(p.ctx)
		at = &connectAttempt{ctx: ctx, cancel: cancel}
		p.connects[id] = at
	}
	at.n++
	return at
}
func (p *Platform) endAttempt(at *connectAttempt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at.n--; at.n == 0 {
		at.cancel()
		maps.DeleteFunc(p.connects, func(_ string, o *connectAttempt) bool { return o == at }) // by a new ID, if the host moved
	}
}

// runAttempt connects under ctx, which is at's or made of it, and reports a failure; a cancelled attempt
// reports nothing, as the user asked for it.
func (p *Platform) runAttempt(ctx context.Context, at *connectAttempt, c model.Connection, replace string) {
	e := p.connectContext(ctx, c, replace)
	cancelled := at.ctx.Err() != nil
	p.endAttempt(at)
	if e != nil && !cancelled {
		ev := connectFailure(c.Renamed(p.current), e)
		ev.Reconnect = replace
		p.emit(ev)
	}
}

// CancelConnect stops the connects in progress to saved connection id, or the reconnect of session id:
// their dialogs close, their network connections are closed and no session or failure is reported.
func (p *Platform) CancelConnect(id string) {
	p.mu.Lock()
	if at := p.connects[id]; at != nil {
		at.cancel()
		delete(p.connects, id)
	}
	p.mu.Unlock()
}

// connectFailure is the event of a connect that failed: Host names the connection (a quick connect has no
// saved name, only the text it was typed as) for the toast.
func connectFailure(c model.Connection, e error) appui.Event {
	host := c.Name
	if host == "" {
		host = c.Host
	}
	return appui.Event{Message: e.Error(), Failed: c.ID, Host: host, AuthFailed: c.ID != "" && authFailed(e)}
}

// authFailed reports a login the server refused, or one without its key: other details could fix it.
func authFailed(e error) bool { return isAuthFailure(e) || errors.Is(e, model.ErrNoKey) }
func (p *Platform) connectContext(ctx context.Context, c model.Connection, replace string) error {
	c = c.Renamed(p.current)
	typed := c.Secret
	var stored model.Connection
	if c.ID != "" {
		var e error
		if stored, e = p.store.Connection(c.ID); e != nil {
			return e
		}
		if c.Secret == "" {
			c.Secret = stored.Secret
		}
	}
	saved := stored.Secret
	if c.CredentialID != "" { // every connect resolves the shared credential: its edits apply at once
		cr, e := p.store.Credential(c.CredentialID)
		if e != nil {
			return e
		}
		c = c.WithCredential(cr)
		saved = cr.Secret
		if replace != "" && c.Auth == "password" && c.Secret == "" { // the credential has none: the one typed for this session before
			c.Secret = typed
		}
	}
	if c.Auth == "key" && c.KeyID == "" {
		return model.ErrNoKey
	}
	if c.Auth == "password" && c.Secret == "" {
		if e := p.askPassword(ctx, &c, "输入密码"); e != nil {
			return e
		}
	}
	var k model.Key
	var pr *model.Proxy
	var e error
	if c.KeyID != "" {
		k, e = p.store.Key(c.KeyID)
		if e != nil {
			return e
		}
	}
	if c.ProxyID != "" {
		a, err := p.store.Proxy(c.ProxyID)
		if err != nil {
			return err
		}
		pr = &a
	}
	keepalive := effectiveKeepalive(c, p.Preferences())
	explicitPin := c.Fingerprint != ""
	if c.Fingerprint == "" {
		pin, err := p.store.HostPin(c.Address())
		if err != nil {
			return err
		}
		c.Fingerprint = pin
	}
	dialConnection := c
	dialConnection.Keepalive = keepalive
	o := sshclient.Options{Connection: dialConnection, Key: k, Proxy: pr, Timeout: 2 * time.Minute, KeepaliveTimeout: 15 * time.Second, HostKey: func(addr, fp string) error {
		pin, e := p.store.HostPin(addr)
		if e != nil {
			return e
		}
		if pin != "" {
			if pin != fp {
				return &sshclient.HostKeyError{Address: addr, Fingerprint: fp, Changed: true}
			}
			return nil
		}
		if p.trustNewHosts.Load() {
			return p.pinHost(addr, fp)
		}
		if h := manyFrom(ctx); h != nil && p.trustingMany() {
			return p.pinUnasked(h, addr, fp)
		}
		q := &appui.Prompt{Kind: appui.PromptHostKey, Title: "首次连接，请核对主机指纹", Host: addr, Fingerprint: fp}
		if _, e := p.prompt(ctx, q); e != nil {
			return errors.New("未信任主机")
		}
		if q.TrustRest && manyFrom(ctx) != nil {
			p.trustRest()
		}
		return p.pinHost(addr, fp)
	}, Keyboard: func(name, instruction string, questions []string, echo []bool) ([]string, error) {
		// name is the server's name for the challenge (often empty), not the login user.
		msg := strings.TrimSpace(strings.TrimSpace(name) + "\n" + strings.TrimSpace(instruction))
		return p.prompt(ctx, &appui.Prompt{Title: "服务器认证", Host: c.User + "@" + c.Address(), Message: msg, Questions: questions, Echo: echo})
	}}
	if c.UseKnownHosts {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		o.KnownHostsFile = filepath.Join(home, ".ssh", "known_hosts")
	}
	s, e := p.dial(ctx, o)
	var changed *sshclient.HostKeyError
	if errors.As(e, &changed) && changed.Changed {
		// The user compares both keys; only an explicit confirmation replaces the pin.
		if _, err := p.prompt(ctx, &appui.Prompt{Kind: appui.PromptHostKeyChanged, Title: "主机指纹已变化", Host: changed.Address, Fingerprint: changed.Fingerprint, OldFingerprint: c.Fingerprint}); err != nil {
			return e
		}
		if err := p.store.ReplaceHostPin(changed.Address, changed.Fingerprint); err != nil {
			return err
		}
		p.Invalidate() // as pinHost
		if explicitPin && c.ID != "" {
			stored, err := p.store.Connection(p.current(c.ID)) // it may have moved while the user compared
			if err == nil {
				stored.Fingerprint = changed.Fingerprint
				err = p.store.SaveConnection(stored, nil)
			}
			p.notSaved("主机指纹", &c, err)
		}
		o.Connection.Fingerprint = changed.Fingerprint
		s, e = p.dial(ctx, o)
	}
	// A rejected password asks again, at most three times in all.
	savedUsed := saved != "" && c.Secret == saved
	for tries := 1; tries < 3 && c.Auth == "password" && passwordRefused(e); tries++ {
		askCtx := ctx
		if tries == 1 && savedUsed {
			askCtx = context.WithValue(ctx, savedPasswordRejected{}, true) // an agent is told it was the saved one
		}
		if err := p.askPassword(askCtx, &c, "密码错误，请重新输入"); err != nil {
			return err
		}
		o.Connection.Secret = c.Secret
		s, e = p.dial(ctx, o)
	}
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		s.Close()
		return e
	}
	t, e := p.newTerminal(terminal.Options{Conn: p.recorded(s), NoClipboardWrite: true, ClipboardRead: terminal.ClipboardDeny})
	if e != nil {
		s.Close()
		return e
	}
	p.register(fromAgent(ctx), t, c, false, replace, s)
	return nil
}

// dialLimit is how many connections may be in their handshake at once towards one endpoint. OpenSSH drops
// unauthenticated connections beyond MaxStartups (default 10:30:100), so an agent opening twenty tabs at
// one server would see most of them fail with "handshake failed: EOF".
const dialLimit = 6

// dialOnce is sshclient.Dial limited to dialLimit concurrent attempts per endpoint (host:port, and the
// proxy it goes through); the others wait their turn.
func (p *Platform) dialOnce(ctx context.Context, o sshclient.Options) (*sshclient.Session, error) {
	key := o.Connection.Address() + "|" + o.Connection.ProxyID
	p.mu.Lock()
	slots := p.dialSlots[key]
	if slots == nil {
		slots = make(chan struct{}, dialLimit)
		p.dialSlots[key] = slots
	}
	p.mu.Unlock()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return sshclient.Dial(ctx, o)
}
func isAuthFailure(e error) bool {
	return e != nil && strings.Contains(e.Error(), "unable to authenticate")
}

// passwordRefused reports a login refused for its password, which another one could fix.
func passwordRefused(e error) bool {
	var refused *sshclient.PasswordError
	return isAuthFailure(e) && errors.As(e, &refused)
}

// notSaved notes that what of c could not be saved, if e is not nil. The connection goes on: it does not
// need the record, which may be in a space this account only reads.
func (p *Platform) notSaved(what string, c *model.Connection, e error) {
	if e != nil {
		p.emit(appui.Event{Note: what + "未保存：" + cmp.Or(c.Name, c.Host), NoteDetail: e.Error()})
	}
}

// canRemember reports whether c's password can be saved: in its credential if it has one, else in the host.
func (p *Platform) canRemember(c *model.Connection) bool {
	if c.ID == "" {
		return false
	}
	var scope string
	if c.CredentialID != "" {
		cr, e := p.store.Credential(p.current(c.CredentialID))
		if e != nil {
			return false
		}
		scope = cr.ScopeID()
	} else {
		stored, e := p.store.Connection(p.current(c.ID))
		if e != nil {
			return false
		}
		scope = stored.ScopeID()
	}
	spaces, e := p.store.SyncSpaces()
	return e == nil && !slices.ContainsFunc(spaces, func(s storage.SyncSpace) bool { return s.ID == scope && !s.Writable })
}

// askPassword asks for c's password; a remembered one replaces the saved secret.
func (p *Platform) askPassword(ctx context.Context, c *model.Connection, title string) error {
	if h := manyFrom(ctx); h != nil {
		if e := h.ask(ctx); e != nil {
			return e
		}
		defer h.answered() // once the password is saved, for the next host to find
		h.refused = append(h.refused, c.Secret)
		if saved := p.savedPassword(c); saved != "" && !slices.Contains(h.refused, saved) {
			c.Secret = saved // the one before, of the same credential or host, had it remembered
			return nil
		}
	}
	req := &appui.Prompt{Kind: appui.PromptPassword, Title: title, Host: c.User + "@" + c.Address(), Questions: []string{"密码"}, Echo: []bool{false}, CanRemember: p.canRemember(c)}
	a, e := p.prompt(ctx, req)
	if e != nil {
		return e
	}
	c.Secret = a[0]
	if !req.Remember || c.ID == "" {
		return nil
	}
	defer p.emit(appui.Event{Synced: true}) // the forms show whether a password is saved
	if c.CredentialID != "" {
		cr, e := p.store.Credential(p.current(c.CredentialID))
		if e == nil {
			e = p.store.SaveCredential(cr, &c.Secret)
		}
		p.notSaved("密码", c, e)
		return nil
	}
	stored, e := p.store.Connection(p.current(c.ID)) // it may have moved while the user typed
	if e == nil {
		e = p.store.SaveConnection(stored, &c.Secret)
	}
	p.notSaved("密码", c, e)
	return nil
}

// savedPassword is the password c has in the store now, "" for none: in its credential if it has one, else in
// the host.
func (p *Platform) savedPassword(c *model.Connection) string {
	if c.CredentialID != "" {
		cr, _ := p.store.Credential(p.current(c.CredentialID))
		return cr.Secret
	}
	if c.ID == "" {
		return ""
	}
	stored, _ := p.store.Connection(p.current(c.ID))
	return stored.Secret
}

// register adds t as a session tab, in place of session replace when that is not "". A tab an agent
// opened (byAgent) is added in the background.
func (p *Platform) register(byAgent bool, t *terminal.Terminal, c model.Connection, local bool, replace string, sshConn ...*sshclient.Session) {
	id := p.NewID()
	p.mu.Lock()
	c = c.Renamed(p.currentLocked)
	if p.closed {
		p.mu.Unlock()
		t.Close()
		return
	}
	p.sessions[id] = t
	if i := slices.Index(p.order, replace); i >= 0 {
		p.order[i] = id
	} else {
		p.order = append(p.order, id)
	}
	if replace != "" {
		for old, now := range p.replaced {
			if now == replace {
				p.replaced[old] = id
			}
		}
		p.replaced[replace] = id
	}
	if len(sshConn) > 0 {
		p.sshSessions[id] = sshConn[0]
	}
	p.credentials[id] = c
	c.Secret = ""
	p.mu.Unlock()
	title := c.Name
	if local {
		title = "本地终端"
	}
	p.edits.Move(replace, id) // a reconnect keeps the session's live edits
	p.emit(appui.Event{Session: &appui.Session{Replaces: replace, ID: id, Title: title, Terminal: t, Connection: c, Local: local, ByAgent: byAgent}})
	// A reconnect is a new shell too: it needs the line again (the file is already on the server).
	if len(sshConn) > 0 && p.Preferences().ShellAuto() {
		p.integrateShell(id, t, sshConn[0])
	}
}
func (p *Platform) Local() { p.launch(func() { p.openLocal("") }) }

// openLocal opens a local shell tab, in place of session replace when that is not "".
func (p *Platform) openLocal(replace string) {
	t, e := p.newTerminal(terminal.Options{NoClipboardWrite: true, ClipboardRead: terminal.ClipboardDeny})
	if e != nil {
		p.emit(appui.Event{Message: e.Error(), Reconnect: replace})
		return
	}
	p.register(false, t, model.Connection{}, true, replace)
}
func (p *Platform) CloseSession(id string) {
	p.agentIO.stopExecs(id) // before the connection goes: an agent's command is killed on the server
	p.edits.StopSession(id)
	p.mu.Lock()
	t := p.sessions[id]
	p.forgetAgentIO(id, t, p.sshSessions[id])
	delete(p.sessions, id)
	p.order = slices.DeleteFunc(p.order, func(o string) bool { return o == id })
	delete(p.sshSessions, id)
	delete(p.tar, id)
	maps.DeleteFunc(p.replaced, func(_, now string) bool { return now == id })
	if cancel := p.monitorWatches[id]; cancel != nil {
		cancel()
		delete(p.monitorWatches, id)
	}
	delete(p.monitorPrevious, id)
	delete(p.monitorDetail, id)
	delete(p.credentials, id)
	p.mu.Unlock()
	if t != nil {
		t.Close()
	}
}

func (p *Platform) Shutdown() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.cancel()
	ts := p.sessions
	p.sessions = map[string]*terminal.Terminal{}
	p.order = nil
	p.credentials = map[string]model.Connection{}
	p.mu.Unlock()
	for id := range ts {
		p.agentIO.stopExecs(id) // agent commands are killed on their servers before the connections go
	}
	for _, t := range ts {
		t.Close()
	}
	p.closeFeatures()
	p.queue.Close()
	p.wg.Wait()
	p.store.Close()
}

var _ appui.Platform = (*Platform)(nil)

func (p *Platform) DuplicateConnection(id string) (model.Connection, error) {
	return p.store.DuplicateConnection(id)
}
func (p *Platform) RenameKey(id, name string) error { return p.store.RenameKey(id, name) }
func (p *Platform) SaveHistory(h []string) error    { return p.store.SaveHistory(h) }

func (p *Platform) Reconnect(old *appui.Session) {
	if old.Local {
		id := old.ID
		p.launch(func() { p.openLocal(id) })
		return
	}
	p.attempt(p.connectionOf(old), old.ID)
}

// connectionOf is what session s connected with, the passwords typed for it included.
func (p *Platform) connectionOf(s *appui.Session) model.Connection {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.credentials[s.ID]; ok {
		return c
	}
	return s.Connection
}

func (p *Platform) CloneSession(old *appui.Session) {
	if old.Local {
		p.Local()
		return
	}
	p.Connect(p.connectionOf(old))
}

func (p *Platform) SetQuit(fn func()) { p.mu.Lock(); p.quit = fn; p.mu.Unlock() }
func (p *Platform) Quit() {
	p.mu.Lock()
	fn := p.quit
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
}
func (p *Platform) Invalidate() {
	p.mu.Lock()
	fn := p.wake
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// terminal is the terminal of session id, nil once it is closed.
func (p *Platform) terminal(id string) *terminal.Terminal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[id]
}

// closed reports whether ch is closed, without waiting.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (p *Platform) Send(id, text string) error {
	t := p.terminal(id)
	if t == nil {
		return errors.New("会话已关闭")
	}
	if closed(t.Done()) {
		return errors.New("会话已退出")
	}
	t.Send([]byte(text))
	return nil
}
func (p *Platform) ScreenText(id string) string {
	t := p.terminal(id)
	if t == nil {
		return ""
	}
	return t.Text()
}
func (p *Platform) Exited(id string) bool {
	t := p.terminal(id)
	return t == nil || closed(t.Done())
}

func (p *Platform) SetClipboard(fn func(string)) { p.mu.Lock(); p.clipboard = fn; p.mu.Unlock() }
func (p *Platform) CopyText(s string) {
	p.mu.Lock()
	fn := p.clipboard
	p.mu.Unlock()
	if fn != nil {
		fn(s)
	}
}
