package exchange

import (
	"errors"
	"strings"

	"nextshell.dev/v2/finalshell"
)

// DecryptFinalShell decrypts a password FinalShell saved.
func DecryptFinalShell(encoded string) (string, error) { return finalshell.Decrypt(encoded) }

// DecodeFinalShell reads one FinalShell connection file into entries under group.
func DecodeFinalShell(raw []byte, group string) ([]Entry, error) {
	conns, e := finalshell.Parse(raw)
	if errors.Is(e, finalshell.ErrNotConnection) {
		return nil, errors.New("invalid FinalShell connection")
	}
	if e != nil {
		return nil, e
	}
	return FromFinalShell(conns, group), nil
}

// FromFinalShell makes entries of FinalShell connections, each under group and then its own folders.
func FromFinalShell(conns []finalshell.Conn, group string) []Entry {
	if group == "" {
		group = "/import/finalshell"
	}
	var out []Entry
	for _, c := range conns {
		g := group
		if len(c.Group) > 0 {
			g = strings.TrimRight(group, "/") + "/" + strings.Join(c.Group, "/")
		}
		e := Entry{Name: c.Name, Host: c.Host, Port: c.Port, Username: c.User, AuthType: "password", GroupPath: g, Encoding: c.Encoding, Tags: []string{}, Backspace: "ascii-backspace", Delete: "vt220-delete"}
		if c.DeleteKey {
			e.Backspace = "ascii-delete"
		}
		if c.KeyID != "" {
			e.AuthType = "privateKey"
			e.NeedsKeyRebind = true
		}
		if c.HasPassword() {
			pass := c.Password
			e.Password = &pass
		} else {
			e.PasswordUnavailable = true
		}
		out = append(out, e)
	}
	return out
}
