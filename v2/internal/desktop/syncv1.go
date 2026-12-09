package desktop

// Sync with a cloud SSH panel (Sync API v1): sign in with a server account, then keep every space it
// shows this account in step in the background: pull every 30 s, push within ~2 s of a local change,
// back off to 5 min while the server fails.

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncapi"
	"nextshell.dev/v2/internal/syncengine"
)

// syncLoopExited, set by tests, runs as the loop returns.
var syncLoopExited func()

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
}

func (p *Platform) syncSvc() *syncService {
	p.featureMu.Lock()
	defer p.featureMu.Unlock()
	if p.sync == nil {
		p.sync = &syncService{}
	}
	return p.sync
}

func (p *Platform) SyncOverview() appui.SyncOverview {
	s := p.syncSvc()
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
		info, e := c.Info(ctx)
		if e != nil {
			return syncError(e)
		}
		_ = info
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
			if e := p.store.SignOutSync(); e != nil { // another account's spaces do not stay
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

// SyncSignOut revokes this device on the server when it can, then forgets the account and every
// synced space on this device; local hosts stay.
func (p *Platform) SyncSignOut() {
	p.operation(func(ctx context.Context) error {
		p.stopSync()
		if a, tok, ok, _ := p.store.SyncAccount(); ok {
			if c, e := syncapi.New(a.Server, tok, syncapi.Options{Pin: a.Pin}); e == nil {
				c.RevokeDevice(ctx, a.DeviceID) // best effort: offline sign-out still forgets the token
			}
		}
		if e := p.store.SignOutSync(); e != nil {
			return e
		}
		s := p.syncSvc()
		s.mu.Lock()
		s.state, s.err, s.last, s.conflict = "", "", time.Time{}, 0
		s.mu.Unlock()
		p.emit(appui.Event{Message: "已退出同步，已移除本机上的同步空间", Synced: true})
		return nil
	})
}

// SyncNow runs a sync at once.
func (p *Platform) SyncNow() {
	s := p.syncSvc()
	s.mu.Lock()
	kick := s.kick
	s.mu.Unlock()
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

// startSync starts the background loop for the saved account, if any.
func (p *Platform) startSync() {
	a, tok, ok, e := p.store.SyncAccount()
	if e != nil || !ok || tok == "" {
		return
	}
	c, e := syncapi.New(a.Server, tok, syncapi.Options{Pin: a.Pin})
	if e != nil {
		return
	}
	p.stopSync()
	s := p.syncSvc()
	ctx, cancel := context.WithCancel(p.ctx)
	kick, done := make(chan struct{}, 1), make(chan struct{})
	s.mu.Lock()
	s.engine, s.cancel, s.done, s.kick, s.state, s.err = &syncengine.Engine{Store: p.store, Client: c}, cancel, done, kick, "idle", ""
	s.mu.Unlock()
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
	s := p.syncSvc()
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done, s.kick, s.engine = nil, nil, nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (p *Platform) syncLoop(ctx context.Context, s *syncService, kick chan struct{}) {
	wait := time.Duration(0)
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
		changed := rep.Pulled > 0 || len(rep.Dropped) > 0 || len(rep.ConflictCopies) > 0
		switch {
		case len(rep.ConflictCopies) > 0:
			p.emit(appui.Event{Message: "同步时有修改冲突：服务器版本已保留，本机的修改另存为「（冲突副本）」", Synced: true})
		case len(rep.Dropped) > 0:
			p.emit(appui.Event{Message: "已无权访问空间「" + strings.Join(rep.Dropped, "」「") + "」，本机副本已移除", Synced: true})
		case changed:
			p.emit(appui.Event{Synced: true})
		default:
			p.Invalidate()
		}
		if state == "signed_out" {
			p.emit(appui.Event{Message: "同步登录已失效（设备可能已被注销），请在设置 → 云同步重新登录"})
			return
		}
		switch {
		case e != nil:
			wait = min(max(wait*2, 15*time.Second), syncBackoff)
		default:
			wait = 0
		}
		next := syncEvery
		if wait > 0 {
			next = wait
		}
		timer.Reset(next)
	}
}

func rejectedText(rs []syncengine.Rejection) string {
	r := rs[0]
	msg := "服务器拒绝了 " + itoa(len(rs)) + " 项修改（" + r.Error
	if r.Field != "" {
		msg += "：" + r.Field
	}
	return msg + "）"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// syncError says a server's refusal in the user's words.
func syncError(e error) error {
	var se *syncapi.Error
	if !errors.As(e, &se) {
		return e
	}
	switch se.Code {
	case syncapi.ErrBadCredentials:
		return errors.New("用户名或密码不对")
	case syncapi.ErrOTPRequired:
		return errors.New("这个账号需要动态口令")
	case syncapi.ErrRateLimited:
		return errors.New("登录失败次数过多，请稍后再试")
	case syncapi.ErrTokenRevoked, syncapi.ErrTokenInvalid:
		return syncengine.ErrSignedOut
	}
	return e
}
