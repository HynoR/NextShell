// Package keychain keeps a profile's device key in the operating system's keychain, apart from the
// profile's database, so a copy of the database alone (a backup, a synced folder) does not carry the
// key to its secrets.
//
// On macOS it drives /usr/bin/security: the item's access list then names that Apple-signed tool, so
// NextShell rebuilt or unsigned reads it without a prompt (NextShell 1.x prompted on every rebuild and
// a declined prompt lost data). The key goes to the tool on stdin, never in its arguments. Other
// processes of the same user can read the item too; that is outside the threat model: the key is only
// kept off the disk beside the data. Elsewhere Available is false and the key stays in the database.
package keychain

import "errors"

// ErrUnavailable means there is no keychain to use here.
var ErrUnavailable = errors.New("keychain unavailable")

// Keychain stores keys under one service name, one item per account (a profile's ID).
type Keychain struct{ Service string }

// Default is NextShell 2's.
var Default = Keychain{Service: "dev.nextshell.v2.device-key"}

// Load returns the key stored for account; found is false when there is no such item. Any other
// failure (a locked or unreachable keychain) is an error, never "not found": a caller that took it for
// "not found" would make a new key and lose every secret sealed with the old one.
func (k Keychain) Load(account string) (key []byte, found bool, err error) {
	return load(k.Service, account)
}

// Save stores key for account, replacing an item that is there.
func (k Keychain) Save(account string, key []byte) error { return save(k.Service, account, key) }

// Delete removes account's item; a missing one is no error.
func (k Keychain) Delete(account string) error { return remove(k.Service, account) }

// Available reports whether this system has a keychain NextShell can use.
func Available() bool { return available() }
