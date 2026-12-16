package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/terminal"
	"golang.org/x/crypto/ssh"
	"golang.org/x/text/encoding/simplifiedchinese"
	"nextshell.dev/v2/internal/agent"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/appui/kit"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/shellintegration"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncref"
	"nextshell.dev/v2/internal/testutil"
	"nextshell.dev/v2/syncapi"
)

func propRand(a, b uint64) *mrand.Rand { return mrand.New(mrand.NewPCG(a, b)) }

// propString draws a string from alphabet, n runes at most.
func propString(r *mrand.Rand, alphabet []rune, n int) string {
	out := make([]rune, r.IntN(n+1))
	for i := range out {
		out[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(out)
}

var propNameRunes = []rune("abcXYZ019 -_.'\"$`\\中文한글é🙂\t")

// ---------------------------------------------------------------------------------------------------
// boundedOutput (13ab37d, 2f0a302)

// Property: for any text and any split of it into writes, and any limit, the agent exec buffer
//   - accepts every write whole (n == len(p), nil): a chatty command runs to its end (13ab37d);
//   - keeps a prefix of the text, at most limit bytes, and all of it when it fits (not truncated);
//   - when it cuts, loses at most the bytes of one character (len >= limit-3) and never ends inside a
//     character, however the earlier writes ended (2f0a302): valid UTF-8 in, valid UTF-8 kept.
func TestPropBoundedOutputKeepsAValidPrefix(t *testing.T) {
	r := propRand(21, 22)
	runes := []rune("aZ0 \n中文한🙂é")
	for run := range 3000 {
		text := []byte(propString(r, runes, 60))
		limit := r.IntN(len(text) + 8)
		b := &boundedOutput{limit: limit}
		for i := 0; i < len(text); {
			n := min(len(text)-i, 1+r.IntN(9))
			if r.IntN(10) == 0 {
				n = 0
			}
			w, e := b.Write(text[i : i+n])
			if w != n || e != nil {
				t.Fatalf("run %d: write of %d returned %d, %v", run, n, w, e)
			}
			i += n
		}
		fits := len(text) <= limit
		if b.truncated == fits || !bytes.HasPrefix(text, b.data) || len(b.data) > limit || !utf8.Valid(b.data) {
			t.Fatalf("run %d limit %d: kept %q of %q, truncated=%v", run, limit, b.data, text, b.truncated)
		}
		if fits && !bytes.Equal(b.data, text) || !fits && len(b.data) < limit-3 {
			t.Fatalf("run %d limit %d: kept %d of %d bytes", run, limit, len(b.data), len(text))
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// event queue (862bfd3)

// Property: whatever mix of events is emitted while no frame drains the queue, a Poll returns every
// non-monitor event in emission order, and per session exactly the newest monitor snapshot, in the
// position of its last emission; nothing else.
func TestPropEventQueueKeepsTheNewestMonitorSnapshotPerSession(t *testing.T) {
	r := propRand(23, 24)
	p := desktopFixture(t)
	for run := range 200 {
		var want []appui.Event
		for i := range r.IntN(80) {
			var e appui.Event
			if r.IntN(3) == 0 {
				e = appui.Event{Message: "m" + strconv.Itoa(run) + "-" + strconv.Itoa(i)}
			} else {
				s := "s" + strconv.Itoa(r.IntN(4))
				e = appui.Event{Monitor: &appui.MonitorResult{Session: s, Snapshot: monitor.Snapshot{Load: strconv.Itoa(i)}}}
				want = slices.DeleteFunc(want, func(o appui.Event) bool { return o.Monitor != nil && o.Monitor.Session == s })
			}
			want = append(want, e)
			p.emit(e)
		}
		got := p.Poll()
		if len(got) != len(want) {
			t.Fatalf("run %d: %d events, want %d", run, len(got), len(want))
		}
		for i := range got {
			if got[i].Message != want[i].Message || (got[i].Monitor == nil) != (want[i].Monitor == nil) || got[i].Monitor != nil && got[i].Monitor != want[i].Monitor {
				t.Fatalf("run %d: event %d is %+v, want %+v", run, i, got[i], want[i])
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// user_action_required reasons (c81196a)

// Property: the reason an agent hears for a dialog is a function of the dialog's kind and of whether the
// server just rejected the saved password, and it tells all five situations apart: a changed host key is
// never reported as a first-seen one, a rejected saved password never as a plain password prompt. (The
// domain is small, so this is an exhaustive table over every kind x rejected, not a sample.)
func TestPropUserActionReasonTellsEverySituationApart(t *testing.T) {
	r := propRand(25, 26)
	kinds := []string{appui.PromptHostKey, appui.PromptHostKeyChanged, appui.PromptPassword, "", "otp", "keyboard"}
	want := func(kind string, rejected bool) string {
		switch kind {
		case appui.PromptHostKey:
			return agent.ReasonHostKey
		case appui.PromptHostKeyChanged:
			return agent.ReasonHostKeyChanged
		case appui.PromptPassword:
			if rejected {
				return agent.ReasonPasswordRejected
			}
			return agent.ReasonPassword
		}
		return agent.ReasonOTP
	}
	if len(map[string]bool{agent.ReasonHostKey: true, agent.ReasonHostKeyChanged: true, agent.ReasonPassword: true, agent.ReasonPasswordRejected: true, agent.ReasonOTP: true}) != 5 {
		t.Fatal("two reasons share a value")
	}
	for _, combo := range r.Perm(2 * len(kinds)) { // every (kind, rejected) pair, in random order
		kind, rejected := kinds[combo/2], combo%2 == 1
		var heard []string
		ctx := context.WithValue(context.Background(), agentOrigin{}, agent.UserAction(func(reason string) func() {
			heard = append(heard, reason)
			return func() {}
		}))
		if rejected {
			ctx = context.WithValue(ctx, savedPasswordRejected{}, true)
		}
		userAction(ctx, &appui.Prompt{Kind: kind})()
		if len(heard) != 1 || heard[0] != want(kind, rejected) {
			t.Fatalf("kind %q rejected=%v: heard %v, want %q", kind, rejected, heard, want(kind, rejected))
		}
		// Without an agent there is no one to report to: the call must still be safe.
		userAction(context.WithValue(context.Background(), savedPasswordRejected{}, true), &appui.Prompt{Kind: kind})()
	}
}

// ---------------------------------------------------------------------------------------------------
// openError (bb1d13f) and its implicit totality

// Property: a handshake the server dropped (any "handshake failed" message ending in EOF or naming a
// connection reset, whatever the address around it) is "refused" with a Chinese explanation; and
// invariant: openError never returns nil for an error, and never loses an error (it is coded or the
// error itself).
func TestPropDroppedHandshakesAreRefused(t *testing.T) {
	r := propRand(27, 28)
	addr := func() string {
		return strconv.Itoa(r.IntN(256)) + "." + strconv.Itoa(r.IntN(256)) + ".0.1:" + strconv.Itoa(1+r.IntN(65535))
	}
	for range 2000 {
		var msg string
		switch r.IntN(3) {
		case 0:
			msg = "ssh: handshake failed: EOF"
		case 1:
			msg = "ssh: handshake failed: read tcp " + addr() + "->" + addr() + ": read: connection reset by peer"
		default:
			msg = "dial: ssh: handshake failed: ssh: unexpected EOF"
		}
		if r.IntN(2) == 0 {
			msg = strings.ToUpper(msg[:1]) + msg[1:]
		}
		e := openError(fmt.Errorf("connect %s: %w", addr(), errors.New(msg)))
		if codeOf(e) != "refused" || !hasHan(e.Error()) {
			t.Fatalf("%q: %v (%q)", msg, e, codeOf(e))
		}
	}
}

func FuzzPropOpenErrorIsTotal(f *testing.F) {
	for _, s := range []string{"ssh: handshake failed: EOF", "", "未信任主机", "unable to authenticate", "connection refused", "dial tcp: i/o timeout", "已取消", "等待输入超时"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		in := errors.New(s)
		e := openError(in)
		if e == nil {
			t.Fatalf("%q: nil", s)
		}
		if codeOf(e) == "" && e != in {
			t.Fatalf("%q: uncoded and replaced: %v", s, e)
		}
	})
}

// ---------------------------------------------------------------------------------------------------
// transfer labels (eb093e2)

// Property: every transfer row names the server(s) it touches as "name:dir" (the connection's name, its
// host without one): an upload, download or removal its session's server; a move its target's; a copy
// between two sessions both, the source after ←. A row never names the local folder as if it were remote.
func TestPropTransferLabelsNameTheirServers(t *testing.T) {
	r := propRand(29, 30)
	p := desktopFixture(t)
	hostRunes := []rune("abcdefxyz-.0123中")
	for run := range 1000 {
		conn := func(id string) string {
			c := model.Connection{Host: "h" + propString(r, hostRunes, 8)}
			if r.IntN(2) == 0 {
				c.Name = "n" + propString(r, propNameRunes, 8)
			}
			p.mu.Lock()
			p.credentials[id] = c
			p.mu.Unlock()
			if c.Name != "" {
				return c.Name
			}
			return c.Host
		}
		src, dst := "src"+strconv.Itoa(run), "dst"+strconv.Itoa(run)
		srcHost := conn(src)
		dstHost := srcHost
		req := appui.TransferRequest{Session: src, TargetSession: src, Remote: "/r/" + propString(r, propNameRunes, 6) + "/f", Destination: "/d/" + propString(r, propNameRunes, 6) + "/g", Local: filepath.Join(os.TempDir(), "L"+strconv.Itoa(run), "x")}
		if r.IntN(2) == 0 {
			req.TargetSession = dst
			dstHost = conn(dst)
		}
		req.Kind = []string{"upload", "upload-packed", "download", "download-packed", "remove", "move", "copy", "cross"}[r.IntN(8)]
		label := p.transferLabel(req)
		has := func(s string) bool { return strings.Contains(label, s) }
		remoteDir := srcHost + ":" + filepath.ToSlash(filepath.Dir(req.Remote))
		switch req.Kind {
		case "upload", "upload-packed", "download", "download-packed":
			if !has(remoteDir) {
				t.Fatalf("%s: %q does not name %q", req.Kind, label, remoteDir)
			}
		case "remove":
			if !has(srcHost + ":" + req.Remote) {
				t.Fatalf("remove: %q does not name %q", label, srcHost)
			}
		case "move":
			if !has(dstHost + ":" + filepath.ToSlash(filepath.Dir(req.Destination))) {
				t.Fatalf("move: %q does not name its target %q", label, dstHost)
			}
		default:
			if !has(dstHost + ":" + filepath.ToSlash(filepath.Dir(req.Destination))) {
				t.Fatalf("%s: %q does not name the target %q", req.Kind, label, dstHost)
			}
			if req.TargetSession != req.Session && !has("← "+remoteDir) {
				t.Fatalf("%s between servers: %q does not name the source %q", req.Kind, label, remoteDir)
			}
		}
		if has(srcHost+":"+filepath.Dir(req.Local)) || has(dstHost+":"+filepath.Dir(req.Local)) {
			t.Fatalf("%q names the local folder as remote", label)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// keepalive (00ba86c)

// Property (00ba86c), metamorphic rather than a transcription of effectiveKeepalive:
//   - a connection with its own setting (KeepaliveEnabled set, or Keepalive != 0) dials with exactly that
//     setting, whatever the preferences say;
//   - a connection that inherits dials with 0 when the preferences turn keepalive off, and otherwise with
//     its interval override when it has one, else the preferences' seconds: so a change of the preferences
//     reaches it on the next dial.
func TestPropKeepaliveResolvesAtDialTimeOnly(t *testing.T) {
	r := propRand(31, 32)
	intp := func() *int {
		if r.IntN(2) == 0 {
			return nil
		}
		v := 1 + r.IntN(120)
		return &v
	}
	prefs := func() model.Preferences {
		return model.Preferences{KeepaliveEnabled: r.IntN(2) == 0, KeepaliveSeconds: 1 + r.IntN(90)}
	}
	for range 5000 {
		c := model.Connection{Keepalive: []int{0, 0, 15, 60}[r.IntN(4)], KeepaliveIntervalSec: intp()}
		if r.IntN(3) == 0 {
			on := r.IntN(2) == 0
			c.KeepaliveEnabled = &on
		}
		p1, p2 := prefs(), prefs()
		k1, k2 := effectiveKeepalive(c, p1), effectiveKeepalive(c, p2)
		if c.KeepaliveEnabled != nil || c.Keepalive != 0 {
			if k1 != c.EffectiveKeepalive() || k2 != k1 {
				t.Fatalf("own setting %+v: %d under %+v, %d under %+v, want %d", c, k1, p1, k2, p2, c.EffectiveKeepalive())
			}
			continue
		}
		for _, x := range []struct {
			p model.Preferences
			k int
		}{{p1, k1}, {p2, k2}} {
			switch {
			case !x.p.KeepaliveEnabled && x.k != 0:
				t.Fatalf("inheriting %+v under %+v (off): %d", c, x.p, x.k)
			case x.p.KeepaliveEnabled && c.KeepaliveIntervalSec != nil && x.k != *c.KeepaliveIntervalSec:
				t.Fatalf("inheriting %+v under %+v: %d, want the override %d", c, x.p, x.k, *c.KeepaliveIntervalSec)
			case x.p.KeepaliveEnabled && c.KeepaliveIntervalSec == nil && x.k != x.p.KeepaliveSeconds:
				t.Fatalf("inheriting %+v under %+v: %d, want the preferences' %d", c, x.p, x.k, x.p.KeepaliveSeconds)
			}
		}
	}
}

// The same property through a real connect: the session's credentials keep "inherit" (Keepalive 0, no
// own setting) whatever the preferences said at dial time.
func TestPropSessionCredentialsKeepKeepaliveInheritance(t *testing.T) {
	r := propRand(33, 34)
	p := desktopFixture(t)
	server := testServer(t)
	for range 4 {
		prefs := p.Preferences()
		prefs.KeepaliveEnabled, prefs.KeepaliveSeconds = r.IntN(2) == 0, 5+r.IntN(60)
		if e := p.SavePreferences(prefs); e != nil {
			t.Fatal(e)
		}
		c := server.Options().Connection
		c.ID, c.Keepalive, c.KeepaliveEnabled = p.NewID(), 0, nil
		if r.IntN(2) == 0 {
			v := 1 + r.IntN(30)
			c.KeepaliveIntervalSec = &v
		}
		secret := c.Secret
		if e := p.SaveConnection(c, &secret); e != nil {
			t.Fatal(e)
		}
		p.Connect(c)
		s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
		p.mu.Lock()
		kept := p.credentials[s.ID]
		p.mu.Unlock()
		p.CloseSession(s.ID)
		if s.Connection.Secret != "" { // invariant: the window never gets the password with the session
			t.Fatal("the session event carries the secret")
		}
		if kept.Keepalive != 0 || kept.KeepaliveEnabled != nil || s.Connection.Keepalive != 0 {
			t.Fatalf("prefs %+v baked into the session's connection: %+v", prefs.KeepaliveSeconds, kept)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// terminal options (198c079, 7a1d8dd)

// Property: a session terminal without padding of its own gets kit.TerminalPadding (its first column lines
// up with the tab bar); one with padding keeps it. Invariant (7a1d8dd): the font is what the preferences say,
// except that on Linux an empty family may become the CJK monospace one; size and line height never change.
func TestPropTerminalOptionsPadAndKeepTheFont(t *testing.T) {
	r := propRand(35, 36)
	p := desktopFixture(t)
	for range 200 {
		prefs := p.Preferences()
		prefs.FontFamily = []string{"", "Menlo", "JetBrains Mono"}[r.IntN(3)]
		prefs.FontSize = 8 + r.IntN(20)
		prefs.LineHeight = []float32{0, 1, 1.2}[r.IntN(3)]
		p.mu.Lock()
		p.preferences = prefs
		p.mu.Unlock()
		var in terminal.Options
		if r.IntN(2) == 0 {
			in.Padding = terminal.Padding{X: float32(r.IntN(20)), Y: float32(1 + r.IntN(20))}
		}
		out := p.terminalOptions(in)
		if in.Padding == (terminal.Padding{}) && out.Padding != kit.TerminalPadding || in.Padding != (terminal.Padding{}) && out.Padding != in.Padding {
			t.Fatalf("padding %+v became %+v", in.Padding, out.Padding)
		}
		if out.Font.Size != float32(prefs.FontSize) || out.Font.LineHeight != prefs.LineHeight {
			t.Fatalf("font %+v from %q %d %v", out.Font, prefs.FontFamily, prefs.FontSize, prefs.LineHeight)
		}
		if out.Font.Family != prefs.FontFamily && !(runtime.GOOS == "linux" && prefs.FontFamily == "" && out.Font.Family == "Noto Sans Mono CJK SC") {
			t.Fatalf("family %q became %q", prefs.FontFamily, out.Font.Family)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// key import (44b8daf)

// Property: an imported key file is saved under the name typed for it, trimmed; only a blank name falls back
// to the file's name.
func TestPropImportedKeyKeepsTheTypedName(t *testing.T) {
	r := propRand(37, 38)
	p, other := desktopFixture(t), desktopFixture(t)
	dir := t.TempDir()
	for i := range 25 {
		k, e := other.GenerateKey("x", "ed25519")
		if e != nil {
			t.Fatal(e)
		}
		file := "id_" + strconv.Itoa(i)
		path := filepath.Join(dir, file)
		if e := os.WriteFile(path, []byte(k.Private), 0o600); e != nil {
			t.Fatal(e)
		}
		typed := propString(r, propNameRunes, 10)
		if r.IntN(4) == 0 {
			typed = strings.Repeat(" ", r.IntN(3))
		}
		got, e := p.ImportKey(path, typed, "")
		want := strings.TrimSpace(typed)
		if want == "" {
			want = file
		}
		if e != nil || got.Name != want {
			t.Fatalf("typed %q: saved as %q (%v), want %q", typed, got.Name, e, want)
		}
		saved, e := p.store.Key(got.ID)
		if e != nil || saved.Name != want {
			t.Fatalf("typed %q: stored as %q (%v)", typed, saved.Name, e)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// local paths (fa50469)

// Property: LocalPath expands exactly "~", "~/…" and "~\…" to the home directory (the Downloads folder
// for ~/Downloads/…, whichever separator), leaves every other path alone ("~user", relative paths,
// absolute paths), and never fails on them; fileURL is always a file:/// URL whose path decodes back to the
// slashed directory.
func TestPropLocalPathExpandsOnlyTheHomeTilde(t *testing.T) {
	r := propRand(39, 40)
	home, e := os.UserHomeDir()
	if e != nil {
		t.Skip("no home directory")
	}
	downloads := downloadsDir(home)
	seg := []rune("abc中 ._-~$")
	for range 5000 {
		var parts []string
		for range r.IntN(4) {
			parts = append(parts, propString(r, seg, 5))
		}
		rest := strings.Join(parts, "/")
		var in string
		switch r.IntN(6) {
		case 0:
			in = "~"
		case 1:
			in = "~/" + rest
		case 2:
			in = `~\` + strings.ReplaceAll(rest, "/", `\`)
		case 3:
			in = "~" + []string{"/", `\`}[r.IntN(2)] + "Downloads" + []string{"", "/" + rest}[r.IntN(2)]
		case 4:
			in = "~u" + rest // "~user"
		default:
			in = []string{"/", "rel/", ""}[r.IntN(3)] + rest
		}
		out, e := LocalPath(in)
		if e != nil {
			t.Fatalf("%q: %v", in, e)
		}
		tilde := in == "~" || strings.HasPrefix(in, "~/") || strings.HasPrefix(in, `~\`)
		switch {
		case !tilde && out != in:
			t.Fatalf("%q changed to %q", in, out)
		case tilde && !(out == home || strings.HasPrefix(out, home+string(filepath.Separator)) || out == downloads || strings.HasPrefix(out, downloads+string(filepath.Separator))):
			t.Fatalf("%q expanded outside home: %q", in, out)
		case tilde && runtime.GOOS != "windows":
			want := filepath.Join(home, strings.TrimLeft(in[1:], `/\`))
			if first, tail, _ := strings.Cut(strings.ReplaceAll(strings.TrimLeft(in[1:], `/\`), `\`, "/"), "/"); first == "Downloads" {
				want = filepath.Join(downloads, tail)
			}
			if out != want {
				t.Fatalf("%q: %q, want %q", in, out, want)
			}
		}
		if !tilde || runtime.GOOS == "windows" {
			continue
		}
		u, err := url.Parse(fileURL(out))
		if err != nil || u.Scheme != "file" || u.Path != filepath.ToSlash(out) || !strings.HasPrefix(fileURL(out), "file:///") {
			t.Fatalf("%q: url %q (%v)", out, fileURL(out), err)
		}
	}
}

// Invariant: xdgDownloads only ever names an absolute folder other than home itself, whatever the
// user-dirs file holds.
func FuzzPropXDGDownloadsNeverNamesHome(f *testing.F) {
	f.Add(`XDG_DOWNLOAD_DIR="$HOME/下载"`)
	f.Add(`XDG_DOWNLOAD_DIR="$HOME"`)
	f.Add(`XDG_DOWNLOAD_DIR="$HOME/"`)
	f.Add("XDG_DOWNLOAD_DIR=relative\n")
	f.Add(`XDG_DOWNLOAD_DIR="/"`)
	f.Fuzz(func(t *testing.T, content string) {
		dir := t.TempDir()
		file := filepath.Join(dir, "user-dirs.dirs")
		if e := os.WriteFile(file, []byte(content), 0o600); e != nil {
			t.Fatal(e)
		}
		home := "/home/u"
		if d := xdgDownloads(file, home); d != "" && (!filepath.IsAbs(d) || filepath.Clean(d) == home) {
			t.Fatalf("%q: %q", content, d)
		}
	})
}

// Invariant: LocalPath never panics and never touches a path that does not start with "~".
func FuzzPropLocalPath(f *testing.F) {
	for _, s := range []string{"~", "~/", `~\x`, "~user/x", "", "/abs", "~/Downloads/a"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, e := LocalPath(s)
		if !strings.HasPrefix(s, "~") && (out != s || e != nil) {
			t.Fatalf("%q -> %q %v", s, out, e)
		}
	})
}

// ---------------------------------------------------------------------------------------------------
// screen text helpers: implicit invariants

// Invariant: promptShown and lastLine never panic; promptShown implies lastLine ends in a prompt character.
// cleanTerminalText never returns control characters and never more than limit bytes.
func FuzzPropScreenHelpers(f *testing.F) {
	f.Add("user@host:~$ ", 120)
	f.Add("\n\n  \n", 4)
	f.Add("", 0)
	f.Add("a\x1b]0;title\x07b", 3)
	f.Fuzz(func(t *testing.T, s string, limit int) {
		if promptShown(s) && !strings.ContainsAny(strings.TrimSpace(lastLine(s))[len(strings.TrimSpace(lastLine(s)))-1:], "$#%>") {
			t.Fatalf("%q", s)
		}
		limit = limit % 1024
		out := cleanTerminalText(s, limit)
		if len(out) > max(limit, 0) {
			t.Fatalf("%q limit %d: %d bytes", s, limit, len(out))
		}
		for _, r := range out {
			if unicode.IsControl(r) {
				t.Fatalf("%q: control %U kept", s, r)
			}
		}
	})
}

// ---------------------------------------------------------------------------------------------------
// reconnect failures (e44fdd0)

// Property: a failed connect or reconnect names its connection: the failure event carries the saved
// connection's id (the tab and the server list mark it) and a host label (its name, else its host).
func TestPropFailedReconnectNamesItsConnection(t *testing.T) {
	r := propRand(41, 42)
	p := desktopFixture(t)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens: every dial is refused at once
	for range 8 {
		c := model.Connection{ID: p.NewID(), Name: "n" + propString(r, propNameRunes, 8), Host: "127.0.0.1", Port: port, User: "u", Auth: "password", Encoding: "utf-8"}
		secret := "pw"
		if e := p.SaveConnection(c, &secret); e != nil {
			t.Fatal(e)
		}
		p.Reconnect(&appui.Session{ID: "gone-" + c.ID, Connection: c})
		var ev appui.Event
		waitUntil(t, "the failure", func() bool {
			for _, e := range p.Poll() {
				if e.Message != "" {
					ev = e
					return true
				}
			}
			return false
		})
		if ev.Failed != c.ID || ev.Host != c.Name {
			t.Fatalf("failure %+v does not name %q (%s)", ev, c.ID, c.Name)
		}
	}
	for range 2000 { // the event itself, for any connection
		c := model.Connection{ID: propString(r, propNameRunes, 4), Name: propString(r, propNameRunes, 4), Host: propString(r, propNameRunes, 4)}
		ev := connectFailure(c, errors.New("x"))
		if ev.Failed != c.ID || (c.Name != "" && ev.Host != c.Name) || (c.Name == "" && ev.Host != c.Host) || ev.Message == "" {
			t.Fatalf("%+v -> %+v", c, ev)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// keyboard-interactive prompts (cc27dfc)

// propKeyboardServer is an in-process SSH server (like desktopSSH) whose only login is keyboard-interactive:
// it asks one question under the challenge name and instruction the test sets, and accepts "ok".
func propKeyboardServer(t *testing.T, challenge func() (name, instruction string)) (model.Connection, string) {
	t.Helper()
	_, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	signer, e := ssh.NewSignerFromKey(priv)
	if e != nil {
		t.Fatal(e)
	}
	cfg := &ssh.ServerConfig{KeyboardInteractiveCallback: func(c ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
		name, instruction := challenge()
		a, e := client(name, instruction, []string{"Code: "}, []bool{false})
		if e != nil || len(a) != 1 || a[0] != "ok" {
			return nil, errors.New("denied")
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	var all sync.Map
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			all.Store(c, true)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer all.Delete(c)
				defer c.Close()
				conn, ch, req, e := ssh.NewServerConn(c, cfg)
				if e != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(req)
				for n := range ch {
					channel, requests, e := n.Accept()
					if e != nil {
						return
					}
					go func() {
						defer channel.Close()
						for r := range requests {
							switch r.Type {
							case "pty-req", "window-change":
								r.Reply(true, nil)
							case "shell":
								r.Reply(true, nil)
								go io.Copy(channel, channel)
							default:
								r.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() { l.Close(); all.Range(func(k, v any) bool { k.(net.Conn).Close(); return true }); wg.Wait() })
	h, ps, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(ps)
	return model.Connection{Host: h, Port: port, Auth: "keyboard", Encoding: "utf-8"}, ssh.FingerprintSHA256(signer.PublicKey())
}

// Property: a keyboard-interactive dialog names the account being logged in to (login user @ address),
// whatever name the server gives its challenge (often empty, sometimes a user-looking string); the challenge
// name and instruction are shown as the message, trimmed.
func TestPropKeyboardPromptNamesTheLoginUser(t *testing.T) {
	r := propRand(43, 44)
	p := desktopFixture(t)
	var mu sync.Mutex
	var name, instruction string
	base, fp := propKeyboardServer(t, func() (string, string) { mu.Lock(); defer mu.Unlock(); return name, instruction })
	userRunes := []rune("abcdefghijklmnopqrstuvwxyz0123456789._-")
	for range 6 {
		mu.Lock()
		name = []string{"", "root", "  admin  ", propString(r, propNameRunes, 8)}[r.IntN(4)]
		instruction = propString(r, propNameRunes, 12)
		n, in := name, instruction
		mu.Unlock()
		c := base
		c.Name, c.User, c.Fingerprint = "kbd", "u"+propString(r, userRunes, 8), fp
		p.Connect(c)
		prompt := awaitEvent(t, p, func(e appui.Event) bool { return e.Prompt != nil }).Prompt
		wantMsg := strings.TrimSpace(strings.TrimSpace(n) + "\n" + strings.TrimSpace(in))
		if prompt.Host != c.User+"@"+c.Address() || prompt.Message != wantMsg {
			t.Fatalf("challenge %q/%q for %s: host %q message %q", n, in, c.User, prompt.Host, prompt.Message)
		}
		prompt.Answers <- []string{"ok"}
		s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
		p.CloseSession(s.ID)
	}
}

// ---------------------------------------------------------------------------------------------------
// agent commands end with their session (e3c2868, 0e53c38)

// Property (model): for any sequence of agent commands starting, finishing on their own, tabs closing and
// the app quitting, closing a tab cancels exactly the commands still running on it (cause: the session was
// closed) and waits for them before the connection goes; quitting does that for every tab; nothing else is
// cancelled. Invariant: the registry of running commands holds exactly the ones not finished.
func TestPropClosingOrQuittingStopsExactlyItsCommands(t *testing.T) {
	r := propRand(45, 46)
	for run := range 5 {
		p := desktopFixture(t)
		var ids []string
		for range 2 + r.IntN(2) {
			p.Local()
			s := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session
			ids = append(ids, s.ID)
		}
		type cmd struct {
			session string
			cause   atomic.Pointer[error]
			finish  func()
			done    atomic.Bool
		}
		var cmds []*cmd
		start := func(id string) {
			c := &cmd{session: id}
			ctx, cancel := context.WithCancelCause(context.Background())
			c.finish = p.agentIO.startExec(id, func(e error) {
				c.cause.Store(&e)
				cancel(e)
			})
			go func() { // the command: it ends when told to, as RunText does on a cancelled context
				<-ctx.Done()
				if c.done.CompareAndSwap(false, true) {
					c.finish()
				}
			}()
			cmds = append(cmds, c)
		}
		// mustStop is the model: the commands a close or the quit had to cancel. Every other command must never
		// be cancelled, whatever its session.
		mustStop := map[*cmd]bool{}
		check := func(what string) {
			for i, c := range cmds {
				cause := c.cause.Load()
				switch stopped := mustStop[c]; {
				case stopped && (cause == nil || !errors.Is(*cause, errSessionClosed) || !c.done.Load()):
					t.Fatalf("run %d %s: command %d on %s not stopped (cause %v, done %v)", run, what, i, c.session, cause, c.done.Load())
				case !stopped && cause != nil:
					t.Fatalf("run %d %s: command %d on %s cancelled", run, what, i, c.session)
				}
			}
			running := 0
			for _, c := range cmds {
				if !c.done.Load() {
					running++
				}
			}
			p.agentIO.mu.Lock()
			registered := 0
			for _, rs := range p.agentIO.execs {
				registered += len(rs)
			}
			p.agentIO.mu.Unlock()
			if registered != running {
				t.Fatalf("run %d %s: %d registered, %d running", run, what, registered, running)
			}
		}
		closed := map[string]bool{}
		for step := range 20 {
			live := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return closed[id] })
			if len(live) == 0 {
				break
			}
			switch k := r.IntN(10); {
			case k < 5:
				start(live[r.IntN(len(live))])
			case k < 8:
				for _, c := range cmds {
					if !c.done.Load() && r.IntN(2) == 0 && c.done.CompareAndSwap(false, true) {
						c.finish()
					}
				}
			default:
				id := live[r.IntN(len(live))]
				// What runs on id at the close must stop; earlier finished ones were never cancelled.
				was := map[*cmd]bool{}
				for _, c := range cmds {
					was[c] = c.session == id && !c.done.Load()
				}
				p.CloseSession(id)
				closed[id] = true
				for c, w := range was {
					if w {
						mustStop[c] = true
						cause := c.cause.Load()
						if cause == nil || !errors.Is(*cause, errSessionClosed) || !c.done.Load() {
							t.Fatalf("run %d step %d: close of %s left a command running", run, step, id)
						}
					}
				}
			}
			check("step " + strconv.Itoa(step))
		}
		var running []*cmd
		for _, c := range cmds {
			if !c.done.Load() {
				running = append(running, c)
			}
		}
		for _, c := range running {
			mustStop[c] = true
		}
		p.Shutdown()
		for _, c := range running {
			if cause := c.cause.Load(); cause == nil || !errors.Is(*cause, errSessionClosed) || !c.done.Load() {
				t.Fatalf("run %d: quitting left a command on %s running", run, c.session)
			}
		}
		check("after quit")
	}
}

// ---------------------------------------------------------------------------------------------------
// exec in the tab's directory (1b785ca)

// Property: shellQuote(s) is read back by a POSIX shell as exactly s, for any s without NUL.
func TestPropShellQuoteRoundTrips(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	r := propRand(47, 48)
	runes := []rune("a Z'\"$`\\!*?;&|<>(){}[]#~\n\t中🙂-=%")
	var words []string
	var script strings.Builder
	script.WriteString("printf '%s\\0'")
	for range 300 {
		w := propString(r, runes, 12)
		words = append(words, w)
		script.WriteString(" " + shellQuote(w))
	}
	out, e := exec.Command("/bin/sh", "-c", script.String()).Output()
	if e != nil {
		t.Fatal(e)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(got) != len(words) {
		t.Fatalf("%d words back, %d sent", len(got), len(words))
	}
	for i := range words {
		if got[i] != words[i] {
			t.Fatalf("%q came back as %q (quoted %s)", words[i], got[i], shellQuote(words[i]))
		}
	}
}

// Property: for any directory the tab reports (quotes, spaces, $, backquotes, operators, CJK in its name),
// an agent command runs as a whole in it; once the directory is gone, no part of any command runs, whatever
// its operators, comments or line breaks, and the caller hears cwd_missing naming the path.
func TestPropExecRunsInTheTabsDirectoryOrNotAtAll(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	r := propRand(49, 50)
	p := desktopFixture(t)
	server := testServer(t)
	s := connectAs(t, p, server, "cwd-prop", "utf-8")
	b := agentBackend{p}
	runes := []rune("ab '\"$`;&|()中-")
	tails := []string{"; ", " || ", " && ", "\n", " & wait; ", " # c\n"}
	for i := range 5 {
		dir := filepath.Join(server.Root, "d"+strconv.Itoa(i)+propString(r, runes, 8))
		if e := os.Mkdir(dir, 0o700); e != nil {
			t.Fatal(e)
		}
		trackDir(t, p, s.ID, dir)
		ok := []string{"; ", " && ", "\n", " # c\n", " & wait; "} // each runs pwd after echo
		res, e := b.Exec(context.Background(), s.ID, "echo a"+ok[r.IntN(len(ok))]+"pwd")
		if e != nil || !strings.HasSuffix(res.Output, dir+"\n") || res.ActualCWD != dir {
			t.Fatalf("%q: %+v %v", dir, res, e)
		}
		if e := os.Remove(dir); e != nil {
			t.Fatal(e)
		}
		marker := filepath.Join(server.Root, "ran-"+strconv.Itoa(i))
		command := "echo first"
		for range 1 + r.IntN(3) {
			command += tails[r.IntN(len(tails))] + "true"
		}
		command += tails[r.IntN(len(tails))] + "touch " + shellQuote(marker)
		res, e = b.Exec(context.Background(), s.ID, command)
		if codeOf(e) != "cwd_missing" || !strings.Contains(e.Error(), dir) || res.Output != "" || res.ActualCWD != "" {
			t.Fatalf("%q in missing %q: %+v %v", command, dir, res, e)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%q ran although %q is gone", command, dir)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// session_list order (13ab37d)

// Property (model): for any sequence of tabs opening, reconnecting and closing, session_list lists the open
// sessions in creation order, a reconnect taking its predecessor's place, the same on every call.
// Invariant: the platform's order has no duplicates and names only sessions it holds.
func TestPropSessionListFollowsCreationOrder(t *testing.T) {
	r := propRand(51, 52)
	p := desktopFixture(t)
	var want []string
	open := func() string {
		p.Local()
		return awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil }).Session.ID
	}
	for step := range 14 {
		switch k := r.IntN(5); {
		case k < 2 || len(want) < 2:
			want = append(want, open())
		case k < 4:
			i := r.IntN(len(want))
			old := want[i]
			p.Reconnect(&appui.Session{ID: old, Local: true})
			next := awaitEvent(t, p, func(e appui.Event) bool { return e.Session != nil && e.Session.Replaces == old }).Session.ID
			want[i] = next
			p.CloseSession(old) // the window closes the replaced terminal
		default:
			i := r.IntN(len(want))
			p.CloseSession(want[i])
			want = slices.Delete(want, i, i+1)
		}
		for range 5 {
			var got []string
			for _, s := range (agentBackend{p}).Sessions() {
				got = append(got, s.ID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("step %d: session_list %v, want %v", step, got, want)
			}
		}
		p.mu.Lock()
		order := slices.Clone(p.order)
		inSessions := true
		for _, id := range order {
			inSessions = inSessions && p.sessions[id] != nil
		}
		p.mu.Unlock()
		if len(slices.Compact(slices.Sorted(slices.Values(order)))) != len(order) || !inSessions {
			t.Fatalf("step %d: order %v has duplicates or closed sessions", step, order)
		}
	}
	for _, id := range want {
		p.CloseSession(id)
	}
}

// ---------------------------------------------------------------------------------------------------
// automatic shell integration (21f3ac0, 862bfd3)

// Property: with Shell 集成 "自动", every SSH session the platform registers gets the hook line typed at its
// prompt, without a window: a first connect and any chain of reconnects alike.
func TestPropEverySSHSessionGetsTheHookLine(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	t.Setenv("SHELL", "/bin/bash")
	r := propRand(53, 54)
	p := autoIntegration(t, "auto")
	server := testServer(t)
	events := &inbox{t: t, p: p}
	line := ". ~/.cache/nextshell/osc7.sh"
	var live []*appui.Session
	for step := range 4 {
		var s *appui.Session
		if len(live) == 0 || r.IntN(2) == 0 {
			p.Connect(server.Options().Connection)
			s = events.await(func(e appui.Event) bool { return e.Session != nil }).Session
		} else {
			i := r.IntN(len(live))
			old := live[i]
			p.Reconnect(old)
			s = events.await(func(e appui.Event) bool { return e.Session != nil && e.Session.Replaces == old.ID }).Session
			live = slices.Delete(live, i, i+1)
			p.CloseSession(old.ID)
		}
		live = append(live, s)
		s.Terminal.Feed([]byte("tester@host:~$ "))
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(s.Terminal.Text(), line); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("step %d: session %s (replaces %q) never got the line: %q", step, s.ID, s.Replaces, s.Terminal.Text())
			}
		}
	}
	for _, s := range live {
		p.CloseSession(s.ID)
	}
}

// Property (abd1940): the bash hook reports any directory exactly: its OSC 7 path, percent-decoded, is
// the directory, whatever bytes its name holds, under every bash here (macOS /bin/bash is 3.2, which
// sign-extended bytes >= 0x80).
func TestPropBashHookReportsAnyDirectory(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	r := propRand(55, 56)
	hook, e := shellintegration.Command("bash")
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	var dirs []string
	for i := range 60 {
		var b []byte
		for range 1 + r.IntN(8) {
			switch r.IntN(8) {
			case 0:
				b = append(b, byte(0x80+r.IntN(0x80))) // any high byte, valid UTF-8 or not
			case 1, 2, 3:
				b = utf8.AppendRune(b, []rune("中文한🙂é")[r.IntN(5)])
			default:
				const ascii = " !\"#$%&'()*;<=>?@[\\]^`{|}~,+azAZ09._-"
				b = append(b, ascii[r.IntN(len(ascii))])
			}
		}
		dir := filepath.Join(root, strconv.Itoa(i)+string(b))
		if e := os.Mkdir(dir, 0o700); e != nil {
			continue // a name this file system refuses (macOS wants UTF-8)
		}
		dirs = append(dirs, dir)
	}
	if len(dirs) < 20 {
		t.Fatalf("only %d directories could be made", len(dirs))
	}
	seen := map[string]bool{}
	for _, bash := range []string{"/bin/bash", "bash"} {
		path, e := exec.LookPath(bash)
		if e != nil {
			continue
		}
		if real, e := filepath.EvalSymlinks(path); e == nil {
			path = real
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		script := hook + "\nfor d in \"$@\"; do cd -- \"$d\" && __nextshell_emit_cwd; done"
		out, e := exec.Command(path, append([]string{"--noprofile", "--norc", "-c", script, "bash"}, dirs...)...).Output()
		if e != nil {
			t.Fatal(path, e)
		}
		var reported []string
		for _, part := range strings.Split(string(out), "\x1b]7;file://localhost")[1:] {
			p, _, _ := strings.Cut(part, "\x07")
			reported = append(reported, p)
		}
		if len(reported) < len(dirs) {
			t.Fatalf("%s: %d reports for %d directories", path, len(reported), len(dirs))
		}
		reported = reported[len(reported)-len(dirs):]
		for i, enc := range reported {
			dec, err := url.PathUnescape(enc)
			if err != nil || dec != dirs[i] {
				t.Fatalf("%s: %q reported as %q (%q, %v)", path, dirs[i], enc, dec, err)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// cross-session moves (52d119d)

// Property: a cut/paste between two sessions is accepted only when both are the same account on the same
// verified server: same address, user and proxy route, and the same non-empty pinned fingerprint; any
// other pair is refused before anything is queued. The same session is always accepted.
func TestPropCrossSessionMoveNeedsTheSameVerifiedServer(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	r := propRand(57, 58)
	p := desktopFixture(t)
	server := testServer(t)
	real := connectAs(t, p, server, "move-prop", "utf-8")
	p.mu.Lock()
	ssh := p.sshSessions[real.ID]
	p.mu.Unlock()
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	for i := range 300 {
		a := model.Connection{Host: pick("10.0.0.1", "10.0.0.2"), Port: 22, User: pick("root", "ops"), ProxyID: pick("", "px"), Fingerprint: pick("", "SHA256:a", "SHA256:b")}
		b := a
		switch r.IntN(6) {
		case 0:
			b.Host = pick("10.0.0.1", "10.0.0.2")
		case 1:
			b.User = pick("root", "ops")
		case 2:
			b.ProxyID = pick("", "px")
		case 3:
			b.Fingerprint = pick("", "SHA256:a", "SHA256:b")
		case 4:
			b.Port = 2222
		}
		src, dst := "prop-src-"+strconv.Itoa(i), "prop-dst-"+strconv.Itoa(i)
		if r.IntN(8) == 0 {
			dst = src
			b = a
		}
		p.mu.Lock()
		p.sshSessions[src], p.sshSessions[dst] = ssh, ssh
		p.credentials[src], p.credentials[dst] = a, b
		p.mu.Unlock()
		want := src == dst || a.Address() == b.Address() && a.User == b.User && a.ProxyID == b.ProxyID && a.Fingerprint != "" && a.Fingerprint == b.Fingerprint
		id, e := p.QueueTransfer(appui.TransferRequest{Kind: "move", Session: src, TargetSession: dst, Remote: "/nonexistent-prop/a", Destination: "/nonexistent-prop/b"})
		if (e == nil) != want {
			t.Fatalf("%+v -> %+v: accepted=%v, want %v (%v)", a, b, e == nil, want, e)
		}
		if id != "" {
			p.CancelTransfer(id)
		}
		p.mu.Lock()
		delete(p.sshSessions, src)
		delete(p.sshSessions, dst)
		delete(p.credentials, src)
		delete(p.credentials, dst)
		p.mu.Unlock()
	}
}

// ---------------------------------------------------------------------------------------------------
// handshake limit (bb1d13f)

// Property: however many connects are started at once towards however many endpoints, no endpoint ever has
// more than dialLimit handshakes in flight, each endpoint still gets up to dialLimit of them (one busy
// server does not hold back another), and every waiting dial returns when its context ends.
func TestPropAtMostDialLimitHandshakesPerEndpoint(t *testing.T) {
	r := propRand(59, 60)
	p := desktopFixture(t)
	for run := range 3 {
		type endpoint struct {
			l          net.Listener
			open, peak atomic.Int32
			conns      sync.Map
		}
		var eps []*endpoint
		for range 1 + r.IntN(3) {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			ep := &endpoint{l: l}
			go func() {
				for {
					c, e := l.Accept()
					if e != nil {
						return
					}
					n := ep.open.Add(1)
					for {
						old := ep.peak.Load()
						if n <= old || ep.peak.CompareAndSwap(old, n) {
							break
						}
					}
					ep.conns.Store(c, true)
					go func() { // a server that never answers: the handshake hangs until the client gives up
						io.Copy(io.Discard, c)
						ep.conns.Delete(c)
						ep.open.Add(-1)
						c.Close()
					}()
				}
			}()
			eps = append(eps, ep)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wanted := make([]int, len(eps))
		for i, ep := range eps {
			wanted[i] = 1 + r.IntN(14)
			port := ep.l.Addr().(*net.TCPAddr).Port
			for range wanted[i] {
				wg.Add(1)
				go func() {
					defer wg.Done()
					o := sshclient.Options{Connection: model.Connection{Name: "dial", Host: "127.0.0.1", Port: port, User: "u", Auth: "password", Secret: "x", Encoding: "utf-8"}, Timeout: time.Minute}
					if s, e := p.dial(ctx, o); e == nil {
						s.Close()
					}
				}()
			}
		}
		for i, ep := range eps {
			want := int32(min(wanted[i], dialLimit))
			waitUntil(t, "handshakes to start", func() bool { return ep.open.Load() >= want })
		}
		time.Sleep(50 * time.Millisecond) // room for an extra one to sneak in
		for i, ep := range eps {
			if peak := ep.peak.Load(); peak > dialLimit || peak < int32(min(wanted[i], dialLimit)) {
				t.Fatalf("run %d endpoint %d: %d dials, peak %d in flight", run, i, wanted[i], peak)
			}
		}
		cancel()
		finished := make(chan struct{})
		go func() { wg.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Fatalf("run %d: dials still waiting after their context ended", run)
		}
		for _, ep := range eps {
			ep.l.Close()
			ep.conns.Range(func(k, v any) bool { k.(net.Conn).Close(); return true })
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// MCP endpoint and auto-approval (2194da4, 9c273f0)

// Property (model): for any sequence of turning MCP on and off, choosing an auto-approval, the emergency
// stop and resume, rotating the token and restarting the app:
//   - the saved "MCP on" is the last choice the user made with the switch (not quitting), and a restart
//     turns MCP on exactly when it is saved (2194da4);
//   - 始终 is saved exactly when the last successful choice was 始终 and no emergency stop, token rotation or
//     other choice came after it; a restart with MCP on brings it back, otherwise auto-approval is off;
//   - no auto-approval can be chosen while MCP is off (9c273f0).
func TestPropAgentEndpointAndAutoApprovalFollowTheModel(t *testing.T) {
	r := propRand(61, 62)
	p := desktopFixture(t)
	p.SetAgentPort("0")
	t.Cleanup(func() { p.agentEndpoint(false) })
	var mcpSaved, running, always bool
	durations := []time.Duration{0, agent.Always, agent.UntilExit, time.Minute}
	for step := range 400 {
		what := ""
		switch k := r.IntN(12); {
		case k < 3:
			on := r.IntN(2) == 0
			what = "switch " + strconv.FormatBool(on)
			if e := p.AgentEndpoint(on); e != nil {
				t.Fatal(e)
			}
			mcpSaved, running = on, on
		case k < 6:
			d := durations[r.IntN(len(durations))]
			if r.IntN(2) == 0 {
				d = agent.Always // the state every later step must keep or clear correctly
			}
			what = "auto-approve " + d.String()
			halted := p.gateway.Halted()
			e := p.AgentAutoApprove(d)
			switch {
			case d != 0 && !running:
				if e == nil || !hasHan(e.Error()) {
					t.Fatalf("step %d: auto-approval %v accepted with MCP off (%v)", step, d, e)
				}
			case d != agent.Always:
				always = false
				if d != 0 && halted != (e != nil) {
					t.Fatalf("step %d: halted=%v but error %v", step, halted, e)
				}
			default:
				if halted != (e != nil) {
					t.Fatalf("step %d: halted=%v but error %v", step, halted, e)
				}
				always = always || !halted
			}
		case k < 8:
			h := r.IntN(3) == 0
			what = "halt " + strconv.FormatBool(h)
			p.AgentHalt(h)
			if h {
				always = false
			}
		case k < 9:
			what = "rotate"
			if _, e := p.AgentToken(true); e != nil {
				t.Fatal(e)
			}
			if running {
				always = false
			}
		default:
			what = "restart"
			p.agentEndpoint(false) // quitting is not turning it off
			p.gateway = agent.New(agentBackend{p}, p.Invalidate)
			p.gateway.Halt(true)
			p.RestoreAgentEndpoint()
			running = mcpSaved
			if a := p.AgentAutoApproval(); a.On != (running && always) || a.Always != (running && always) {
				t.Fatalf("step %d: after a restart (mcp %v, 始终 %v) auto-approval is %+v", step, running, always, a)
			}
		}
		saved, _ := p.store.UIState(mcpEnabledKey)
		if (saved == "1") != mcpSaved || (p.AgentOverview().URL != "") != running || p.autoApproveAlways() != always {
			t.Fatalf("step %d (%s): saved mcp %q running %v 始终 %v; model %v %v %v", step, what, saved, p.AgentOverview().URL != "", p.autoApproveAlways(), mcpSaved, running, always)
		}
		if a := p.AgentAutoApproval(); a.Always && !always {
			t.Fatalf("step %d (%s): shows 始终 that is not saved", step, what)
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// sync loop lifecycle (9c273f0)

// syncLoops counts the goroutines running syncLoop.
func syncLoops() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "desktop.(*Platform).syncLoop(")
}

// Property: however starts (立即同步, a restart, SyncCopy) and stops (sign-out, a switch of account) race,
// at most one sync loop runs, and after a stop none does: no loop is orphaned where no stop reaches it. A
// start whose account read predates a stop installs nothing. While sign-out runs, 立即同步 starts nothing.
func TestPropSyncStartsAndStopsNeverOrphanALoop(t *testing.T) {
	r := propRand(63, 64)
	server := syncTestServer(t)
	p := desktopFixture(t)
	p.SyncSignIn(server, "", "alice", "alice-pw", "")
	awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已登录同步服务器") })
	s := p.sync
	defer func() { syncStartRead = nil }()
	for run := range 25 {
		k := 1 + r.IntN(4)
		stopInside := r.IntN(3) == 0
		var arrived atomic.Int32
		gate := make(chan struct{})
		var once sync.Once
		syncStartRead = func() { // every start reaches the install together: the widest race
			if arrived.Add(1) == int32(k) {
				if stopInside {
					p.stopSync() // sign-out between the account read and the install
				}
				close(gate)
			}
			select {
			case <-gate:
			case <-time.After(2 * time.Second):
				once.Do(func() { close(gate) })
			}
		}
		var wg sync.WaitGroup
		for range k {
			wg.Add(1)
			go func() { defer wg.Done(); p.startSync() }()
		}
		wg.Wait()
		syncStartRead = nil
		s.mu.Lock()
		installed := s.cancel != nil
		s.mu.Unlock()
		if stopInside && installed {
			t.Fatalf("run %d: a start that read the account before a stop installed its loop", run)
		}
		waitUntil(t, "at most one loop", func() bool { return syncLoops() <= 1 })
		p.stopSync()
		waitUntil(t, "no loop after the stop", func() bool { return syncLoops() == 0 })
	}
	// 立即同步 while sign-out runs.
	for range 20 {
		s.mu.Lock()
		s.signingOut = true
		s.mu.Unlock()
		for range 1 + r.IntN(3) {
			p.SyncNow()
		}
		s.mu.Lock()
		installed := s.cancel != nil
		s.signingOut = false
		s.mu.Unlock()
		if installed {
			t.Fatal("立即同步 during sign-out started a loop")
		}
	}
}

func syncTestServer(t *testing.T) string {
	t.Helper()
	ref := syncref.New()
	ref.AddAccount("alice", "alice-pw", syncapi.RoleAdmin)
	server := httptest.NewServer(ref)
	t.Cleanup(server.Close)
	return server.URL
}

// ---------------------------------------------------------------------------------------------------
// import (1954d5c)

// Property: for any file of hosts, many sharing one endpoint with each other or with saved hosts, a
// "rename-copy" import adds every entry, under distinct names, and its message reports the number of hosts
// it actually added; "skip" adds only entries whose endpoint is new and reports those.
func TestPropImportReportsTheHostsItAdded(t *testing.T) {
	r := propRand(65, 66)
	for run := range 6 {
		p := desktopFixture(t)
		for i := range r.IntN(3) {
			c := model.Connection{ID: p.NewID(), Name: "saved" + strconv.Itoa(i), Host: "h" + strconv.Itoa(r.IntN(3)) + ".test", Port: 22, User: "u", Auth: "password", Encoding: "utf-8"}
			if e := p.SaveConnection(c, nil); e != nil {
				t.Fatal(e)
			}
		}
		before, _ := p.store.Connections()
		endpoints := map[string]bool{}
		for _, c := range before {
			endpoints[endpoint(c)] = true
		}
		var entries []any
		newEndpoints := map[string]bool{}
		for range 1 + r.IntN(6) {
			host := "h" + strconv.Itoa(r.IntN(3)) + ".test"
			entries = append(entries, map[string]any{"name": []string{"dup", "box", "saved0"}[r.IntN(3)], "host": host, "port": 22, "username": "u", "authType": "password"})
			c := model.Connection{Host: host, Port: 22, User: "u"}
			if !endpoints[endpoint(c)] {
				newEndpoints[endpoint(c)] = true
			}
		}
		policy := []string{"rename-copy", "skip"}[r.IntN(2)]
		file := filepath.Join(t.TempDir(), "hosts.json")
		raw, _ := json.Marshal(map[string]any{"format": "nextshell-connections", "version": 1, "connections": entries})
		if e := os.WriteFile(file, raw, 0o600); e != nil {
			t.Fatal(e)
		}
		p.PreviewImport(file, "", "nextshell")
		preview := awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil }).Import
		p.CommitImport(preview.Token, "", policy)
		msg := awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") }).Message
		after, _ := p.store.Connections()
		added := len(after) - len(before)
		var reported, skipped int
		if _, e := fmt.Sscanf(msg, "已导入 %d 个主机，跳过 %d 个", &reported, &skipped); e != nil {
			t.Fatalf("run %d: %q: %v", run, msg, e)
		}
		want := len(entries)
		if policy == "skip" {
			want = 0
			seen := map[string]bool{}
			for _, en := range entries {
				m := en.(map[string]any)
				c := model.Connection{Host: m["host"].(string), Port: 22, User: "u"}
				if !endpoints[endpoint(c)] && !seen[endpoint(c)] {
					want++
				}
				seen[endpoint(c)] = true // an entry imported earlier in the file counts as saved
			}
		}
		names := map[string]bool{}
		for _, c := range after {
			names[c.Name] = true
		}
		if added != want || reported != added || skipped != len(entries)-added || policy == "rename-copy" && len(names) != len(after) {
			t.Fatalf("run %d %s: %d entries, added %d (want %d), reported %q; names %v", run, policy, len(entries), added, want, msg, names)
		}
	}
}

// Counterexample (42946b3 vs 1954d5c): the devtools --import (cmd/nextshell importFile, nextshell_devtools
// builds only) scanned for "已导入 %d 个连接" after the UI copy rewrite changed CommitImport to
// "已导入 %d 个主机，跳过 %d 个", so --agent-test --import failed for every file. importFile now reads the message
// with ParseImported, which shares the format with CommitImport.
// Property: whatever CommitImport reports for an import, ParseImported accepts it with the counts it reports,
// and it rejects other messages (a failure, a truncated or extended copy).
func TestPropImportMessageScansAsDevtoolsExpects(t *testing.T) {
	r := propRand(91, 92)
	p := desktopFixture(t)
	for run := range 6 {
		before, _ := p.store.Connections()
		var entries []any
		for range 1 + r.IntN(4) {
			entries = append(entries, map[string]any{"name": "e", "host": "h" + strconv.Itoa(r.IntN(3)) + ".test", "port": 22, "username": "u", "authType": "password"})
		}
		policy := []string{"rename-copy", "skip"}[r.IntN(2)]
		file := filepath.Join(t.TempDir(), "hosts.json")
		raw, _ := json.Marshal(map[string]any{"format": "nextshell-connections", "version": 1, "connections": entries})
		if e := os.WriteFile(file, raw, 0o600); e != nil {
			t.Fatal(e)
		}
		p.PreviewImport(file, "", "nextshell")
		preview := awaitEvent(t, p, func(e appui.Event) bool { return e.Import != nil }).Import
		p.CommitImport(preview.Token, "", policy)
		msg := awaitEvent(t, p, func(e appui.Event) bool { return strings.HasPrefix(e.Message, "已导入 ") }).Message
		after, _ := p.store.Connections()
		n, skipped, ok := ParseImported(msg)
		if !ok || n != len(after)-len(before) || skipped != len(entries)-n {
			t.Fatalf("run %d %s: %q parses as (%d, %d, %v); added %d of %d", run, policy, msg, n, skipped, ok, len(after)-len(before), len(entries))
		}
		for _, bad := range []string{msg[:len(msg)-1], msg + "x", "x" + msg, "已导入 " + strconv.Itoa(n) + " 个连接", "导入失败", ""} {
			if _, _, ok := ParseImported(bad); ok {
				t.Fatalf("ParseImported accepted %q", bad)
			}
		}
	}
}

// ---------------------------------------------------------------------------------------------------
// device key backup (7e4e000)

// Property: a device key backup is readable by the user only, whatever file it replaces (WriteFile keeps a
// replaced file's mode), and it restores the profile it was taken from.
func TestPropDeviceKeyBackupIsPrivateAndRestores(t *testing.T) {
	testutil.RequirePOSIXRemote(t) // file modes
	r := propRand(67, 68)
	dir := t.TempDir()
	db := filepath.Join(dir, "profile.db")
	p, e := Open(db)
	if e != nil {
		t.Fatal(e)
	}
	secret := "pw"
	if e := p.SaveConnection(model.Connection{ID: p.NewID(), Name: "x", Host: "h", Port: 22, User: "u", Auth: "password", Encoding: "utf-8"}, &secret); e != nil {
		t.Fatal(e)
	}
	var last []byte
	for i := range 10 {
		file := filepath.Join(dir, "backup-"+strconv.Itoa(i%3)+".json")
		if r.IntN(2) == 0 {
			mode := []os.FileMode{0o644, 0o666, 0o640, 0o604, 0o600}[r.IntN(5)]
			os.WriteFile(file, []byte("old"), mode)
			os.Chmod(file, mode)
		}
		if e := p.BackupDeviceKey(file); e != nil {
			t.Fatal(e)
		}
		st, e := os.Stat(file)
		if e != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("backup %d: mode %v %v", i, st.Mode().Perm(), e)
		}
		if last, e = os.ReadFile(file); e != nil || !json.Valid(last) {
			t.Fatalf("backup %d: %q %v", i, last, e)
		}
	}
	p.Shutdown()
	if e := storage.RestoreDeviceKey(db, nil, last); e != nil {
		t.Fatal("the backup does not restore its profile:", e)
	}
}

// ---------------------------------------------------------------------------------------------------
// exec output encoding (13ab37d)

// Property: an agent command on a host with a legacy encoding speaks it both ways: for any text that
// encoding can hold, the command goes out in it and its output comes back as the same text.
func TestPropExecSpeaksTheHostEncoding(t *testing.T) {
	testutil.RequirePOSIXRemote(t)
	r := propRand(69, 70)
	p := desktopFixture(t)
	server := testServer(t)
	s := connectAs(t, p, server, "gbk-prop", "gbk")
	b := agentBackend{p}
	runes := []rune("abc 012中文测试服务器连接主机，。")
	for range 8 {
		text := propString(r, runes, 12)
		gbk, e := simplifiedchinese.GBK.NewEncoder().String(text)
		if e != nil {
			t.Fatal(e)
		}
		var octal strings.Builder
		for _, c := range []byte(gbk) {
			fmt.Fprintf(&octal, "\\%03o", c)
		}
		// The output is made from the GBK bytes by printf; the command's own text echoes back through the
		// encoder: both must read as text.
		res, e := b.Exec(context.Background(), s.ID, "printf '"+octal.String()+"'; printf %s "+shellQuote(text)+" >&2")
		if e != nil || res.Output != text || res.Stderr != text {
			t.Fatalf("%q: out %q err %q %v", text, res.Output, res.Stderr, e)
		}
	}
}
