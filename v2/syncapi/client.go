package syncapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Options tune a Client. Pin is the hex SHA-256 of the server certificate (DER) to accept instead of the
// system's trust; Roots replaces the system's roots (tests). Transport, when set, is used as is.
type Options struct {
	Pin       string
	Roots     *x509.CertPool
	Transport http.RoundTripper
	Timeout   time.Duration
	// UserAgent names the client to the server; empty means DefaultUserAgent. NextShell 1.x found
	// firewalls dropping requests that named no client.
	UserAgent string
}

const DefaultUserAgent = "NextShell/2 (sync-api/1)"

// Client speaks Sync API v1 to one server. Token is the device token; empty until Login.
type Client struct {
	base  *url.URL
	http  *http.Client
	agent string
	Token string
}

// ParseBase checks a server address and returns its API base URL: https, or http to a literal loopback
// IP only; no user info, query or fragment. A bare host gets https://.
func ParseBase(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("请输入服务器地址")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" {
		return nil, errors.New("服务器地址无效")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("服务器地址不能带账号、查询或片段")
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return nil, errors.New("只有本机回环地址可以用 http://，其他服务器必须用 https://")
		}
	default:
		return nil, errors.New("服务器地址须以 https:// 开头")
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + Prefix
	return u, nil
}

// New makes a client for the server at raw (see ParseBase).
func New(raw, token string, o Options) (*Client, error) {
	u, e := ParseBase(raw)
	if e != nil {
		return nil, e
	}
	pin := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(o.Pin), ":", ""))
	if pin != "" {
		if b, e := hex.DecodeString(pin); e != nil || len(b) != sha256.Size {
			return nil, errors.New("证书指纹须为 64 位十六进制 SHA-256")
		}
	}
	rt := o.Transport
	if rt == nil {
		t := &http.Transport{
			Proxy:               nil, // a sync server is reached directly, like the hosts
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: o.Roots},
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     90 * time.Second,
		}
		if pin != "" {
			t.TLSClientConfig.InsecureSkipVerify = true // the pin below is the check
			t.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("服务器没有提供证书")
				}
				sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
				if hex.EncodeToString(sum[:]) != pin {
					return fmt.Errorf("服务器证书指纹不符：%s", hex.EncodeToString(sum[:]))
				}
				return nil
			}
		}
		rt = t
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	agent := o.UserAgent
	if agent == "" {
		agent = DefaultUserAgent
	}
	return &Client{base: u, Token: token, agent: agent, http: &http.Client{
		Transport: rt,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // a redirect could carry the token elsewhere
		},
	}}, nil
}

// Base is the API base URL.
func (c *Client) Base() string { return c.base.String() }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, e := json.Marshal(in)
		if e != nil {
			return e
		}
		if len(b) > MaxBody {
			return &Error{Status: http.StatusRequestEntityTooLarge, Code: ErrTooLarge}
		}
		body = bytes.NewReader(b)
	}
	u := *c.base
	if i := strings.IndexByte(path, '?'); i >= 0 {
		u.RawQuery = path[i+1:]
		path = path[:i]
	}
	// Callers escape IDs into path (url.PathEscape). u.Path holds the unescaped form, which String
	// would escape again ("%25…"); RawPath keeps the escaping as the caller wrote it.
	if p, e := url.PathUnescape(path); e == nil {
		u.RawPath = u.EscapedPath() + path
		u.Path += p
	} else {
		u.Path += path
	}
	req, e := http.NewRequestWithContext(ctx, method, u.String(), body)
	if e != nil {
		return e
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.agent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if e != nil {
		return e
	}
	if len(raw) > MaxBody {
		return errors.New("sync: response too large")
	}
	if resp.StatusCode >= 300 {
		se := &Error{Status: resp.StatusCode}
		if json.Unmarshal(raw, se) != nil || se.Code == "" {
			se.Code = http.StatusText(resp.StatusCode)
		}
		if se.RetryAfter == 0 {
			se.RetryAfter, _ = strconv.Atoi(resp.Header.Get("Retry-After"))
		}
		return se
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if e := json.Unmarshal(raw, out); e != nil {
		return fmt.Errorf("sync: bad response: %w", e)
	}
	return nil
}

// Info needs no token; it fails when the server speaks another major version.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	if e := c.do(ctx, http.MethodGet, "/info", nil, &i); e != nil {
		return i, e
	}
	if i.API != API {
		return i, fmt.Errorf("服务器的同步协议版本为 %d，本客户端支持 %d", i.API, API)
	}
	return i, nil
}

// Login exchanges a user's password for a device token, which it keeps.
func (c *Client) Login(ctx context.Context, l DeviceLogin) (DeviceToken, error) {
	return c.signIn(ctx, "/auth/device", l)
}

// LoginTicket exchanges a browser sign-in's ticket for a device token, which it keeps.
func (c *Client) LoginTicket(ctx context.Context, l TicketLogin) (DeviceToken, error) {
	return c.signIn(ctx, "/auth/ticket", l)
}

func (c *Client) signIn(ctx context.Context, path string, in any) (DeviceToken, error) {
	var t DeviceToken
	saved := c.Token
	c.Token = ""
	e := c.do(ctx, http.MethodPost, path, in, &t)
	if e != nil {
		c.Token = saved
		return t, e
	}
	c.Token = t.Token
	return t, nil
}

func (c *Client) Me(ctx context.Context) (Me, error) {
	var m Me
	return m, c.do(ctx, http.MethodGet, "/me", nil, &m)
}

func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var d Devices
	return d.Devices, c.do(ctx, http.MethodGet, "/devices", nil, &d)
}

func (c *Client) RevokeDevice(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/devices/"+url.PathEscape(id), nil, nil)
}

func (c *Client) Spaces(ctx context.Context) ([]Space, error) {
	var s Spaces
	return s.Spaces, c.do(ctx, http.MethodGet, "/spaces", nil, &s)
}

func (c *Client) CreateSpace(ctx context.Context, name string) (Space, error) {
	var s Space
	return s, c.do(ctx, http.MethodPost, "/spaces", NewSpace{Name: name}, &s)
}

func (c *Client) RenameSpace(ctx context.Context, id, name string) error {
	return c.do(ctx, http.MethodPatch, "/spaces/"+url.PathEscape(id), NewSpace{Name: name}, nil)
}

func (c *Client) DeleteSpace(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/spaces/"+url.PathEscape(id), nil, nil)
}

func (c *Client) Viewers(ctx context.Context, space string) ([]Account, error) {
	var v Viewers
	return v.Viewers, c.do(ctx, http.MethodGet, "/spaces/"+url.PathEscape(space)+"/viewers", nil, &v)
}

func (c *Client) SetViewers(ctx context.Context, space string, accounts []string) error {
	if accounts == nil {
		accounts = []string{}
	}
	return c.do(ctx, http.MethodPut, "/spaces/"+url.PathEscape(space)+"/viewers", SetViewers{Accounts: accounts}, nil)
}

// Changes reads one page of a space's changes after cursor ("" for everything).
func (c *Client) Changes(ctx context.Context, space, after string, limit int) (Changes, error) {
	q := url.Values{}
	if after != "" {
		q.Set("after", after)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	p := "/spaces/" + url.PathEscape(space) + "/changes"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	var ch Changes
	return ch, c.do(ctx, http.MethodGet, p, nil, &ch)
}

// Push writes changes; each is judged on its own (§5.3).
func (c *Client) Push(ctx context.Context, space string, changes []Change) (PushResult, error) {
	var r PushResult
	if len(changes) > MaxBatch {
		return r, &Error{Status: http.StatusRequestEntityTooLarge, Code: ErrTooLarge}
	}
	if e := c.do(ctx, http.MethodPost, "/spaces/"+url.PathEscape(space)+"/records", Push{Changes: changes}, &r); e != nil {
		return r, e
	}
	if len(r.Results) != len(changes) {
		return r, fmt.Errorf("sync: %d results for %d changes", len(r.Results), len(changes))
	}
	return r, nil
}
