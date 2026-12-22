package sshclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"nextshell.dev/v2/internal/model"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// propSigner is a deterministic host key of the given kind (seeded, so every run uses the same keys).
func propSigner(t *testing.T, kind string, seed byte) ssh.Signer {
	t.Helper()
	var key any
	src := rand.NewChaCha8([32]byte{seed}) // newer Go may ignore it: the keys need not repeat
	switch kind {
	case "ed25519":
		key = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	case "ecdsa256", "ecdsa384":
		curve := elliptic.P256()
		if kind == "ecdsa384" {
			curve = elliptic.P384()
		}
		k, e := ecdsa.GenerateKey(curve, src)
		if e != nil {
			t.Fatal(e)
		}
		key = k
	case "rsa":
		k, e := rsa.GenerateKey(src, 2048)
		if e != nil {
			t.Fatal(e)
		}
		key = k
	}
	s, e := ssh.NewSignerFromKey(key)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

// execServer is an in-process SSH server for exec channels that behaves as sshd does for the parts Run
// relies on: a command runs until it exits or a "signal" request ends it; the client closing its side
// does not end it.
//
// Commands: "emit <code> <hex>" writes the bytes in pieces and exits with code; "hang" writes "tick\n"
// every millisecond until signalled.
type execServer struct {
	addr     string
	signals  atomic.Int64 // KILL signals received
	execs    atomic.Int64 // commands started
	running  atomic.Int64 // commands still running
	listener net.Listener
	wg       sync.WaitGroup
	quit     chan struct{} // closed at cleanup: a command no one killed ends then
}

func newExecServer(t *testing.T, hostKeys ...ssh.Signer) *execServer {
	t.Helper()
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == "tester" && string(p) == "secret" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	if len(hostKeys) == 0 {
		hostKeys = []ssh.Signer{propSigner(t, "ed25519", 1)}
	}
	for _, k := range hostKeys {
		cfg.AddHostKey(k)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	s := &execServer{addr: l.Addr().String(), listener: l, quit: make(chan struct{})}
	var conns sync.Map
	s.wg.Go(func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			conns.Store(c, true)
			s.wg.Go(func() { defer conns.Delete(c); s.serveConn(c, cfg) })
		}
	})
	t.Cleanup(func() {
		close(s.quit)
		l.Close()
		conns.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
		s.wg.Wait()
	})
	return s
}

func (s *execServer) serveConn(c net.Conn, cfg *ssh.ServerConfig) {
	defer c.Close()
	sc, chans, reqs, e := ssh.NewServerConn(c, cfg)
	if e != nil {
		return
	}
	defer sc.Close()
	go func() {
		for r := range reqs {
			r.Reply(r.Type == "keepalive@openssh.com", nil)
		}
	}()
	for n := range chans {
		ch, requests, e := n.Accept()
		if e != nil {
			return
		}
		s.wg.Go(func() { s.serveChannel(ch, requests) })
	}
}

func (s *execServer) serveChannel(ch ssh.Channel, requests <-chan *ssh.Request) {
	kill := make(chan struct{})
	var once sync.Once
	for r := range requests {
		switch r.Type {
		case "exec":
			var v struct{ Command string }
			ssh.Unmarshal(r.Payload, &v)
			r.Reply(true, nil)
			s.execs.Add(1)
			s.running.Add(1)
			s.wg.Go(func() { defer s.running.Add(-1); s.command(ch, v.Command, kill) })
		case "signal":
			var v struct{ Signal string }
			ssh.Unmarshal(r.Payload, &v)
			if v.Signal == string(ssh.SIGKILL) {
				s.signals.Add(1)
				once.Do(func() { close(kill) })
			}
		default:
			if r.WantReply {
				r.Reply(false, nil)
			}
		}
	}
}

func (s *execServer) command(ch ssh.Channel, command string, kill chan struct{}) {
	defer ch.Close()
	f := strings.Fields(command)
	switch {
	case len(f) >= 2 && f[0] == "emit":
		code, _ := strconv.Atoi(f[1])
		var data []byte
		if len(f) > 2 {
			data, _ = hex.DecodeString(f[2])
		}
		for i := 0; i < len(data); {
			n := min(len(data)-i, 1+(i*7+len(data))%97)
			ch.Write(data[i : i+n])
			i += n
		}
		ch.CloseWrite()
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
	case len(f) == 1 && f[0] == "hang":
		t := time.NewTicker(time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-s.quit:
				return
			case <-kill:
				ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
					Signal     string
					CoreDumped bool
					Error      string
					Lang       string
				}{"KILL", false, "", ""}))
				return
			case <-t.C:
				ch.Write([]byte("tick\n")) // a write to a channel the client closed fails; the command lives on
			}
		}
	}
}

func (s *execServer) dial(t *testing.T, fp string) *Session {
	t.Helper()
	h, p, _ := net.SplitHostPort(s.addr)
	port, _ := strconv.Atoi(p)
	o := Options{Connection: model.Connection{Name: "p", Host: h, Port: port, User: "tester", Auth: "password", Secret: "secret", Encoding: "utf-8", Fingerprint: fp}, Timeout: 2 * time.Second}
	return dialShellless(t, o)
}

// dialShellless connects like Dial but without the interactive shell, which the exec server does not
// offer: Run only needs the SSH client.
func dialShellless(t *testing.T, o Options) *Session {
	t.Helper()
	c := o.Connection
	cfg := &ssh.ClientConfig{User: c.User, Auth: []ssh.AuthMethod{ssh.Password(c.Secret)}, Timeout: o.Timeout, HostKeyCallback: ssh.InsecureIgnoreHostKey()}
	client, e := ssh.Dial("tcp", c.Address(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	s := &Session{client: client, done: make(chan struct{})}
	t.Cleanup(func() { client.Close() })
	return s
}

// syncBuffer is a writer whose content can be read while Run's goroutines may still write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// Fix ba3e059. Property, over random sequences of commands on one connection: a command that ends on its
// own gives Run exactly its output and its exit status; a command still running when Run's context ends
// (cancelled or timed out at a random moment, or before Run starts) makes Run return the context's error promptly,
// the remote command is sent KILL and ends, and nothing is written to the caller's writers after Run
// returns.
func TestPropRunEndsWithItsContext(t *testing.T) {
	srv := newExecServer(t)
	s := srv.dial(t, "")
	r := propRand()
	for i := range 40 {
		if r.IntN(3) > 0 {
			data := make([]byte, r.IntN(5000))
			for j := range data {
				data[j] = byte(r.IntN(256))
			}
			code := []int{0, 0, 1, 3, 255}[r.IntN(5)]
			var out bytes.Buffer
			e := s.Run(context.Background(), fmt.Sprintf("emit %d %x", code, data), nil, &out, io.Discard)
			var exit *ssh.ExitError
			if !bytes.Equal(out.Bytes(), data) || code == 0 && e != nil || code != 0 && (!errors.As(e, &exit) || exit.ExitStatus() != code) {
				t.Fatalf("case %d: %d bytes back of %d, exit %d: %v", i, out.Len(), len(data), code, e)
			}
			continue
		}
		killed, started := srv.signals.Load(), srv.execs.Load()
		ctx, cancel := context.WithCancel(context.Background())
		delay := time.Duration(r.IntN(15)) * time.Millisecond
		pre, ended := r.IntN(5) == 0, context.Canceled
		switch {
		case pre:
			cancel()
		case r.IntN(2) == 0:
			ctx, cancel = context.WithTimeout(ctx, delay)
			ended = context.DeadlineExceeded
		default:
			time.AfterFunc(delay, cancel)
		}
		var out, errOut syncBuffer
		start := time.Now()
		result := make(chan error, 1)
		go func() { result <- s.Run(ctx, "hang", nil, &out, &errOut) }()
		var e error
		select {
		case e = <-result:
		case <-time.After(delay + 2*time.Second):
			t.Fatalf("case %d: Run did not return after its context ended (the remote command still runs)", i)
		}
		took := time.Since(start)
		cancel()
		if !errors.Is(e, ended) || took > delay+time.Second {
			t.Fatalf("case %d: Run returned %v after %v (cancel at %v)", i, e, took, delay)
		}
		after := out.String()
		// A context that ended before the command started (in time to stop the channel open) leaves nothing
		// to kill; one that ended after must have killed it.
		ran := srv.execs.Load() != started
		if pre && ran {
			t.Fatalf("case %d: a command ran for a context that had already ended", i)
		}
		deadline := time.Now().Add(2 * time.Second)
		for ran && srv.signals.Load() == killed && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if ran && srv.signals.Load() == killed {
			t.Fatalf("case %d: the remote command was not sent KILL", i)
		}
		time.Sleep(5 * time.Millisecond) // ticks keep coming until the KILL lands; none may reach out
		if out.String() != after || strings.Trim(after, "tick\n") != "" {
			t.Fatalf("case %d: written after Run returned: %q -> %q", i, after, out.String())
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for srv.running.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := srv.running.Load(); n > 0 {
		t.Fatalf("%d remote commands outlived their Run", n)
	}
}

// Invariant: after detach, a detachable never writes to its writer, whatever writes race with the detach;
// before it, every write goes through whole and in order.
func TestPropDetachableNeverWritesAfterDetach(t *testing.T) {
	r := propRand()
	for range 200 {
		var mu sync.Mutex
		var got []byte
		detached := false
		w := writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			if detached {
				t.Error("write after detach")
			}
			got = append(got, p...)
			return len(p), nil
		})
		d := &detachable{w: w}
		var wg sync.WaitGroup
		n := 1 + r.IntN(50)
		for k := range n {
			wg.Go(func() {
				if c, e := d.Write([]byte{byte(k)}); c != 1 || e != nil {
					t.Error("short write", c, e)
				}
			})
		}
		at := r.IntN(n)
		for k := 0; k < at; k++ {
			runtimeGosched()
		}
		d.detach()
		mu.Lock()
		detached = true
		mu.Unlock()
		wg.Wait()
		if len(got) > n {
			t.Fatal("more bytes than writes")
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func runtimeGosched() { time.Sleep(0) }

// Invariant: Output's buffer never holds more than its limit; a remote that prints more is an error and
// the buffer keeps what fit.
func TestPropLimitedBufferBound(t *testing.T) {
	r := propRand()
	for range 3000 {
		b := &limitedBuffer{limit: r.IntN(300)}
		total, over := 0, false
		for range r.IntN(20) {
			p := make([]byte, r.IntN(80))
			n, e := b.Write(p)
			if e != nil {
				over = true
				if n != 0 {
					t.Fatal("partial write reported")
				}
				continue
			}
			total += n
		}
		if len(b.b) > b.limit || len(b.b) != total {
			t.Fatalf("holds %d, limit %d, total %d (over %v)", len(b.b), b.limit, total, over)
		}
	}
}

// Fix f70e611. Property: the LANG asked for is always a UTF-8 locale a Linux server can have: the first
// set of LC_ALL, LC_CTYPE, LANG when it is one (language_TERRITORY.UTF-8[@modifier]), else C.UTF-8; never
// a value with spaces, quotes or shell syntax.
func TestPropTerminalLangIsASafeUTF8Locale(t *testing.T) {
	r := propRand()
	vals := []string{"", "C", "POSIX", "UTF-8" /* macOS's, which no Linux has */, "zh_CN.UTF-8", "en_US.utf8", "de_DE.UTF-8@euro", "zh_CN.GBK", "en_US.UTF-8; rm -rf /", "sr_RS.UTF-8@latin", "x", "EN_us.UTF-8", "ja_JP.eucJP", "fil_PH.UTF-8", "en_US.UTF-8\n"}
	for range 20000 {
		env := map[string]string{}
		for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
			if r.IntN(2) == 0 {
				env[k] = vals[r.IntN(len(vals))]
			}
		}
		got := terminalLang(func(k string) string { return env[k] })
		first := ""
		for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
			if env[k] != "" {
				first = env[k]
				break
			}
		}
		// The oracle is a list decided by hand, not localePattern itself.
		want := "C.UTF-8"
		if validLocales[first] {
			want = first
		}
		if got != want || strings.ContainsAny(got, " ;'\"$`\n\\") || !strings.HasSuffix(strings.SplitN(got, "@", 2)[0], "UTF-8") && !strings.HasSuffix(strings.SplitN(got, "@", 2)[0], "utf8") {
			t.Fatalf("%v: %q want %q", env, got, want)
		}
	}
}

// validLocales are the members of TestPropTerminalLangIsASafeUTF8Locale's vals that are UTF-8 locales a
// server may have (language_TERRITORY.UTF-8 or .utf8, optional @modifier), picked by hand.
var validLocales = map[string]bool{"zh_CN.UTF-8": true, "en_US.utf8": true, "de_DE.UTF-8@euro": true, "sr_RS.UTF-8@latin": true, "fil_PH.UTF-8": true}

// Fix f70e611 (the request). Property: a session in UTF-8 (any spelling of it, or none) asks the server
// for LANG, the value terminalLang picks, and connects whether the server takes it or not; a session in a
// legacy encoding asks for nothing.
func TestPropDialAsksForLangOnlyInUTF8(t *testing.T) {
	encs := []string{"utf-8", "", "UTF-8", "utf8", "gbk", "GB18030", "big5", "shift_jis"}
	for i := range 2 * len(encs) {
		enc := encs[i/2]
		srv := newServer(t, false, false)
		srv.acceptEnv.Store(i%2 == 0) // OpenSSH without AcceptEnv LANG refuses it
		o := srv.options()
		o.Connection.Encoding = enc
		s, e := Dial(context.Background(), o)
		if e != nil {
			t.Fatal(enc, e)
		}
		echo(t, s, "x")
		var got []string
		for len(srv.env) > 0 {
			got = append(got, <-srv.env)
		}
		s.Close()
		if Encoding(enc) == nil && !slices.Equal(got, []string{"LANG=" + terminalLang(os.Getenv)}) || Encoding(enc) != nil && len(got) != 0 {
			t.Fatalf("encoding %q asked for %v", enc, got)
		}
	}
}

// Fix 037b1b1. Property: for any connection budget, time a person spends in the host-key or the one-time
// code dialog does not count against it (an answer given after the budget would have run out still
// connects), while a server that stalls the setup is still cut off near the budget with an error that says
// "i/o timeout" and wraps context.DeadlineExceeded.
func TestPropPromptsDoNotSpendTheBudget(t *testing.T) {
	r := propRand()
	for i := range 4 {
		budget := time.Duration(40+r.IntN(40)) * time.Millisecond
		think := budget * 5 / 2
		srv := newServer(t, false, false)
		o := srv.options()
		o.Timeout = budget
		asked := 0
		if i%2 == 0 {
			o.Connection.Fingerprint = ""
			o.HostKey = func(string, string) error { asked++; time.Sleep(think); return nil }
		} else {
			o.Connection.Auth = "keyboard"
			o.Keyboard = func(string, string, []string, []bool) ([]string, error) {
				asked++
				time.Sleep(think)
				return []string{"123456", "tester"}, nil
			}
		}
		s, e := Dial(context.Background(), o)
		if e != nil || asked != 1 {
			t.Fatalf("budget %v, answer after %v: %v (asked %d)", budget, think, e, asked)
		}
		s.Close()
	}
	for i := range 4 {
		budget := time.Duration(30+r.IntN(50)) * time.Millisecond
		srv := newServer(t, false, true)
		o := srv.options()
		o.Timeout = budget
		if i%2 == 0 { // the budget goes on after a dialog
			o.Connection.Fingerprint = ""
			o.HostKey = func(string, string) error { time.Sleep(budget * 3 / 2); return nil }
		}
		start := time.Now()
		_, e := Dial(context.Background(), o)
		if e == nil || !strings.Contains(e.Error(), "i/o timeout") || !errors.Is(e, context.DeadlineExceeded) || time.Since(start) > budget+time.Second {
			t.Fatalf("budget %v: %v after %v", budget, e, time.Since(start))
		}
	}
}

// Fix 3b3d0e5 (negotiation). Property: whatever host key types a server has, and whichever one of them
// known_hosts records for it, Dial negotiates that type and connects without asking about the key.
func TestPropKnownHostsTypeIsNegotiated(t *testing.T) {
	kinds := []string{"ed25519", "ecdsa256", "ecdsa384", "rsa"}
	signers := map[string]ssh.Signer{}
	for i, k := range kinds {
		signers[k] = propSigner(t, k, byte(10+i))
	}
	r := propRand()
	for i := range 8 {
		var have []ssh.Signer
		for _, j := range r.Perm(len(kinds))[:1+r.IntN(len(kinds))] {
			have = append(have, signers[kinds[j]])
		}
		recorded := have[r.IntN(len(have))]
		srv := newShellServer(t, have)
		file := filepath.Join(t.TempDir(), "known_hosts")
		os.WriteFile(file, []byte(knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, recorded.PublicKey())+"\n"), 0o600)
		o := srv.options()
		o.Connection.Fingerprint = ""
		o.KnownHostsFile = file
		o.HostKey = func(string, string) error { t.Error("asked about a known key"); return nil }
		s, e := Dial(context.Background(), o)
		if e != nil {
			var names []string
			for _, h := range have {
				names = append(names, h.PublicKey().Type())
			}
			t.Fatalf("case %d: server has %v, known_hosts %s: %v", i, names, recorded.PublicKey().Type(), e)
		}
		s.Close()
	}
}

// newShellServer is newServer with the given host keys: the test server of client_test.go, which offers
// one ed25519 key, rebuilt around a ServerConfig with several.
func newShellServer(t *testing.T, keys []ssh.Signer) *testSSH {
	t.Helper()
	srv := newServer(t, false, false)
	srv.listener.Close() // the original listener goes; a proxy with the wanted host keys takes its place
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == "tester" && string(p) == "secret" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	for _, k := range keys {
		cfg.AddHostKey(k)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	srv.addr = l.Addr().String()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				sc, chans, reqs, e := ssh.NewServerConn(c, cfg)
				if e != nil {
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for n := range chans {
					ch, requests, e := n.Accept()
					if e != nil {
						return
					}
					go func() {
						for r := range requests {
							r.Reply(r.Type == "pty-req" || r.Type == "shell", nil)
						}
					}()
					go func() { io.Copy(ch, ch); ch.Close() }()
				}
			})
		}
	})
	t.Cleanup(func() { l.Close(); wg.Wait() })
	return srv
}

// Fix 3b3d0e5 (probe). Property: for any known_hosts file, knownHostKeyAlgorithms lists, for a host, the
// algorithms of exactly the key types recorded for it (RSA as its three signature algorithms), and nil
// for a host the file does not know.
func TestPropKnownHostKeyAlgorithmsMatchFile(t *testing.T) {
	kinds := []string{"ed25519", "ecdsa256", "ecdsa384", "rsa"}
	keys := map[string]ssh.PublicKey{}
	for i, k := range kinds {
		keys[k] = propSigner(t, k, byte(30+i)).PublicKey()
	}
	algos := func(k ssh.PublicKey) []string {
		if k.Type() == ssh.KeyAlgoRSA {
			return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
		}
		return []string{k.Type()}
	}
	hosts := []string{"a.example:22", "b.example:2222", "10.0.0.1:22", "[::1]:22"}
	r := propRand()
	for range 300 {
		var lines []string
		want := map[string][]string{}
		for _, h := range hosts {
			for _, j := range r.Perm(len(kinds))[:r.IntN(len(kinds)+1)] {
				k := keys[kinds[j]]
				lines = append(lines, knownhosts.Line([]string{knownhosts.Normalize(h)}, k))
				want[h] = append(want[h], algos(k)...)
			}
		}
		file := filepath.Join(t.TempDir(), "known_hosts")
		os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		cb, e := knownhosts.New(file)
		if e != nil {
			t.Fatal(e)
		}
		for _, h := range append(hosts, "unknown.example:22") {
			got := knownHostKeyAlgorithms(cb, h)
			a, b := slices.Clone(got), slices.Clone(want[h])
			slices.Sort(a)
			slices.Sort(b)
			if !slices.Equal(a, b) || len(want[h]) == 0 && got != nil {
				t.Fatalf("%s: got %v want %v", h, got, want[h])
			}
		}
	}
}

// Fix 45dd9f4. Property: a latency that was measured is never zero (zero means "unknown" to the UI).
func TestPropLatencyIsNeverZero(t *testing.T) {
	srv := newServer(t, false, false)
	s, e := Dial(context.Background(), srv.options())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	for range 50 {
		d, e := s.Latency(context.Background())
		if e != nil || d <= 0 {
			t.Fatal(d, e)
		}
	}
	s.Close()
	if _, e = s.Latency(context.Background()); e == nil {
		t.Fatal("a closed session has no latency")
	}
}

// Invariant (the 1.x pin spec): a key matches every spelling of its own fingerprint (SHA256 base64 with or
// without padding and in any case of the prefix, SHA256 hex, MD5 hex with or without colons, any case),
// and no spelling of another key's.
func TestPropFingerprintSpellings(t *testing.T) {
	r := propRand()
	for range 300 {
		a := randomKeyBlob(r)
		b := randomKeyBlob(r)
		for _, spell := range spellings(a) {
			if !MatchFingerprint(spell, a) {
				t.Fatalf("%q does not match its key", spell)
			}
			if MatchFingerprint(spell, b) {
				t.Fatalf("%q matches another key", spell)
			}
		}
		if MatchFingerprint("", a) || MatchFingerprint("   ", a) {
			t.Fatal("empty pin matched")
		}
	}
}

func randomKeyBlob(r *rand.Rand) []byte {
	b := make([]byte, 51)
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	return b
}

func spellings(k []byte) []string {
	sha := sha256.Sum256(k)
	md := md5.Sum(k)
	fp := "SHA256:" + base64.RawStdEncoding.EncodeToString(sha[:])
	mh := hex.EncodeToString(md[:])
	var colon []string
	for i := 0; i < len(mh); i += 2 {
		colon = append(colon, mh[i:i+2])
	}
	return []string{fp, fp + "=", "sha256:" + fp[7:], "Sha256:" + fp[7:] + "=", hex.EncodeToString(sha[:]), strings.ToUpper(hex.EncodeToString(sha[:])),
		mh, strings.ToUpper(mh), strings.Join(colon, ":"), " " + fp + " "}
}
