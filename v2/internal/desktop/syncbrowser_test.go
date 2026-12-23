package desktop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
)

// browserRig is a platform, a reference server and a browser that only notes what it is told to open.
type browserRig struct {
	t      *testing.T
	p      *Platform
	ref    *syncref.Server
	server *httptest.Server
	pages  chan string
	raised chan struct{}
}

func newBrowserRig(t *testing.T, wrap func(http.Handler) http.Handler) *browserRig {
	t.Helper()
	r := &browserRig{t: t, ref: syncref.New(), pages: make(chan string, 8), raised: make(chan struct{}, 8)}
	r.ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	var h http.Handler = r.ref
	if wrap != nil {
		h = wrap(h)
	}
	r.server = httptest.NewServer(h)
	t.Cleanup(r.server.Close)
	r.p = desktopFixture(t)
	r.p.SetBrowser(func(u string) error { r.pages <- u; return nil }, func() { r.raised <- struct{}{} })
	return r
}

func (r *browserRig) state() appui.BrowserSignIn { return r.p.SyncOverview().Browser }

func (r *browserRig) until(what string, ok func() bool) {
	r.t.Helper()
	for range 3000 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("%s: never came; state %q error %q", what, r.state().State, r.state().Error)
}

// page is a page the browser was told to open.
type browserPageOpened struct {
	raw, host, state string
}

func (r *browserRig) opened() browserPageOpened {
	r.t.Helper()
	select {
	case raw := <-r.pages:
		u, e := url.Parse(raw)
		if e != nil {
			r.t.Fatal(e)
		}
		q := u.Query()
		return browserPageOpened{raw: raw, host: "127.0.0.1:" + q.Get("port"), state: q.Get("state")}
	case <-time.After(30 * time.Second):
		r.t.Fatal("no page was opened")
	}
	panic("unreachable")
}

func (r *browserRig) start() browserPageOpened {
	r.t.Helper()
	r.p.SyncBrowserSignIn(r.server.URL, "")
	return r.opened()
}

func (r *browserRig) approve(g browserPageOpened) string {
	r.t.Helper()
	ticket, e := r.ref.Approve("alice", g.raw)
	if e != nil {
		r.t.Fatal(e)
	}
	return ticket
}

type reply struct {
	status int
	body   string
	header http.Header
}

// visit sends the browser to the listener.
func (g browserPageOpened) visit(t *testing.T, method, path, host string, q url.Values) reply {
	t.Helper()
	req, _ := http.NewRequest(method, "http://"+g.host+path+"?"+q.Encode(), nil)
	if host != "" {
		req.Host = host
	}
	c := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 30 * time.Second}
	resp, e := c.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, string(b), resp.Header}
}

func (g browserPageOpened) callback(t *testing.T, state, ticket string) reply {
	t.Helper()
	return g.visit(t, "GET", "/callback", "", url.Values{"state": {state}, "ticket": {ticket}})
}

// gone checks that nothing listens for g any more and no goroutine of an attempt is left.
func (r *browserRig) gone(g browserPageOpened) {
	r.t.Helper()
	r.until("the listener's end", func() bool {
		c, e := net.DialTimeout("tcp", g.host, time.Second)
		if e == nil {
			c.Close()
		}
		return e != nil
	})
	r.until("the goroutines' end", func() bool {
		buf := make([]byte, 1<<20)
		s := string(buf[:runtime.Stack(buf, true)])
		return !strings.Contains(s, "browserSignIn") && !strings.Contains(s, "browserAttempt")
	})
}

func (r *browserRig) devices() int {
	r.t.Helper()
	c, _ := syncapi.New(r.server.URL, "", syncapi.Options{})
	if _, e := c.Login(context.Background(), syncapi.DeviceLogin{User: "alice", Password: "alice-pw", DeviceName: "counter"}); e != nil {
		r.t.Fatal(e)
	}
	ds, e := c.Devices(context.Background())
	if e != nil {
		r.t.Fatal(e)
	}
	n := 0
	for _, d := range ds {
		if d.Name != "counter" {
			n++
		}
	}
	return n
}

// Stray requests, a wrong Host and a wrong state are turned away without ending the wait; then the right answer
// signs in, and only then does the page say so.
func TestBrowserSignIn(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	if s := r.state(); s.State != appui.BrowserWaiting || s.Server != r.server.URL {
		t.Fatalf("%+v", s)
	}
	ticket := r.approve(g)
	ok := url.Values{"state": {g.state}, "ticket": {ticket}}
	_, port, _ := net.SplitHostPort(g.host)
	for name, got := range map[string]struct {
		r    reply
		want int
	}{
		"favicon":         {g.visit(t, "GET", "/favicon.ico", "", nil), 404},
		"root":            {g.visit(t, "GET", "/", "", ok), 404},
		"below":           {g.visit(t, "GET", "/callback/", "", ok), 404},
		"post":            {g.visit(t, "POST", "/callback", "", ok), 405},
		"head":            {g.visit(t, "HEAD", "/callback", "", ok), 405},
		"rebound name":    {g.visit(t, "GET", "/callback", "evil.example:"+port, ok), 403},
		"localhost":       {g.visit(t, "GET", "/callback", "localhost:"+port, ok), 403},
		"no port":         {g.visit(t, "GET", "/callback", "127.0.0.1", ok), 403},
		"wrong state":     {g.callback(t, "<script>wrong", ticket), 400},
		"no state":        {g.visit(t, "GET", "/callback", "", url.Values{"ticket": {ticket}}), 400},
		"refused, forged": {g.visit(t, "GET", "/callback", "", url.Values{"error": {"access_denied"}}), 400},
		"no ticket":       {g.callback(t, g.state, ""), 400},
		"not a ticket":    {g.callback(t, g.state, "<b>x</b>"), 400},
	} {
		if got.r.status != got.want {
			t.Errorf("%s: %d, want %d", name, got.r.status, got.want)
		}
		checkPage(t, name, got.r, g.state, ticket, "<script>", "<b>")
	}
	if r.state().State != appui.BrowserWaiting || r.p.SyncOverview().SignedIn {
		t.Fatal("a stray request ended the wait")
	}
	a := g.callback(t, g.state, ticket)
	if a.status != 200 || !strings.Contains(a.body, "已登录") || !strings.Contains(a.body, "可以关掉这个页面，回到 NextShell") {
		t.Fatal(a.status, a.body)
	}
	checkPage(t, "success", a, g.state, ticket)
	if !strings.Contains(a.header.Get("Content-Type"), "text/html") {
		t.Fatal(a.header)
	}
	o := r.p.SyncOverview()
	if !o.SignedIn || o.User != "alice" || o.Role != syncapi.RoleAdmin || o.Server != r.server.URL {
		t.Fatalf("the page said it was signed in: %+v", o)
	}
	awaitEvent(t, r.p, func(e appui.Event) bool { return e.Message == "已登录同步服务器：alice" })
	select {
	case <-r.raised:
	case <-time.After(30 * time.Second):
		t.Fatal("NextShell was not brought back")
	}
	r.gone(g)
}

func checkPage(t *testing.T, name string, r reply, secrets ...string) {
	t.Helper()
	h := r.header
	if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("%s: headers %v", name, h)
	}
	for _, s := range secrets {
		if strings.Contains(r.body, s) {
			t.Errorf("%s: the page repeats the request", name)
		}
	}
}

func TestBrowserSignInDenied(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	a := g.visit(t, "GET", "/callback", "", url.Values{"state": {g.state}, "error": {"access_denied"}})
	if a.status != 200 || !strings.Contains(a.body, "已拒绝这次登录") {
		t.Fatal(a.status, a.body)
	}
	r.until("the refusal", func() bool { return r.state().Error == "你在网页上拒绝了这次登录" })
	if r.p.SyncOverview().SignedIn || len(r.raised) != 0 {
		t.Fatal("signed in, or brought to the front")
	}
	r.gone(g)
}

// The page waits for the exchange, and tells when it failed; nothing secret is in the reason.
func TestBrowserSignInExchangeFails(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	ticket := syncapi.Challenge("a ticket nobody issued")
	a := g.callback(t, g.state, ticket)
	if a.status != 502 || !strings.Contains(a.body, "没有登录成功") || strings.Contains(a.body, "已登录") {
		t.Fatal(a.status, a.body)
	}
	r.until("the failure", func() bool { return strings.Contains(r.state().Error, "登录码不对") })
	if e := r.state().Error; strings.Contains(e, ticket) || strings.Contains(e, g.state) {
		t.Fatal("a secret in", e)
	}
	r.gone(g)

	// The server falls silent during the exchange.
	g = r.start()
	ticket = r.approve(g)
	r.server.Close()
	if a = g.callback(t, g.state, ticket); a.status != 502 {
		t.Fatal(a.status)
	}
	r.until("the failure", func() bool { return r.state().Error != "" })
	if e := r.state().Error; strings.Contains(e, ticket) || strings.Contains(e, g.state) || strings.Contains(e, "challenge") {
		t.Fatal("a secret in", e)
	}
	r.gone(g)
}

func TestBrowserSignInPastedCode(t *testing.T) {
	r := newBrowserRig(t, nil)
	if e := r.p.SyncBrowserTicket(syncapi.Challenge("x")); e == nil {
		t.Fatal("a code was taken with nothing waiting")
	}
	g := r.start()
	for _, s := range []string{"", "half", strings.Repeat("A", 42), strings.Repeat("A", 44), strings.Repeat("!", 43)} {
		if e := r.p.SyncBrowserTicket(s); e == nil || r.state().State != appui.BrowserWaiting {
			t.Fatalf("%q: %v", s, e)
		}
	}
	if e := r.p.SyncBrowserTicket(syncapi.Challenge("wrong code")); e != nil {
		t.Fatal(e)
	}
	r.until("the wrong code's answer", func() bool { return strings.Contains(r.state().Error, "登录码不对、已用过或已过期") })
	r.gone(g)
	g = r.start() // again from the start
	if r.state().Error != "" {
		t.Fatal("the last error is still there")
	}
	if e := r.p.SyncBrowserTicket(" \n" + r.approve(g) + "\t "); e != nil {
		t.Fatal(e)
	}
	r.until("the sign-in", func() bool { return r.p.SyncOverview().SignedIn })
	r.gone(g)
}

func TestBrowserSignInCancelled(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	ticket := r.approve(g)
	if !r.p.SyncBrowserCancel() || r.p.SyncBrowserCancel() {
		t.Fatal("cancel reports what it did wrongly")
	}
	if s := r.state(); s != (appui.BrowserSignIn{}) {
		t.Fatalf("%+v", s)
	}
	r.gone(g)
	if r.p.SyncBrowserTicket(ticket) == nil {
		t.Fatal("a cancelled sign-in took a code")
	}
	if s := r.p.SyncOverview(); s.SignedIn || s.Browser.Error != "" {
		t.Fatalf("%+v", s)
	}
}

// Cancelled while the server already answers: no account stays here, nor the device there.
func TestBrowserSignInCancelledDuringTheExchange(t *testing.T) {
	for _, at := range []string{"/auth/ticket", "/me"} {
		t.Run(at, func(t *testing.T) {
			entered, release := make(chan struct{}, 1), make(chan struct{})
			r := newBrowserRig(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
					if strings.HasSuffix(q.URL.Path, at) {
						entered <- struct{}{}
						<-release
					}
					next.ServeHTTP(w, q)
				})
			})
			g := r.start()
			if e := r.p.SyncBrowserTicket(r.approve(g)); e != nil {
				t.Fatal(e)
			}
			<-entered
			if !r.p.SyncBrowserCancel() {
				t.Fatal("too late to cancel?")
			}
			r.until("the listener's end while the exchange hangs", func() bool {
				c, e := net.DialTimeout("tcp", g.host, time.Second)
				if e == nil {
					c.Close()
				}
				return e != nil
			})
			close(release)
			r.gone(g)
			if o := r.p.SyncOverview(); o.SignedIn || o.Browser != (appui.BrowserSignIn{}) {
				t.Fatalf("%+v", o)
			}
			if n := r.devices(); n != 0 {
				t.Fatal("the server keeps the device of a cancelled sign-in")
			}
			if len(r.raised) != 0 {
				t.Fatal("brought to the front")
			}
		})
	}
}

func TestBrowserSignInTimesOut(t *testing.T) {
	old := browserWait
	browserWait = 50 * time.Millisecond
	defer func() { browserWait = old }()
	r := newBrowserRig(t, nil)
	g := r.start()
	r.until("the time's end", func() bool { return r.state().Error == errBrowserTimeout.Error() })
	r.gone(g)
}

// Starting again replaces the sign-in that waits: its page is no good any more.
func TestBrowserSignInRestarted(t *testing.T) {
	r := newBrowserRig(t, nil)
	first := r.start()
	second := r.start()
	if first.state == second.state || first.host == second.host {
		t.Fatal("the second sign-in reuses the first")
	}
	if a := second.callback(t, first.state, r.approve(first)); a.status != 400 {
		t.Fatal("the first sign-in's answer:", a.status)
	}
	if a := second.callback(t, second.state, r.approve(second)); a.status != 200 {
		t.Fatal(a.status, a.body)
	}
	if !r.p.SyncOverview().SignedIn {
		t.Fatal("not signed in")
	}
	r.gone(first)
	r.gone(second)
}

// The first valid answer wins; a second one, even valid, is turned away.
func TestBrowserSignInSecondAnswer(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if strings.HasSuffix(q.URL.Path, "/auth/ticket") {
				entered <- struct{}{}
				<-release
			}
			next.ServeHTTP(w, q)
		})
	})
	g := r.start()
	ticket, other := r.approve(g), r.approve(g)
	won := make(chan reply, 1)
	go func() { defer close(won); won <- g.callback(t, g.state, ticket) }()
	<-entered
	if s := r.state().State; s != appui.BrowserExchanging {
		t.Fatal(s)
	}
	if a := g.callback(t, g.state, other); a.status != 409 {
		t.Fatal(a.status)
	}
	select {
	case a := <-won:
		t.Fatal("the page was answered before the exchange ended:", a.body)
	default:
	}
	close(release)
	if a := <-won; a.status != 200 {
		t.Fatal(a.status)
	}
	r.gone(g)
}

func TestBrowserSignInQuit(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	r.p.Shutdown()
	r.gone(g)
}

// The opener may wait for the UI thread, which waits for Shutdown.
func TestBrowserSignInQuitWhileOpening(t *testing.T) {
	r := newBrowserRig(t, nil)
	stuck, opening := make(chan struct{}), make(chan struct{})
	defer close(stuck)
	r.p.SetBrowser(func(string) error { close(opening); <-stuck; return nil }, nil)
	r.p.SyncBrowserSignIn(r.server.URL, "")
	<-opening
	done := make(chan struct{})
	go func() { r.p.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("quitting waits for the browser to open")
	}
}

func TestBrowserSignInCannotOpen(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.p.SetBrowser(func(u string) error { return errors.New("no application can open " + u) }, nil)
	r.p.SyncBrowserSignIn(r.server.URL, "")
	r.until("the failure", func() bool { return r.state().Error == "没能打开系统浏览器" })
}

func TestBrowserSignInReopens(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.p.SyncBrowserReopen() // nothing waits: nothing happens
	g := r.start()
	r.p.SyncBrowserReopen()
	if again := r.opened(); again != g {
		t.Fatal("another page was opened")
	}
}

// A server of before the browser way is asked for a password; one that takes only the browser is sent none.
func TestSignInFollowsWhatTheServerTakes(t *testing.T) {
	posts := make(chan string, 8)
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Method == "POST" {
				posts <- q.URL.Path
			}
			next.ServeHTTP(w, q)
		})
	})
	r.ref.Login = []string{syncapi.LoginPassword}
	r.p.SyncBrowserSignIn(r.server.URL, "")
	r.until("the fallback", func() bool { return r.state().Only == syncapi.LoginPassword })
	if s := r.state(); s.State != "" || s.Error != "" || s.Server != r.server.URL || len(r.pages) != 0 {
		t.Fatalf("%+v", s)
	}
	r.ref.Login = []string{syncapi.LoginBrowser}
	r.p.SyncSignIn(r.server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, r.p, func(e appui.Event) bool { return e.Message == "这个服务器只允许用浏览器登录" })
	if s := r.state(); s.Only != syncapi.LoginBrowser || s.Error == "" {
		t.Fatalf("%+v", s)
	}
	if len(posts) != 0 {
		t.Fatal("the password was sent", <-posts)
	}
}

// The pin is checked at /info, before a page is opened, and again on the connection that carries the ticket.
func TestBrowserSignInPinned(t *testing.T) {
	r := newBrowserRig(t, nil)
	var swapped atomic.Pointer[tls.Config] // once set, the certificate of every new connection
	var tickets atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if strings.HasSuffix(q.URL.Path, "/auth/ticket") {
			tickets.Add(1)
		}
		r.ref.ServeHTTP(w, q)
	}))
	srv.Config.SetKeepAlivesEnabled(false) // each request shakes hands anew
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return swapped.Load(), nil }}
	srv.StartTLS()
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])

	r.p.SyncBrowserSignIn(srv.URL, strings.Repeat("0", 64))
	r.until("the refusal", func() bool { return strings.Contains(r.state().Error, "指纹不符") })
	if len(r.pages) != 0 {
		t.Fatal("a page was opened")
	}

	r.p.SyncBrowserSignIn(srv.URL, pin)
	g := r.opened()
	swapped.Store(&tls.Config{Certificates: []tls.Certificate{otherCertificate(t)}}) // someone stepped in since
	if a := g.callback(t, g.state, r.approve(g)); a.status != 502 {
		t.Fatal(a.status)
	}
	r.until("the refusal of the exchange", func() bool { return strings.Contains(r.state().Error, "指纹不符") })
	if tickets.Load() != 0 {
		t.Fatal("the ticket went to a server with another certificate")
	}
	r.gone(g)

	swapped.Store(nil)
	r.p.SyncBrowserSignIn(srv.URL, pin)
	g = r.opened()
	if a := g.callback(t, g.state, r.approve(g)); a.status != 200 {
		t.Fatal(a.status, r.state().Error)
	}
	if o := r.p.SyncOverview(); !o.SignedIn || o.Pin != pin || tickets.Load() != 1 {
		t.Fatalf("%+v, %d tickets", o, tickets.Load())
	}
}

func otherCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// After the fallback, a refused password leaves the password way known; another server, or asking again, forgets it.
func TestRefusedPasswordKeepsThePasswordWay(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.ref.Login = []string{syncapi.LoginPassword}
	fallBack := func() {
		t.Helper()
		r.p.SyncBrowserSignIn(r.server.URL, "")
		r.until("the fallback", func() bool { return r.state().Only == syncapi.LoginPassword })
	}
	want := appui.BrowserSignIn{Server: r.server.URL, Only: syncapi.LoginPassword}
	fallBack()
	r.p.SyncSignIn(r.server.URL, "", "alice", "wrong", "")
	if s := r.state(); s != want {
		t.Fatalf("while signing in: %+v", s)
	}
	awaitEvent(t, r.p, func(e appui.Event) bool { return e.Message == "用户名或密码错误" })
	if s := r.state(); s != want {
		t.Fatalf("after a wrong password: %+v", s)
	}
	r.p.SyncBrowserCancel() // 改用浏览器登录, or another address
	if s := r.state(); s != (appui.BrowserSignIn{}) {
		t.Fatalf("not forgotten: %+v", s)
	}
	fallBack()
	r.p.SyncSignIn("http://127.0.0.1:1", "", "alice", "pw", "")
	if s := r.state(); s != (appui.BrowserSignIn{}) {
		t.Fatalf("carried to another server: %+v", s)
	}
	awaitEvent(t, r.p, func(e appui.Event) bool { return e.Message != "" })
	// The server changed its mind since: browser-only wins.
	fallBack()
	r.ref.Login = []string{syncapi.LoginBrowser}
	r.p.SyncSignIn(r.server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, r.p, func(e appui.Event) bool { return e.Message == "这个服务器只允许用浏览器登录" })
	if s := r.state(); s.Only != syncapi.LoginBrowser {
		t.Fatalf("%+v", s)
	}
}

// Quitting lets the exchange on the wire end, so that the device the server has just added is removed again.
func TestBrowserSignInQuitDuringTheExchange(t *testing.T) {
	added, release := make(chan struct{}), make(chan struct{})
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if !strings.HasSuffix(q.URL.Path, "/auth/ticket") {
				next.ServeHTTP(w, q)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, q)
			close(added)
			<-release
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
		})
	})
	g := r.start()
	if e := r.p.SyncBrowserTicket(r.approve(g)); e != nil {
		t.Fatal(e)
	}
	<-added
	if r.devices() != 1 {
		t.Fatal("the server has no device yet")
	}
	done := make(chan struct{})
	go func() { r.p.Shutdown(); close(done) }()
	<-r.p.ctx.Done()
	time.Sleep(200 * time.Millisecond) // the answer is on its way: time for a request cut short to show
	close(release)
	<-done
	if n := r.devices(); n != 0 {
		t.Fatal("quitting left a device on the server")
	}
	r.gone(g)
}

// A server that never answers holds quitting up for the grace only.
func TestBrowserSignInQuitWithASilentServer(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if strings.HasSuffix(q.URL.Path, "/auth/ticket") {
				close(entered)
				<-release
			}
			next.ServeHTTP(w, q)
		})
	})
	r.p.sync.quitGrace = 20 * time.Millisecond
	g := r.start()
	r.p.SyncBrowserTicket(r.approve(g))
	<-entered
	r.p.Shutdown() // returns while the server still hangs
	close(release)
	r.gone(g)
}

// Two sign-ins never overlap while they set the account, and the second does not replace the first's.
func TestSignInsSetTheAccountOneAtATime(t *testing.T) {
	r := newBrowserRig(t, nil)
	r.ref.AddAccount("bob", "bob-pw", syncapi.RoleMember)
	var inside, overlaps atomic.Int32
	r.p.sync.signInAccount = func() {
		if inside.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(50 * time.Millisecond) // long enough for the other to come in, were it let
		inside.Add(-1)
	}
	defer r.p.Shutdown()
	for range 3 {
		r.p.SyncSignIn(r.server.URL, "", "alice", "alice-pw", "")
		r.p.SyncSignIn(r.server.URL, "", "bob", "bob-pw", "")
		for range 2 {
			awaitEvent(t, r.p, func(e appui.Event) bool {
				return strings.HasPrefix(e.Message, "已登录同步服务器") || e.Message == errOtherAccount.Error()
			})
		}
		if overlaps.Load() != 0 {
			t.Fatal("two sign-ins set the account at once")
		}
		// What is here in the end is one account's alone.
		user := r.p.SyncOverview().User
		c, _ := syncapi.New(r.server.URL, "", syncapi.Options{})
		if _, e := c.Login(context.Background(), syncapi.DeviceLogin{User: user, Password: user + "-pw"}); e != nil {
			t.Fatal(e)
		}
		theirs, e := c.Spaces(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		r.until("the account's space", func() bool { return len(r.p.SyncOverview().Spaces) > 0 })
		for _, sp := range r.p.SyncOverview().Spaces {
			if !slices.ContainsFunc(theirs, func(o syncapi.Space) bool { return o.ID == sp.ID }) {
				t.Fatalf("a space of the other account is under %s", user)
			}
		}
	}
}

// A sign-in cancelled while another one holds the account does not go through once its turn comes.
func TestBrowserSignInCancelledWhileWaitingItsTurn(t *testing.T) {
	asked := make(chan struct{}, 8)
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			next.ServeHTTP(w, q)
			if strings.HasSuffix(q.URL.Path, "/me") {
				asked <- struct{}{}
			}
		})
	})
	r.p.sync.account.Lock()
	g := r.start()
	if e := r.p.SyncBrowserTicket(r.approve(g)); e != nil {
		t.Fatal(e)
	}
	<-asked
	if !r.p.SyncBrowserCancel() {
		t.Fatal("committed before its turn")
	}
	r.p.sync.account.Unlock()
	r.gone(g)
	if r.p.SyncOverview().SignedIn || r.devices() != 0 {
		t.Fatal("a cancelled sign-in went through")
	}
}

// The listener holds 16 connections: one more closes the oldest, but never the one with the answer.
func TestCappedListener(t *testing.T) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	l := &cappedListener{Listener: ln}
	defer l.Close()
	var here, there []net.Conn
	connect := func() {
		t.Helper()
		c, e := net.Dial("tcp", ln.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		s, e := l.Accept()
		if e != nil {
			t.Fatal(e)
		}
		here, there = append(here, s), append(there, c)
	}
	defer func() {
		for i := range here {
			here[i].Close()
			there[i].Close()
		}
	}()
	for range browserConns {
		connect()
	}
	here[0].(*cappedConn).keep()
	connect()
	connect()
	if len(l.conns) != browserConns {
		t.Fatal(len(l.conns))
	}
	for i := range here {
		_, e := here[i].Write([]byte("x"))
		if closed := i == 1 || i == 2; (e != nil) != closed {
			t.Errorf("connection %d: %v", i, e)
		}
	}
	here[5].Close()
	connect()
	if len(l.conns) != browserConns || l.conns[0] != here[0] {
		t.Fatal("a closed connection still counts, or the kept one is gone")
	}
}

// A program that fills the listener with idle connections keeps the browser out neither before nor during the
// exchange.
func TestBrowserSignInThroughAFullListener(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := newBrowserRig(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if strings.HasSuffix(q.URL.Path, "/auth/ticket") {
				close(entered)
				<-release
			}
			next.ServeHTTP(w, q)
		})
	})
	g := r.start()
	fill := func() {
		for range 3 * browserConns {
			c, e := net.Dial("tcp", g.host)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { c.Close() })
		}
	}
	fill()
	ticket := r.approve(g)
	won := make(chan reply, 1)
	go func() { defer close(won); won <- g.callback(t, g.state, ticket) }()
	<-entered
	fill()
	// Answered, so every connection of the fill was accepted before it.
	if a := g.callback(t, "wrong", ticket); a.status != 400 {
		t.Fatal(a.status)
	}
	close(release)
	if a := <-won; a.status != 200 {
		t.Fatal(a.status)
	}
	r.gone(g)
}

// A password sign-in ends the one that waits for the browser.
func TestPasswordSignInEndsTheBrowserOne(t *testing.T) {
	r := newBrowserRig(t, nil)
	g := r.start()
	r.p.SyncSignIn(r.server.URL, "", "alice", "alice-pw", "")
	awaitEvent(t, r.p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	r.gone(g)
	if ways := []string{r.state().State, r.state().Error}; slices.ContainsFunc(ways, func(s string) bool { return s != "" }) {
		t.Fatal(ways)
	}
}
