package desktop

// Signing in to the sync server through the system browser (SYNC-PROTOCOL.md §3.1). The panel's page signs the
// user in and sends the browser to a listener on 127.0.0.1 with a ticket, which is traded for a device token
// over NextShell's own, pinned connection. The URL opened, the state, the ticket and the verifier are secrets:
// none of them may reach a message, a log or the page that answers the browser.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/syncapi"
)

// browserWait is how long the user has to finish in the browser; tests shorten it.
var browserWait = 10 * time.Minute

// quitGrace is how long an exchange on the wire may go on once the app quits; tests shorten it.
var quitGrace = 3 * time.Second

const browserCallback = "/callback"

var (
	errBrowserDenied  = errors.New("你在网页上拒绝了这次登录")
	errBrowserTimeout = errors.New("10 分钟内没有完成登录，请重新开始")
	errBrowserOpen    = errors.New("没能打开系统浏览器")
	errBrowserGone    = errors.New("这次登录已经结束")
	errNoBrowserLogin = errors.New("这个服务器不支持浏览器登录")
)

// browserAttempt is one sign-in through the browser, from the click to its token. It is also the handler of
// its listener.
type browserAttempt struct {
	server, pin string
	ctx         context.Context
	cancel      context.CancelFunc

	// Set before the listener serves.
	host  string // the listener's address, the only Host it answers to
	login syncapi.BrowserLogin

	answered atomic.Bool // the first valid answer is in: later ones are ignored
	answers  chan browserAnswer

	// Guarded by syncService.mu.
	state     string
	committed bool // the account is being saved: too late to cancel
}

// browserAnswer is what came of the page: a ticket, or that the user refused.
type browserAnswer struct {
	ticket string
	denied bool
	result chan error    // how it ended, for the page that brought it
	shown  chan struct{} // closed once that page is written; nil for a pasted ticket
}

// SetBrowser sets how a sign-in page is opened in the system browser, from any goroutine, and what brings
// NextShell back to the front after the sign-in.
func (p *Platform) SetBrowser(open func(string) error, raise func()) {
	p.mu.Lock()
	p.browserOpen, p.browserRaise = open, raise
	p.mu.Unlock()
}

// SyncBrowserSignIn starts a sign-in through the browser, in place of one already waiting. It returns at once;
// SyncOverview().Browser says how it stands.
func (p *Platform) SyncBrowserSignIn(server, pin string) {
	s := p.sync
	ctx, cancel := context.WithCancel(p.ctx)
	at := &browserAttempt{server: server, pin: pin, ctx: ctx, cancel: cancel, answers: make(chan browserAnswer, 1), state: appui.BrowserChecking}
	s.mu.Lock()
	old := s.browser
	if old != nil && old.committed { // signed in already, all but the message
		s.mu.Unlock()
		cancel()
		return
	}
	s.browser, s.browserLast = at, appui.BrowserSignIn{}
	s.mu.Unlock()
	if old != nil {
		old.cancel()
	}
	p.launch(func() {
		defer cancel()
		e := p.browserSignIn(at)
		s.mu.Lock()
		if s.browser == at { // not cancelled or replaced: those leave nothing to say
			s.browser = nil
			if e != nil {
				s.browserLast = appui.BrowserSignIn{Server: at.server, Error: syncError(e).Error()}
				if errors.Is(e, errNoBrowserLogin) {
					s.browserLast = appui.BrowserSignIn{Server: at.server, Only: syncapi.LoginPassword}
				}
			}
		}
		s.mu.Unlock()
		p.Invalidate()
	})
}

// SyncBrowserCancel gives the sign-in up and forgets how the last one ended. It reports whether there was one
// to give up: one whose account is already being saved goes through.
func (p *Platform) SyncBrowserCancel() bool { return p.endBrowser(appui.BrowserSignIn{}) }

// endBrowser is SyncBrowserCancel that leaves last as how the last one ended.
func (p *Platform) endBrowser(last appui.BrowserSignIn) bool {
	s := p.sync
	s.mu.Lock()
	at := s.browser
	s.browserLast = last
	if at == nil || at.committed {
		s.mu.Unlock()
		return false
	}
	s.browser = nil
	s.mu.Unlock()
	at.cancel()
	p.Invalidate()
	return true
}

// SyncBrowserReopen opens the page of the sign-in that waits once more.
func (p *Platform) SyncBrowserReopen() {
	at := p.browserWaiting()
	if at == nil {
		return
	}
	p.launch(func() {
		if e := p.openBrowser(at); e != nil && at.ctx.Err() == nil {
			p.emit(appui.Event{Message: e.Error()})
		}
	})
}

// SyncBrowserTicket takes a ticket the user pasted, as the panel's page shows it when the browser did not come
// back. One that cannot be a ticket is refused without spending anything.
func (p *Platform) SyncBrowserTicket(ticket string) error {
	ticket = strings.TrimSpace(ticket)
	if !validTicket(ticket) {
		return errors.New("登录码不完整，请重新复制")
	}
	at := p.browserWaiting()
	if at == nil || !at.take(browserAnswer{ticket: ticket, result: make(chan error, 1)}) {
		return errBrowserGone
	}
	return nil
}

// browserWaiting is the sign-in that waits for the browser, nil if none does.
func (p *Platform) browserWaiting() *browserAttempt {
	s := p.sync
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.browser == nil || s.browser.state != appui.BrowserWaiting {
		return nil
	}
	return s.browser
}

func (s *syncService) browserState(at *browserAttempt, state string) {
	s.mu.Lock()
	at.state = state
	s.mu.Unlock()
}

// commitBrowser is the point of no return: false means the attempt was cancelled or replaced, and its
// account must not be saved. After it, cancelling does nothing.
func (s *syncService) commitBrowser(at *browserAttempt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.browser != at || at.ctx.Err() != nil {
		return false
	}
	at.committed = true
	return true
}

// browserSignIn runs the attempt to its end. Only p.ctx and the attempt's own cancel bound the wait: it is no
// operation, which would end after 30 s.
func (p *Platform) browserSignIn(at *browserAttempt) error {
	c, e := syncapi.New(at.server, "", syncapi.Options{Pin: at.pin})
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(at.ctx, 30*time.Second)
	info, e := c.Info(ctx)
	cancel()
	if e != nil {
		return e
	}
	if !slices.Contains(info.Login, syncapi.LoginBrowser) {
		return errNoBrowserLogin
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0") // this computer only, and a port nobody can know beforehand
	if e != nil {
		return errors.New("无法在本机监听浏览器的返回")
	}
	at.host = ln.Addr().String()
	at.login = c.NewBrowserLogin(ln.Addr().(*net.TCPAddr).Port, deviceName())
	srv := &http.Server{
		Handler: at, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: time.Minute, // longer than the exchange the page waits for
		// Cookies do not mind the port: other programs' on 127.0.0.1 come along, so not too small.
		MaxHeaderBytes: 32 << 10,
		ErrorLog:       log.New(io.Discard, "", 0),
	}
	srv.SetKeepAlivesEnabled(false)
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, cappedConnKey{}, c)
	}
	served := make(chan struct{})
	go func() { defer close(served); srv.Serve(&cappedListener{Listener: ln}) }()
	defer func() { srv.Close(); <-served }()
	// A cancelled attempt stops listening at once, also while its exchange is on the wire.
	defer context.AfterFunc(at.ctx, func() { srv.Close() })()

	timer := time.NewTimer(browserWait)
	defer timer.Stop()
	p.sync.browserState(at, appui.BrowserWaiting)
	p.Invalidate()
	if e := p.openBrowser(at); e != nil {
		return e
	}
	var a browserAnswer
	select {
	case a = <-at.answers:
	case <-at.ctx.Done():
		return at.ctx.Err()
	case <-timer.C:
		if at.answered.CompareAndSwap(false, true) {
			return errBrowserTimeout
		}
		a = <-at.answers // one came in at the last moment
	}
	if a.denied {
		e = errBrowserDenied
	} else {
		p.sync.browserState(at, appui.BrowserExchanging)
		p.Invalidate()
		e = p.browserExchange(at, c, a.ticket)
	}
	a.result <- e
	if a.shown != nil { // the page is told how it ended before the listener goes
		select {
		case <-a.shown:
		case <-at.ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	if e == nil {
		p.mu.Lock()
		raise := p.browserRaise
		p.mu.Unlock()
		if raise != nil {
			raise()
		}
	}
	return e
}

// browserExchange trades the ticket for a token and signs in with it. The user's cancel does not cut the
// request short, and quitting only after quitGrace: the server may have added the device already, and only its
// answer lets it be removed again.
func (p *Platform) browserExchange(at *browserAttempt, c *syncapi.Client, ticket string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 30*time.Second)
	defer cancel()
	defer context.AfterFunc(p.ctx, func() {
		select {
		case <-ctx.Done():
		case <-time.After(quitGrace):
			cancel()
		}
	})()
	tok, e := c.LoginTicket(ctx, syncapi.TicketLogin{Ticket: ticket, Verifier: at.login.Verifier})
	if e != nil {
		return e
	}
	if e = at.ctx.Err(); e == nil {
		e = p.finishSignIn(ctx, c, at.server, at.pin, tok, func() bool { return p.sync.commitBrowser(at) })
	}
	if e != nil {
		// Nobody will use this token. Best effort, also while the app quits, which it must not hold up.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		c.RevokeDevice(ctx, tok.DeviceID)
	}
	return e
}

// openBrowser opens the attempt's page. The opener may wait for the UI thread, which may be waiting for this
// platform to shut down: the attempt's end lets go of it.
func (p *Platform) openBrowser(at *browserAttempt) error {
	p.mu.Lock()
	open := p.browserOpen
	p.mu.Unlock()
	if open == nil || model.ValidateTerminalURL(at.login.URL) != nil {
		return errBrowserOpen
	}
	done := make(chan error, 1)
	go func() { done <- open(at.login.URL) }()
	select {
	case e := <-done:
		if e != nil {
			return errBrowserOpen // the system's error names the URL
		}
		return nil
	case <-at.ctx.Done():
		return at.ctx.Err()
	}
}

// take hands a to the attempt; false means another answer was first, or the time is up.
func (at *browserAttempt) take(a browserAnswer) bool {
	if !at.answered.CompareAndSwap(false, true) {
		return false
	}
	at.answers <- a // has room for the one
	return true
}

// validTicket reports whether s has a ticket's form: 32 bytes in base64url.
func validTicket(s string) bool {
	b, e := base64.RawURLEncoding.DecodeString(s)
	return e == nil && len(b) == 32 && !strings.ContainsAny(s, "\r\n") // which the decoder skips
}

// ServeHTTP answers the browser's way back. Any page or program on this computer can send requests here, so
// what is not the answer this attempt waits for is refused and changes nothing.
func (at *browserAttempt) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", browserCSP)
	refuse := func(status int) { http.Error(w, http.StatusText(status), status) }
	switch {
	case r.Host != at.host: // a name that was made to point here (DNS rebinding)
		refuse(http.StatusForbidden)
		return
	case r.URL.Path != browserCallback:
		refuse(http.StatusNotFound)
		return
	case r.Method != http.MethodGet:
		refuse(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(at.login.State)) != 1 {
		refuse(http.StatusBadRequest)
		return
	}
	a := browserAnswer{ticket: q.Get("ticket"), denied: q.Get("error") == "access_denied", result: make(chan error, 1), shown: make(chan struct{})}
	if !a.denied && !validTicket(a.ticket) {
		refuse(http.StatusBadRequest)
		return
	}
	if !at.take(a) {
		refuse(http.StatusConflict)
		return
	}
	defer close(a.shown)
	if c, ok := r.Context().Value(cappedConnKey{}).(*cappedConn); ok {
		c.keep() // it waits for the exchange
	}
	e := errBrowserGone
	select {
	case e = <-a.result:
	case <-at.ctx.Done():
	}
	status, page := http.StatusOK, pageSignedIn
	switch {
	case a.denied:
		page = pageDenied
	case e != nil:
		status, page = http.StatusBadGateway, pageFailed
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(page)))
	w.WriteHeader(status)
	io.WriteString(w, page)
	http.NewResponseController(w).Flush()
}

// browserConns is how many connections the listener holds at a time.
const browserConns = 16

// cappedListener holds at most browserConns connections. One more closes the oldest rather than waiting: a
// program that fills the listener with idle connections then cannot keep the browser out, which sends its
// request as it connects. The connection that brought the answer is kept.
type cappedListener struct {
	net.Listener
	mu    sync.Mutex
	conns []*cappedConn // oldest first
}

type cappedConnKey struct{}

type cappedConn struct {
	net.Conn
	l    *cappedListener
	kept bool // guarded by l.mu
}

func (l *cappedListener) Accept() (net.Conn, error) {
	conn, e := l.Listener.Accept()
	if e != nil {
		return nil, e
	}
	c := &cappedConn{Conn: conn, l: l}
	var oldest *cappedConn
	l.mu.Lock()
	if len(l.conns) >= browserConns {
		// One is kept at most: only one answer is ever taken.
		if i := slices.IndexFunc(l.conns, func(c *cappedConn) bool { return !c.kept }); i >= 0 {
			oldest = l.conns[i]
			l.conns = slices.Delete(l.conns, i, i+1)
		}
	}
	l.conns = append(l.conns, c)
	l.mu.Unlock()
	if oldest != nil {
		oldest.Conn.Close()
	}
	return c, nil
}

func (c *cappedConn) keep() {
	c.l.mu.Lock()
	c.kept = true
	c.l.mu.Unlock()
}

func (c *cappedConn) Close() error {
	c.l.mu.Lock()
	c.l.conns = slices.DeleteFunc(c.l.conns, func(o *cappedConn) bool { return o == c })
	c.l.mu.Unlock()
	return c.Conn.Close()
}

// The pages the browser ends on: constants, so nothing of a request can be in them.
const browserStyle = `:root{color-scheme:light dark}body{font:16px/1.6 system-ui,sans-serif;margin:0;min-height:100vh;display:grid;place-items:center;text-align:center}h1{font-size:20px;margin:0 0 4px}p{margin:0;opacity:.7}`

var (
	browserCSP = "default-src 'none'; style-src 'sha256-" + styleHash() + "'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

	pageSignedIn = browserPage("已登录", "可以关掉这个页面，回到 NextShell")
	pageDenied   = browserPage("已拒绝这次登录", "NextShell 没有登录。可以关掉这个页面")
	pageFailed   = browserPage("没有登录成功", "请回到 NextShell 查看原因，再重新登录")
)

func styleHash() string {
	sum := sha256.Sum256([]byte(browserStyle))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func browserPage(title, text string) string {
	return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + title +
		` · NextShell</title><style>` + browserStyle + `</style></head><body><main><h1>` + title + `</h1><p>` + text + `</p></main></body></html>`
}
