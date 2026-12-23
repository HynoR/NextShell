package desktop

// Sync with a cloud SSH panel (Sync API v1): sign in with a server account, then keep every space it
// shows this account in step in the background: pull every 30 s, push within ~2 s of a local change,
// back off to 5 min while the server fails.

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncengine"
	"nextshell.dev/v2/syncapi"
)

// syncLoopExited, set by tests, runs as the loop returns.
var syncLoopExited func()

// syncStartRead, set by tests, runs in startSync between reading the account and installing the loop.
var syncStartRead func()

const (
	syncEvery   = 30 * time.Second
	syncSettle  = 2 * time.Second
	syncBackoff = 5 * time.Minute
)

type syncService struct {
	// Set before the first sign-in and not changed after it; tests shorten the one and use the other, which
	// runs in finishSignIn between reading the old account and saving the new one.
	quitGrace     time.Duration
	signInAccount func()

	// account serialises what replaces the account: from reading the old one to saving the new one, or
	// forgetting it. It is taken before mu, never while holding it.
	account sync.Mutex

	mu     sync.Mutex
	engine *syncengine.Engine
	cancel context.CancelFunc
	done   chan struct{} // closed when the loop has returned
	kick   chan struct{}
	state  string // idle, syncing, error, signed_out
	err    string
	last   time.Time
	// signingOut is set while SyncSignOut runs: the account is still saved during the revoke, and a loop
	// started then (立即同步, SyncCopy) would write the removed spaces back after SignOutSync.
	signingOut bool
	// stops counts stopSync calls: a startSync that read the account before one of them (sign-out) holds a
	// stale token and must not install its loop afterwards.
	stops int

	browser     *browserAttempt     // the sign-in through the browser in progress; see syncbrowser.go
	browserLast appui.BrowserSignIn // how the last one ended, unless it signed in or was cancelled
}

func (p *Platform) SyncOverview() appui.SyncOverview {
	s := p.sync
	a, _, ok, e := p.store.SyncAccount()
	out := appui.SyncOverview{SignedIn: ok}
	if e != nil {
		out.Error = e.Error()
		return out
	}
	if ok {
		out.Server, out.User, out.Role, out.Pin = a.Server, a.User, a.Role, a.Pin
		out.Spaces, _ = p.store.SyncSpaces()
		copies, _ := p.store.ConflictCopies()
		out.ConflictCopies = len(copies)
		out.ConflictOthers = slices.DeleteFunc(copies, func(c storage.ConflictCopy) bool { return c.Kind == "connection" || c.Kind == "folder" })
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out.Browser = s.browserLast
	if at := s.browser; at != nil {
		out.Browser = appui.BrowserSignIn{Server: at.server, State: at.state}
	}
	if !ok {
		return out
	}
	out.State, out.Error = s.state, s.err
	if !s.last.IsZero() {
		out.LastSync = s.last.Local().Format("15:04:05")
	}
	if out.State == "" {
		out.State = "idle"
	}
	return out
}

func deviceName() string {
	h, _ := os.Hostname()
	return deviceNameFor(h)
}

// maxDeviceName is the longest device name a panel takes, in bytes.
const maxDeviceName = 200

// deviceNameFor names this device after its host in a form a panel takes: no control characters, not too long.
func deviceNameFor(host string) string {
	h := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(host, ""))
	h = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(h), ".local"))
	if h == "" {
		return "NextShell"
	}
	name := "NextShell · " + h
	if len(name) > maxDeviceName {
		cut := maxDeviceName
		for !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = strings.TrimSpace(name[:cut])
	}
	return name
}

// SyncSignIn signs this device in; a password is used once and never kept. It ends a sign-in waiting for the
// browser. A server that takes no passwords is not sent one.
func (p *Platform) SyncSignIn(server, pin, user, password, otp string) {
	s := p.sync
	s.mu.Lock()
	last := s.browserLast
	s.mu.Unlock()
	if last.Error = ""; last.Server != server {
		last = appui.BrowserSignIn{}
	}
	p.endBrowser(last) // which way the server takes stays known: a wrong password must not hide the password form
	p.operation(func(ctx context.Context) error {
		c, e := syncapi.New(server, "", syncapi.Options{Pin: pin})
		if e != nil {
			return e
		}
		info, e := c.Info(ctx)
		if e != nil {
			return syncError(e)
		}
		var tok syncapi.DeviceToken
		if slices.Contains(info.Login, syncapi.LoginBrowser) && !slices.Contains(info.Login, syncapi.LoginPassword) {
			e = &syncapi.Error{Code: syncapi.ErrBrowserOnly}
		} else {
			tok, e = c.Login(ctx, syncapi.DeviceLogin{User: strings.TrimSpace(user), Password: password, DeviceName: deviceName(), OTP: otp})
		}
		if e != nil {
			var se *syncapi.Error
			if errors.As(e, &se) && se.Code == syncapi.ErrBrowserOnly {
				p.sync.mu.Lock()
				p.sync.browserLast = appui.BrowserSignIn{Server: server, Error: syncError(e).Error(), Only: syncapi.LoginBrowser}
				p.sync.mu.Unlock()
			}
			return syncError(e)
		}
		if e = p.finishSignIn(ctx, c, server, pin, tok, nil); e != nil {
			c.RevokeDevice(ctx, tok.DeviceID) // nobody will use this token; best effort
		}
		return syncError(e)
	})
}

// errOtherAccount keeps a sign-in from replacing another account. What that one's spaces hold here may be the
// only copy (a panel reinstalled gives its accounts new IDs), and may be another person's: neither removing it
// nor keeping it goes without asking, and signing out asks.
var errOtherAccount = errors.New("登录的不是这台设备原来的账号，原账号的同步空间没有改动。要换账号，请先退出登录")

// finishSignIn makes the account of tok, which c holds, this device's and starts its sync. The account that is
// already this device's keeps its spaces, with what was not pushed yet. commit, when set, is asked right before
// anything here changes; false gives the sign-in up.
func (p *Platform) finishSignIn(ctx context.Context, c *syncapi.Client, server, pin string, tok syncapi.DeviceToken, commit func() bool) error {
	me, e := c.Me(ctx)
	if e != nil {
		return e
	}
	s := p.sync
	s.account.Lock()
	defer s.account.Unlock()
	if commit != nil && !commit() { // asked after the wait for the lock, in which it may have been cancelled
		return context.Canceled
	}
	old, _, ok, _ := p.store.SyncAccount()
	if s.signInAccount != nil {
		s.signInAccount()
	}
	if ok && (old.Server != server || old.AccountID != tok.Account.ID) {
		return errOtherAccount
	}
	acc := storage.SyncAccount{Server: server, Pin: pin, AccountID: tok.Account.ID, User: tok.Account.Name, Role: me.Role, DeviceID: tok.DeviceID}
	if e := p.store.SaveSyncAccount(acc, tok.Token); e != nil {
		return e
	}
	s.mu.Lock()
	s.browserLast = appui.BrowserSignIn{}
	s.mu.Unlock()
	p.startSync()
	p.emit(appui.Event{Message: "已登录同步服务器：" + tok.Account.Name})
	return nil
}

func (s *syncService) setSigningOut(on bool) {
	s.mu.Lock()
	s.signingOut = on
	s.stops++ // a start that read the account before it went installs nothing (startSync)
	s.mu.Unlock()
}

// SyncSignOut forgets the account and every synced space on this device, then revokes the device on the
// server when it can; local hosts stay. With keep, what the personal space holds joins them.
func (p *Platform) SyncSignOut(keep bool) {
	p.operation(func(ctx context.Context) error {
		s := p.sync
		s.account.Lock()
		s.setSigningOut(true)
		p.stopSync()
		a, tok, ok, _ := p.store.SyncAccount()
		kept, e := p.store.SignOutSync(keep)
		s.setSigningOut(false)
		if e != nil { // still signed in, with everything there
			p.startSync()
		}
		s.account.Unlock()
		if e != nil {
			return e
		}
		p.renamed(kept.IDs)
		s.mu.Lock()
		s.state, s.err, s.last = "", "", time.Time{}
		s.browserLast.Error = "" // about the account that is gone
		s.mu.Unlock()
		p.emit(appui.Event{Synced: true, Moved: kept.IDs})
		if ok {
			if c, e := syncapi.New(a.Server, tok, syncapi.Options{Pin: a.Pin}); e == nil {
				c.RevokeDevice(ctx, a.DeviceID) // best effort: offline, the token is forgotten here all the same
			}
		}
		msg := "已退出登录，本机上的同步空间已移除"
		if keep {
			msg = "已退出登录，个人空间的 " + strconv.Itoa(kept.Hosts) + " 个主机已保留在「本机」"
		}
		p.emit(appui.Event{Message: msg})
		return nil
	})
}

// SyncNow runs a sync at once.
func (p *Platform) SyncNow() {
	s := p.sync
	s.mu.Lock()
	kick, signingOut := s.kick, s.signingOut
	s.mu.Unlock()
	if signingOut {
		return
	}
	if kick == nil {
		p.startSync()
		return
	}
	select {
	case kick <- struct{}{}:
	default:
	}
}

// SyncCopy copies hosts into a space, or into this device's own hosts (model.LocalScope).
func (p *Platform) SyncCopy(dst string, ids []string) error {
	if e := p.store.CopyHosts(dst, ids); e != nil {
		return e
	}
	p.SyncNow()
	return nil
}

// MoveToScope moves hosts and folders between this device's own list and the spaces (storage.MoveToScope).
// It writes the store alone, which takes one writer at a time: a sync in progress sees all of it or none.
func (p *Platform) MoveToScope(to, into string, hosts, folders []string) (storage.Moved, error) {
	m, e := p.store.MoveToScope(to, into, hosts, folders)
	if e != nil {
		return m, e
	}
	p.renamed(m.IDs)
	p.SyncNow()
	return m, nil
}

// MoveCommand moves a saved command as MoveToScope does hosts (storage.MoveCommand).
func (p *Platform) MoveCommand(to, id string) (string, error) {
	now, e := p.store.MoveCommand(to, id)
	if e == nil {
		p.SyncNow()
	}
	return now, e
}

// renamed notes the new IDs of records that moved between scopes, for what still has the old ones: open
// sessions, which can reconnect, connects in progress, and what an agent listed before.
func (p *Platform) renamed(ids map[string]string) {
	now := func(id string) string {
		if v := ids[id]; v != "" {
			return v
		}
		return id
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.Copy(p.moved, ids)
	connects := map[string]*connectAttempt{}
	for id, at := range p.connects {
		connects[now(id)] = at
	}
	p.connects = connects
	for session, c := range p.credentials {
		p.credentials[session] = c.Renamed(now)
	}
}

// current is the ID record id has now. One that is there under id is meant itself: a space pulled again
// after a sign-out has the IDs it had, and the copy kept of it others.
func (p *Platform) current(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentLocked(id)
}

// currentLocked is current with p.mu held.
func (p *Platform) currentLocked(id string) string {
	at := id
	for range len(p.moved) + 1 {
		next := p.moved[at]
		if next == "" || p.store.Exists(at) {
			return at
		}
		at = next
	}
	return id
}

// startSync starts the background loop for the saved account, if any.
func (p *Platform) startSync() {
	s := p.sync
	s.mu.Lock()
	stops := s.stops
	s.mu.Unlock()
	a, tok, ok, e := p.store.SyncAccount()
	if e != nil || !ok || tok == "" {
		return
	}
	c, e := syncapi.New(a.Server, tok, syncapi.Options{Pin: a.Pin})
	if e != nil {
		return
	}
	if syncStartRead != nil {
		syncStartRead()
	}
	ctx, cancel := context.WithCancel(p.ctx)
	kick, done := make(chan struct{}, 1), make(chan struct{})
	// Checked and installed under one lock hold: sign-out cannot slip in between, and two concurrent starts
	// cannot both install a loop and orphan one that no stopSync would reach.
	s.mu.Lock()
	if s.signingOut || s.stops != stops { // signed out (or switched) since the account was read
		s.mu.Unlock()
		cancel()
		return
	}
	oldCancel, oldDone := s.cancel, s.done
	s.engine, s.cancel, s.done, s.kick, s.state, s.err = &syncengine.Engine{Store: p.store, Client: c}, cancel, done, kick, "idle", ""
	s.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
		<-oldDone
	}
	if !p.launch(func() {
		defer close(done)
		p.syncLoop(ctx, s, kick)
		if syncLoopExited != nil {
			syncLoopExited()
		}
	}) {
		cancel()
		close(done) // quitting: nothing runs, and stopSync must not wait for it
	}
}

// stopSync stops the loop and waits until it has returned: a sync still writing after sign-out would
// put back the spaces (and their secrets) sign-out just removed. NextShell 1.x had that bug (6cbc335).
func (p *Platform) stopSync() {
	s := p.sync
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done, s.kick, s.engine = nil, nil, nil, nil
	s.stops++
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (p *Platform) syncLoop(ctx context.Context, s *syncService, kick chan struct{}) {
	wait, retry := time.Duration(0), time.Duration(0)
	seen := int64(-1)
	settle := time.NewTicker(syncSettle)
	defer settle.Stop()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
		case <-timer.C:
		case <-settle.C:
			// A local edit: push it soon, without waiting out the pull interval.
			if g, e := p.store.Generation(); e != nil || g == seen || wait > 0 {
				continue
			}
		}
		s.mu.Lock()
		g := s.engine
		s.state = "syncing"
		s.mu.Unlock()
		if g == nil {
			return
		}
		// Taken before the sync: an edit made while it runs is newer than this and goes out ~2 s
		// later, not 30 s later (NextShell 1.x dropped such edits until the next pull, 6cbc335).
		seen, _ = p.store.Generation()
		run, cancel := context.WithTimeout(ctx, 2*time.Minute)
		rep, e := g.Sync(run)
		cancel()
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		s.last = time.Now()
		switch {
		case errors.Is(e, syncengine.ErrSignedOut):
			s.state, s.err = "signed_out", e.Error()
		case e != nil:
			s.state, s.err = "error", syncError(e).Error()
		case len(rep.Rejected) > 0:
			s.state, s.err = "error", rejectedText(rep.Rejected)
		default:
			s.state, s.err = "idle", ""
		}
		state := s.state
		s.mu.Unlock()
		changed := rep.Pulled > 0 || len(rep.Dropped) > 0 || len(rep.ConflictCopies) > 0 || rep.KeptLocal > 0
		// Unpushed edits the server will no longer take were moved to this device's own list.
		kept := ""
		if rep.KeptLocal > 0 {
			kept = "。" + strconv.Itoa(rep.KeptLocal) + " 项未同步的修改已另存到「本机」，名称带「（未同步副本）」"
		}
		switch {
		case len(rep.ConflictCopies) > 0:
			p.emit(appui.Event{Message: "同步时有修改冲突。服务器版本已保留，本机的修改已另存，名称带「冲突副本」和时间" + kept, Synced: true})
		case len(rep.Dropped) > 0:
			p.emit(appui.Event{Message: "已无权访问空间「" + strings.Join(rep.Dropped, "」「") + "」，本机副本已移除" + kept, Synced: true})
		case rep.KeptLocal > 0:
			p.emit(appui.Event{Message: "共享空间现在只能查看，服务器版本已恢复" + kept, Synced: true})
		case len(rep.Skipped) > 0:
			p.emit(appui.Event{Message: strconv.Itoa(len(rep.Skipped)) + " 项记录与本机另一个空间里的记录重复，未同步", Synced: changed})
		case changed:
			p.emit(appui.Event{Synced: true})
		default:
			p.Invalidate()
		}
		if state == "signed_out" {
			if !errors.Is(e, syncengine.ErrRevoked) {
				// The server does not know the token: the panel may have been reinstalled or restored
				// from an old backup, so what is here may be the only copy. It stays.
				p.emit(appui.Event{Message: "同步服务器上没有这台设备的登录记录，本机上的同步空间已保留。请在「设置 → 云同步」重新登录"})
				return
			}
			// This device was revoked on the panel, most often because the computer was lost or its
			// user left. Its shared hosts and passwords must not stay here
			// (Sync API v1 §3: the client forgets the token).
			kept, e := p.store.ForgetRevokedSync()
			msg := "这台设备已在同步服务器上注销，本机上的同步空间已移除"
			if e != nil {
				msg = "这台设备已在同步服务器上注销，但移除本机同步空间时出错：" + e.Error()
			} else if kept > 0 {
				msg += "。个人空间里 " + strconv.Itoa(kept) + " 项未同步的修改已另存到「本机」"
			}
			s.mu.Lock()
			s.engine = nil
			s.mu.Unlock()
			p.emit(appui.Event{Message: msg, Synced: true})
			return
		}
		next := syncEvery
		switch {
		case e != nil:
			wait = min(max(wait*2, 15*time.Second), syncBackoff)
			next = wait
			retry = 0
		case len(rep.Rejected) > 0:
			// The server will refuse these again until they are edited: retry less and less often,
			// but leave wait alone so that the edit that mends them still goes out at once.
			retry = min(max(retry*2, time.Minute), syncBackoff)
			next, wait = retry, 0
		default:
			wait, retry = 0, 0
		}
		var se *syncapi.Error
		if errors.As(e, &se) && se.RetryAfter > 0 {
			next = max(next, time.Duration(se.RetryAfter)*time.Second)
		}
		timer.Reset(next)
	}
}

func rejectedText(rs []syncengine.Rejection) string {
	r := rs[0]
	msg := "服务器拒绝了 " + strconv.Itoa(len(rs)) + " 项修改（" + r.Error
	if r.Field != "" {
		msg += "：" + r.Field
	}
	return msg + "）"
}

// syncError says a server's refusal in the user's words.
func syncError(e error) error {
	var se *syncapi.Error
	if !errors.As(e, &se) {
		return e
	}
	switch se.Code {
	case syncapi.ErrBadCredentials:
		return errors.New("用户名或密码错误")
	case syncapi.ErrOTPRequired:
		return errors.New("这个账号需要动态口令")
	case syncapi.ErrBadTicket:
		return errors.New("登录码不对、已用过或已过期，请重新登录")
	case syncapi.ErrBrowserOnly:
		return errors.New("这个服务器只允许用浏览器登录")
	case syncapi.ErrRateLimited:
		return errors.New("登录失败次数过多，请稍后再试")
	case syncapi.ErrTokenRevoked, syncapi.ErrTokenInvalid:
		return syncengine.ErrSignedOut
	}
	return e
}

// SyncReadCertificate reads the certificate the server shows, for the user to check and pin.
func (p *Platform) SyncReadCertificate(server string) {
	p.operation(func(ctx context.Context) error {
		c, e := syncapi.ReadCertificate(ctx, server)
		if e != nil {
			return e
		}
		p.emit(appui.Event{SyncCert: &appui.SyncCert{Server: server, Fingerprint: c.Fingerprint, Trusted: c.Trusted}})
		return nil
	})
}
