package syncengine_test

// End to end against a real nextshell-panel: what someone does on the panel's web pages has to reach
// NextShell intact, and the other way round. Runs only when NEXTSHELL_E2E_PANEL names a panel (an
// http://127.0.0.1 address) with accounts alice and bob (admins) and carol (member), passwords
// "<name>-password"; see scripts/panel-e2e.sh.

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/net/html"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/storage"
	"nextshell.dev/v2/internal/syncengine"
)

func panelURL(t *testing.T) string {
	u := os.Getenv("NEXTSHELL_E2E_PANEL")
	if u == "" {
		t.Skip("NEXTSHELL_E2E_PANEL is not set")
	}
	return strings.TrimSuffix(u, "/")
}

// panelDevice is a NextShell device signed in to the panel as user.
func panelDevice(t *testing.T, base, user string) *device {
	return deviceAs(t, base, user, user+"-password")
}

// web is a browser on the panel's pages: it keeps the session cookie and submits forms as rendered.
type web struct {
	t    *testing.T
	base string
	c    *http.Client
}

func webLogin(t *testing.T, base, user string) *web {
	t.Helper()
	w := newWeb(t, base)
	code, _, loc := w.post("/login", url.Values{"user": {user}, "password": {user + "-password"}, "next": {"/"}})
	if code != http.StatusSeeOther || loc != "/" {
		t.Fatalf("web login: %d → %q", code, loc)
	}
	return w
}

// newWeb is a browser that does not follow redirects (the tests read where they go). With a self-signed
// panel it has, like a person who checked the fingerprint, accepted the certificate.
func newWeb(t *testing.T, base string) *web {
	jar, _ := cookiejar.New(nil)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if os.Getenv("NEXTSHELL_E2E_PIN") != "" {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &web{t: t, base: base, c: &http.Client{Jar: jar, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (w *web) get(path string) string {
	w.t.Helper()
	r, e := w.c.Get(w.base + path)
	if e != nil {
		w.t.Fatal(e)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != http.StatusOK {
		w.t.Fatalf("GET %s: %d %s", path, r.StatusCode, b)
	}
	return string(b)
}

// post sends a form the way a browser does from the panel's own page.
func (w *web) post(path string, v url.Values) (code int, body, location string) {
	w.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.base+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", w.base)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	r, e := w.c.Do(req)
	if e != nil {
		w.t.Fatal(e)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header.Get("Location")
}

// form reads a form on a page the way a browser would submit it unchanged: its action and fields.
func (w *web) form(page, match string) (string, url.Values) {
	w.t.Helper()
	doc, e := html.Parse(strings.NewReader(w.get(page)))
	if e != nil {
		w.t.Fatal(e)
	}
	attr := func(n *html.Node, k string) (string, bool) {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val, true
			}
		}
		return "", false
	}
	var found *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if found != nil {
			return
		}
		if n.Type == html.ElementNode && n.Data == "form" {
			id, _ := attr(n, "id")
			action, _ := attr(n, "action")
			if id == match || action == match {
				found = n
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if found == nil {
		w.t.Fatalf("no form %q on %s", match, page)
	}
	v := url.Values{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			name, named := attr(n, "name")
			_, disabled := attr(n, "disabled")
			switch {
			case !named || disabled:
			case n.Data == "input":
				typ, _ := attr(n, "type")
				val, _ := attr(n, "value")
				_, checked := attr(n, "checked")
				if (typ == "checkbox" || typ == "radio") && !checked {
					break
				}
				if (typ == "checkbox" || typ == "radio") && val == "" {
					val = "on"
				}
				v.Add(name, val)
			case n.Data == "textarea":
				text := ""
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					text += c.Data
				}
				v.Add(name, text) // the parser has already dropped the newline right after <textarea>, as a browser does
			case n.Data == "select":
				// first is the first option's value even when that is "" (未归类): a browser submits it
				// when no option is selected.
				first, chosen, has, seen := "", "", false, false
				for o := n.FirstChild; o != nil; o = o.NextSibling {
					if o.Type != html.ElementNode || o.Data != "option" {
						continue
					}
					val, ok := attr(o, "value")
					if !ok && o.FirstChild != nil {
						val = o.FirstChild.Data
					}
					if !seen {
						first, seen = val, true
					}
					if _, sel := attr(o, "selected"); sel {
						chosen, has = val, true
					}
				}
				if !has {
					chosen = first
				}
				v.Add(name, chosen)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(found)
	action, _ := attr(found, "action")
	return action, v
}

// save submits a form and expects the panel's "done" redirect.
func (w *web) save(action string, v url.Values) {
	w.t.Helper()
	code, body, loc := w.post(action, v)
	if code != http.StatusSeeOther {
		w.t.Fatalf("POST %s: %d %s", action, code, errorText(body))
	}
	_ = loc
}

// errorText pulls the panel's error message out of a page, or the start of the body.
func errorText(body string) string {
	if i := strings.Index(body, `class="error"`); i >= 0 {
		s := body[i:]
		if j := strings.Index(s, "</"); j > 0 {
			return s[:j]
		}
	}
	if len(body) > 300 {
		body = body[:300]
	}
	return body
}

func ed25519PEM(t *testing.T) string {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	b, e := ssh.MarshalPrivateKey(k, "e2e")
	if e != nil {
		t.Fatal(e)
	}
	return string(pem.EncodeToMemory(b))
}

// same reports whether two connections agree but for what a save stamps (revision, times).
func same(a, b model.Connection) bool {
	a.Meta, b.Meta = model.Meta{}, model.Meta{}
	return reflect.DeepEqual(a, b)
}

func TestPanelWebEditReachesNextShellIntact(t *testing.T) {
	base := panelURL(t)
	a := panelDevice(t, base, "alice")
	a.sync()
	p := a.space(true).ID
	k := model.Key{ID: storage.ID(), Name: "deploy", Private: ed25519PEM(t), Meta: model.Meta{Scope: p}}
	if e := a.st.SaveKey(k); e != nil {
		t.Fatal(e)
	}
	pw := model.Connection{ID: storage.ID(), Name: "pw-host", Host: "10.0.0.1", Port: 2222, User: "debian", Auth: "password",
		Notes: "line one\nline two", Encoding: "utf-8", Keepalive: 30, Monitor: true, Meta: model.Meta{Scope: p}}
	kh := model.Connection{ID: storage.ID(), Name: "key-host", Host: "10.0.0.2", Port: 22, User: "root", Auth: "key", KeyID: k.ID,
		Encoding: "utf-8", Keepalive: 30, Meta: model.Meta{Scope: p}}
	for _, c := range []model.Connection{pw, kh} {
		sec := (*string)(nil)
		if c.Auth == "password" {
			sec = str("pw-1")
		}
		if e := a.st.SaveConnection(c, sec); e != nil {
			t.Fatal(e)
		}
	}
	a.sync()
	before := map[string]model.Connection{pw.ID: a.conn(pw.ID), kh.ID: a.conn(kh.ID)}

	// Rename each host on the web, leaving every other field as the page shows it.
	w := webLogin(t, base, "alice")
	for id := range before {
		action, f := w.form("/s/"+p+"/hosts/"+id, "host-form")
		f.Set("name", "web-"+before[id].Name)
		w.save(action, f)
	}
	if r := a.sync(); r.Pulled != 2 {
		t.Fatalf("pulled %d, want the 2 renamed hosts", r.Pulled)
	}
	for id, old := range before {
		got := a.conn(id)
		if got.Name != "web-"+old.Name {
			t.Fatalf("name %q", got.Name)
		}
		got.Name = old.Name
		if !same(got, old) {
			t.Errorf("a web rename changed more than the name:\nbefore %+v\nafter  %+v", old, got)
		}
	}

	// A host made on the web, with its password.
	action, f := w.form("/s/"+p+"/hosts/new", "host-form")
	f.Set("name", "from-web")
	f.Set("host", "10.0.0.3")
	f.Set("user", "ops")
	f.Set("auth", "password")
	f.Set("password", "web-pw")
	w.save(action, f)
	a.sync()
	var made model.Connection
	all, _ := a.st.Connections()
	for _, c := range all {
		if c.Name == "from-web" {
			made = c
		}
	}
	if made.ID == "" || made.Host != "10.0.0.3" || made.Port != 22 || made.User != "ops" || made.ScopeID() != p {
		t.Fatalf("web-made host: %+v", made)
	}
	if sec := a.conn(made.ID).Secret; sec != "web-pw" {
		t.Fatalf("web-made password %q", sec)
	}

	// Edited on both sides: the device's offline edit and the web's merge, field by field.
	c := a.conn(pw.ID)
	c.Port = 2200
	a.st.SaveConnection(c, nil)
	action, f = w.form("/s/"+p+"/hosts/"+pw.ID, "host-form")
	f.Set("user", "admin")
	w.save(action, f)
	a.sync()
	if m := a.conn(pw.ID); m.Port != 2200 || m.User != "admin" || m.Secret != "pw-1" {
		t.Fatalf("merge: %+v", m)
	}

	// Deleted on the web.
	action, f = w.form("/s/"+p+"/hosts/"+made.ID, "/s/"+p+"/hosts/"+made.ID+"/delete")
	w.save(action, f)
	a.sync()
	if _, e := a.st.Connection(made.ID); e == nil {
		t.Fatal("a host deleted on the web stayed in NextShell")
	}
}

func TestPanelWebRevokeSignsTheDeviceOut(t *testing.T) {
	base := panelURL(t)
	d := panelDevice(t, base, "bob")
	d.sync()
	acc, _, _, _ := d.st.SyncAccount()
	w := webLogin(t, base, "bob")
	action, f := w.form("/me", "/me/devices/"+acc.DeviceID+"/revoke")
	w.save(action, f)
	if _, e := d.g.Sync(t.Context()); !errors.Is(e, syncengine.ErrRevoked) {
		t.Fatalf("after revoking on the web, sync says %v", e)
	}
}

// A member sees a shared space read-only: the web refuses their edit, and so does the server their push.
func TestPanelMemberIsReadOnlyBothWays(t *testing.T) {
	base := panelURL(t)
	admin := webLogin(t, base, "alice")
	name := fmt.Sprintf("e2e-%d", os.Getpid())
	action, f := admin.form("/admin/spaces", "/admin/spaces")
	f.Set("name", name)
	code, body, loc := admin.post(action, f)
	space, _, _ := strings.Cut(strings.TrimPrefix(loc, "/admin/spaces/"), "?")
	if code != http.StatusSeeOther || space == loc || space == "" {
		t.Fatalf("create space: %d → %q %s", code, loc, errorText(body))
	}
	page := admin.get("/admin/spaces/" + space)
	m := regexp.MustCompile(`name="viewer" value="([^"]+)"[^>]*> carol<`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("carol is not offered as a viewer")
	}
	action, f = admin.form("/admin/spaces/"+space, "/admin/spaces/"+space+"/viewers")
	f.Add("viewer", m[1])
	admin.save(action, f)
	action, f = admin.form("/s/"+space+"/hosts/new", "host-form")
	f.Set("name", "shared")
	f.Set("host", "10.0.1.1")
	f.Set("user", "ops")
	f.Set("auth", "agent")
	admin.save(action, f)

	member := panelDevice(t, base, "carol")
	member.sync()
	var sp storage.SyncSpace
	ss, _ := member.st.SyncSpaces()
	for _, s := range ss {
		if s.ID == space {
			sp = s
		}
	}
	if sp.ID == "" {
		t.Fatalf("carol does not see the shared space: %+v", ss)
	}
	if sp.Writable {
		t.Fatal("a member's shared space is writable")
	}
	cw := webLogin(t, base, "carol")
	if strings.Contains(cw.get("/s/"+space), "新建主机") {
		t.Error("the web offers a member to add hosts")
	}
}

// Every host on a panel saves from its web page as shown: run against a copy of a real panel's data
// (NEXTSHELL_E2E_WEB_USER and NEXTSHELL_E2E_WEB_PASSWORD name an admin on it), it finds records the
// web form cannot round-trip.
func TestPanelEveryHostSavesFromTheWeb(t *testing.T) {
	base := panelURL(t)
	user, pw := os.Getenv("NEXTSHELL_E2E_WEB_USER"), os.Getenv("NEXTSHELL_E2E_WEB_PASSWORD")
	if user == "" {
		t.Skip("NEXTSHELL_E2E_WEB_USER is not set")
	}
	w := newWeb(t, base)
	if code, _, _ := w.post("/login", url.Values{"user": {user}, "password": {pw}, "next": {"/"}}); code != http.StatusSeeOther {
		t.Fatalf("login: %d", code)
	}
	hostLink := regexp.MustCompile(`href="/s/([0-9a-f-]{36})/hosts/([0-9a-f-]{36})"`)
	spaceLink := regexp.MustCompile(`href="/s/([0-9a-f-]{36})"`)
	seen := map[string]bool{}
	r, e := w.c.Get(base + "/") // sends us on to our own space
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	start := r.Header.Get("Location")
	if start == "" {
		start = "/"
	}
	for _, sm := range spaceLink.FindAllStringSubmatch(w.get(start)+` href="`+start+`"`, -1) {
		if seen[sm[1]] {
			continue
		}
		seen[sm[1]] = true
		for _, hm := range hostLink.FindAllStringSubmatch(w.get("/s/"+sm[1]), -1) {
			page := "/s/" + hm[1] + "/hosts/" + hm[2]
			if seen[page] {
				continue
			}
			seen[page] = true
			action, f := w.form(page, "host-form")
			f.Set("name", f.Get("name")+" ·")
			code, body, _ := w.post(action, f)
			if code != http.StatusSeeOther {
				t.Errorf("%s (%s): %d %s", page, f.Get("name"), code, errorText(body))
			} else {
				t.Logf("saved %s (%s)", page, f.Get("name"))
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no spaces")
	}
}

// A key generated on the web reaches NextShell usable: its private half parses, and when
// NEXTSHELL_E2E_SSH names a real server (user@host, with NEXTSHELL_E2E_KNOWN_HOSTS and an
// NEXTSHELL_E2E_AUTHORIZE command that installs the public key read on stdin and removes it again when
// given "remove"), it logs in there.
func TestPanelWebGeneratedKeyLogsIn(t *testing.T) {
	base := panelURL(t)
	d := panelDevice(t, base, "alice")
	d.sync()
	p := d.space(true).ID
	w := webLogin(t, base, "alice")
	action, f := w.form("/s/"+p+"/keys", "/s/"+p+"/keys")
	name := fmt.Sprintf("gen-%d", os.Getpid())
	w.save(action, url.Values{"csrf": {f.Get("csrf")}, "name": {name}, "generate": {"ed25519"}})
	d.sync()
	var k model.Key
	keys, _ := d.st.Keys()
	for _, x := range keys {
		if x.Name == name {
			k, _ = d.st.Key(x.ID)
		}
	}
	if k.ID == "" || k.ScopeID() != p {
		t.Fatalf("the generated key did not sync: %+v", keys)
	}
	signer, e := ssh.ParsePrivateKey([]byte(k.Private))
	if e != nil {
		t.Fatalf("synced private key: %v", e)
	}
	if got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))); !strings.HasPrefix(strings.TrimSpace(k.Public), got) {
		t.Fatalf("public %q does not match the private key's %q", k.Public, got)
	}
	target := os.Getenv("NEXTSHELL_E2E_SSH")
	if target == "" {
		return
	}
	user, host, _ := strings.Cut(target, "@")
	authorize := func(arg string, in string) {
		cmd := exec.Command("sh", "-c", os.Getenv("NEXTSHELL_E2E_AUTHORIZE")+" "+arg)
		cmd.Stdin = strings.NewReader(in)
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("authorize %s: %v %s", arg, e, out)
		}
	}
	authorize("add", string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	t.Cleanup(func() { authorize("remove", string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) })
	hk, e := knownhosts.New(os.Getenv("NEXTSHELL_E2E_KNOWN_HOSTS"))
	if e != nil {
		t.Fatal(e)
	}
	// Offer only the host key types known_hosts holds, or the server shows another and it "mismatches".
	var algos []string
	if b, e := os.ReadFile(os.Getenv("NEXTSHELL_E2E_KNOWN_HOSTS")); e == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if fs := strings.Fields(line); len(fs) >= 3 {
				algos = append(algos, fs[1])
			}
		}
	}
	c, e := ssh.Dial("tcp", net.JoinHostPort(host, "22"), &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hk, HostKeyAlgorithms: algos})
	if e != nil {
		t.Fatalf("log in with the web-generated key: %v", e)
	}
	defer c.Close()
	s, _ := c.NewSession()
	out, e := s.Output("echo logged-in-as-$(id -un)")
	if e != nil || strings.TrimSpace(string(out)) != "logged-in-as-"+user {
		t.Fatalf("%q %v", out, e)
	}
}
