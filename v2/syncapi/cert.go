package syncapi

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// Certificate is what a server showed when asked: its certificate's SHA-256 (AB:CD:…, the form a pin
// takes) and whether the system already trusts it for that address, in which case no pin is needed.
type Certificate struct {
	Fingerprint string
	Trusted     bool
}

// ReadCertificate connects to the server at raw only to read its certificate. Nothing is sent: what it
// returns is what the server claims, to be compared with what its operator sees (nextshell-panel
// prints it at start) before it is pinned.
func ReadCertificate(ctx context.Context, raw string) (Certificate, error) {
	u, e := ParseBase(raw)
	if e != nil {
		return Certificate{}, e
	}
	if u.Scheme != "https" {
		return Certificate{}, errors.New("只有 https:// 地址才有证书")
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname(), InsecureSkipVerify: true}} // read, not trusted
	c, e := d.DialContext(ctx, "tcp", addr)
	if e != nil {
		return Certificate{}, fmt.Errorf("连不上 %s：%w", addr, e)
	}
	cs := c.(*tls.Conn).ConnectionState()
	c.Close()
	if len(cs.PeerCertificates) == 0 {
		return Certificate{}, errors.New("服务器没有提供证书")
	}
	leaf, rest := cs.PeerCertificates[0], x509.NewCertPool()
	for _, ic := range cs.PeerCertificates[1:] {
		rest.AddCert(ic)
	}
	_, ve := leaf.Verify(x509.VerifyOptions{DNSName: u.Hostname(), Intermediates: rest})
	return Certificate{Fingerprint: FormatFingerprint(leaf.Raw), Trusted: ve == nil}, nil
}

// FormatFingerprint is the SHA-256 of der as AB:CD:… (what New's Pin also accepts).
func FormatFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for k, b := range sum {
		parts[k] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}
