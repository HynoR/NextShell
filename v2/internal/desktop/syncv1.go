package desktop

// Sync with a cloud SSH panel (Sync API v1): sign in with a server account, then keep every space it
// shows this account in step in the background: pull every 30 s, push within ~2 s of a local change,
// back off to 5 min while the server fails.

import (
	"context"
	"errors"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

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
	mu       sync.Mutex
	engine   *syncengine.Engine
	cancel   context.CancelFunc
	done     chan struct{} // closed when the loop has returned
	kick     chan struct{}
	state    string // idle, syncing, error, signed_out
	err      string
	last     time.Time
	conflict int // conflict copies made since sign-in
	// signingOut is set while SyncSignOut runs: the account is still saved during the revoke, and a loop
	// started then (立即同步, SyncCopy) would write the removed spaces back after SignOutSync.
	signingOut bool
	// stops counts stopSync calls: a startSync that read the account before one of them (sign-out, a switch
	// to another account) holds a stale token and must not install its loop afterwards.
	stops int
}

func (p *Platform) SyncOverview() appui.SyncOverview {
	s := p.sync
	a, _, ok, e := p.store.SyncAccount()
	out := appui.SyncOverview{SignedIn: ok}
	if e != nil {
		out.Error = e.Error()
		return out
	}
	if !ok {
		return out
	}
	out.Server, out.User, out.Role, out.Pin = a.Server, a.User, a.Role, a.Pin
	out.Spaces, _ = p.store.SyncSpaces()
	s.mu.Lock()
	defer s.mu.Unlock()
	out.State, out.Error, out.ConflictCopies = s.state, s.err, s.conflict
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
	h = strings.TrimSuffix(h, ".local")
	if h == "" {
		return "NextShell"
	}
	return "NextShell · " + h
}

// SyncSignIn signs this device in; a password is used once and never kept.
func (p *Platform) SyncSignIn(server, pin, user, password, otp string) {
	p.operation(func(ctx context.Context) error {
		c, e := syncapi.New(server, "", syncapi.Options{Pin: pin})
		if e != nil {
			return e
		}
		if _, e := c.Info(ctx); e != nil {
			return syncError(e)
		}
		tok, e := c.Login(ctx, syncapi.DeviceLogin{User: strings.TrimSpace(user), Password: password, DeviceName: deviceName(), OTP: otp})
		if e != nil {
			return syncError(e)
		}
		me, e := c.Me(ctx)
		if e != nil {
			return syncError(e)
		}
		if old, _, ok, _ := p.store.SyncAccount(); ok && (old.Server != server || old.AccountID != tok.Account.ID) {
			p.stopSync()
			if _, e := p.store.SignOutSync(false); e != nil { // another account's spaces do not stay
				return e
			}
		}
		acc := storage.SyncAccount{Server: server, Pin: pin, AccountID: tok.Account.ID, User: tok.Account.Name, Role: me.Role, DeviceID: tok.DeviceID}
		if e := p.store.SaveSyncAccount(acc, tok.Token); e != nil {
			return e
		}
		p.startSync()
		p.emit(appui.Event{Message: "已登录同步服务器：" + tok.Account.Name})
		return nil
	})
}

// SyncSignOut forgets the account and every synced space on this device, then revokes the device on the
// server when it can; local hosts stay. With keep, what the personal space holds joins them.
func (p *Platform) SyncSignOut(keep bool) {
	p.operation(func(ctx context.Context) error {
		s := p.sync
		signingOut := func(on bool) {
			s.mu.Lock()
			s.signingOut = on
			s.stops++ // a start that read the account before it went installs nothing (startSync)
			s.mu.Unlock()
		}
		signingOut(true)
		p.stopSync()
		a, tok, ok, _ := p.store.SyncAccount()
		kept, e := p.store.SignOutSync(keep)
		signingOut(false)
		if e != nil { // still signed in, with everything there
			p.startSync()
			return e
		}
		p.renamed(kept.IDs)
		s.mu.Lock()
		s.state, s.err, s.last, s.conflict = "", "", time.Time{}, 0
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
	p.launch(func() {
		defer close(done)
		p.syncLoop(ctx, s, kick)
		if syncLoopExited != nil {
			syncLoopExited()
		}
	})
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
		s.conflict += len(rep.ConflictCopies)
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
				p.emit(appui.Event{Message: "服务器不认识这台设备的同步登录（面板可能重装或恢复过数据），本机上的同步空间已保留。要重新登录，请先在「设置 → 云同步」退出登录，退出时可以在本机保留个人空间的主机"})
				return
			}
			// This device was revoked on the panel, most often because the computer was lost or its
			// user left. Its shared hosts and passwords must not stay here
			// (Sync API v1 §3: the client forgets the token).
			kept, e := p.store.ForgetRevokedSync()
			msg := "这台设备的同步登录已失效（已在服务器上注销），本机上的同步空间已移除。需要时请在「设置 → 云同步」重新登录"
			if e != nil {
				msg = "这台设备的同步登录已失效，但移除本机同步空间时出错：" + e.Error()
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
