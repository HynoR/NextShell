package syncref_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/syncapi"
	"nextshell.dev/v2/synctest"
)

func server(t *testing.T) (*syncref.Server, synctest.Env) {
	t.Helper()
	s := syncref.New()
	for _, a := range []struct{ name, role string }{{"alice", syncapi.RoleAdmin}, {"bob", syncapi.RoleAdmin}, {"carol", syncapi.RoleMember}} {
		if _, e := s.AddAccount(a.name, a.name+"-pw", a.role); e != nil {
			t.Fatal(e)
		}
	}
	return s, synctest.Env{
		Admin: synctest.Login{User: "alice", Password: "alice-pw"}, Admin2: synctest.Login{User: "bob", Password: "bob-pw"},
		Member: synctest.Login{User: "carol", Password: "carol-pw"}, Collect: s.Collect,
		Approve: func(t *testing.T, l synctest.Login, b syncapi.BrowserLogin) string {
			t.Helper()
			ticket, e := s.Approve(l.User, b.URL)
			if e != nil {
				t.Fatal(e)
			}
			return ticket
		},
	}
}

// The reference passes the conformance suite over plain loopback HTTP.
func TestConformanceLoopback(t *testing.T) {
	s, env := server(t)
	ts := httptest.NewServer(s)
	defer ts.Close()
	env.BaseURL = ts.URL
	synctest.Run(t, env)
}

// Over TLS the client trusts given roots, or a pinned certificate in place of any trust.
func TestConformanceTLS(t *testing.T) {
	s, env := server(t)
	ts := httptest.NewTLSServer(s)
	defer ts.Close()
	env.BaseURL = ts.URL
	t.Run("roots", func(t *testing.T) {
		env := env
		pool := x509.NewCertPool()
		pool.AddCert(ts.Certificate())
		env.Options = syncapi.Options{Roots: pool}
		synctest.Run(t, env)
	})
	sum := sha256.Sum256(ts.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])
	t.Run("pin", func(t *testing.T) {
		env := env
		env.Options = syncapi.Options{Pin: strings.ToUpper(pin)}
		synctest.Run(t, env)
	})
	ctx := context.Background()
	t.Run("untrusted", func(t *testing.T) {
		c, _ := syncapi.New(ts.URL, "", syncapi.Options{})
		if _, e := c.Info(ctx); e == nil {
			t.Fatal("a self-signed server was trusted without roots or a pin")
		}
		wrong := strings.Repeat("0", 64)
		c, _ = syncapi.New(ts.URL, "", syncapi.Options{Pin: wrong})
		if _, e := c.Info(ctx); e == nil || !strings.Contains(e.Error(), "指纹不符") {
			t.Fatalf("a wrong pin: %v", e)
		}
	})
}

func TestParseBase(t *testing.T) {
	for in, want := range map[string]string{
		"sync.example.com":               "https://sync.example.com/api/sync/v1",
		"https://panel.example.com/ops/": "https://panel.example.com/ops/api/sync/v1",
		"http://127.0.0.1:8080":          "http://127.0.0.1:8080/api/sync/v1",
		"http://[::1]:8080":              "http://[::1]:8080/api/sync/v1",
	} {
		u, e := syncapi.ParseBase(in)
		if e != nil || u.String() != want {
			t.Errorf("%q: %v %v", in, u, e)
		}
	}
	for _, in := range []string{"", "http://sync.example.com", "http://localhost:80", "ftp://x", "https://u:p@x", "https://x/?a=1", "https://x/#f"} {
		if _, e := syncapi.ParseBase(in); e == nil {
			t.Errorf("%q was accepted", in)
		}
	}
	if _, e := syncapi.New("https://x", "", syncapi.Options{Pin: "abc"}); e == nil {
		t.Error("a short pin was accepted")
	}
}

// Five wrong passwords in a minute hold off the sixth try, right password or not.
func TestLoginRateLimit(t *testing.T) {
	s, env := server(t)
	ts := httptest.NewServer(s)
	defer ts.Close()
	c, _ := syncapi.New(ts.URL, "", syncapi.Options{})
	ctx := context.Background()
	for range 5 {
		c.Login(ctx, syncapi.DeviceLogin{User: env.Member.User, Password: "wrong"})
	}
	_, e := c.Login(ctx, syncapi.DeviceLogin{User: env.Member.User, Password: env.Member.Password})
	se, ok := e.(*syncapi.Error)
	if !ok || se.Code != syncapi.ErrRateLimited || se.RetryAfter < 1 {
		t.Fatalf("got %v", e)
	}
}

// A ticket is good for a minute, and a server that only takes the browser refuses a password unread.
func TestTicketExpiryAndBrowserOnly(t *testing.T) {
	s, env := server(t)
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx := context.Background()
	c, _ := syncapi.New(ts.URL, "", syncapi.Options{})
	b := c.NewBrowserLogin(50000, "d")
	ticket := env.Approve(t, env.Member, b)
	now := time.Now()
	s.Now = func() time.Time { return now.Add(2 * time.Minute) }
	_, e := c.LoginTicket(ctx, syncapi.TicketLogin{Ticket: ticket, Verifier: b.Verifier})
	if se, ok := e.(*syncapi.Error); !ok || se.Code != syncapi.ErrBadTicket {
		t.Fatalf("an expired ticket: %v", e)
	}
	s.Login = []string{syncapi.LoginBrowser}
	_, e = c.Login(ctx, syncapi.DeviceLogin{User: env.Member.User, Password: env.Member.Password})
	if se, ok := e.(*syncapi.Error); !ok || se.Status != 403 || se.Code != syncapi.ErrBrowserOnly {
		t.Fatalf("a password where only the browser is taken: %v", e)
	}
}
