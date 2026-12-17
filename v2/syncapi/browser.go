package syncapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strconv"
	"strings"
)

// BrowserLogin is one sign-in through the system browser (SYNC-PROTOCOL.md §3.1). URL opens the
// panel's page; the page answers on http://127.0.0.1:<port>/callback with State and a ticket, which
// LoginTicket trades together with Verifier. Verifier never goes through the browser.
type BrowserLogin struct {
	URL, State, Verifier string
}

// Challenge is what a browser sign-in shows of its verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// NewBrowserLogin starts a sign-in on c's server for a client listening on port of 127.0.0.1.
func (c *Client) NewBrowserLogin(port int, device string) BrowserLogin {
	b := BrowserLogin{State: randomText(), Verifier: randomText()}
	u := *c.base
	u.Path, u.RawPath = strings.TrimSuffix(u.Path, Prefix)+"/connect", ""
	u.RawQuery = url.Values{
		"challenge": {Challenge(b.Verifier)}, "state": {b.State}, "port": {strconv.Itoa(port)}, "device": {device},
	}.Encode()
	b.URL = u.String()
	return b
}

func randomText() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
