// Package syncapi is the wire contract of NextShell Sync API v1 (docs/v2/SYNC-PROTOCOL.md):
// the types both the NextShell client and the cloud SSH panel speak, and the client side of it.
package syncapi

import (
	"encoding/json"
	"fmt"
)

// API is the protocol's major version; Prefix is where it lives under a server's base URL.
const (
	API    = 1
	Prefix = "/api/sync/v1"
)

// Roles. Admins read and write shared spaces; members see and connect.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// Record kinds. Secrets travel only with SecretKinds.
var (
	Kinds       = []string{"folder", "connection", "key", "proxy", "credential", "command"}
	SecretKinds = []string{"connection", "key", "proxy", "credential"}
)

// Limits shared by both sides.
const (
	MaxBody       = 8 << 20 // a request body
	MaxBatch      = 500     // changes in one push
	MaxPage       = 500     // records in one page of changes
	DefaultPage   = 500
	TombstoneDays = 90
)

// Error codes (§7).
const (
	ErrBadRequest     = "bad_request"
	ErrBadCredentials = "bad_credentials"
	ErrOTPRequired    = "otp_required"
	ErrTokenRevoked   = "token_revoked"
	ErrTokenInvalid   = "token_invalid"
	ErrNotMember      = "not_member"
	ErrReadOnly       = "read_only"
	ErrAdminOnly      = "admin_only"
	ErrSpaceNotFound  = "space_not_found"
	ErrNotFound       = "not_found"
	ErrCursorExpired  = "cursor_expired"
	ErrTooLarge       = "too_large"
	ErrBadReference   = "bad_reference"
	ErrInvalidRecord  = "invalid_record"
	ErrRateLimited    = "rate_limited"
)

// Push result statuses.
const (
	StatusOK       = "ok"
	StatusConflict = "conflict"
	StatusRejected = "rejected"
)

type Info struct {
	API    int      `json:"api"`
	Server string   `json:"server"`
	Login  []string `json:"login"`
}

type DeviceLogin struct {
	User       string `json:"user"`
	Password   string `json:"password"`
	DeviceName string `json:"deviceName"`
	OTP        string `json:"otp,omitempty"`
}

type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type DeviceToken struct {
	Token    string  `json:"token"`
	DeviceID string  `json:"deviceId"`
	Account  Account `json:"account"`
}

type Me struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type Device struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt,omitempty"`
	Current    bool   `json:"current"`
}

type Devices struct {
	Devices []Device `json:"devices"`
}

type Space struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Personal bool   `json:"personal"`
	Writable bool   `json:"writable"`
	Cursor   string `json:"cursor"`
}

type Spaces struct {
	Spaces []Space `json:"spaces"`
}

type NewSpace struct {
	Name string `json:"name"`
}

type Viewers struct {
	Viewers []Account `json:"viewers"`
}

type SetViewers struct {
	Accounts []string `json:"accounts"`
}

// Record is one record as the server has it (§5.1). A tombstone has Deleted and neither Data nor Secret.
type Record struct {
	Kind      string          `json:"kind"`
	ID        string          `json:"id"`
	Revision  int64           `json:"revision"`
	UpdatedAt string          `json:"updatedAt"`
	UpdatedBy Account         `json:"updatedBy"`
	Deleted   bool            `json:"deleted"`
	Data      json.RawMessage `json:"data,omitempty"`
	Secret    *string         `json:"secret,omitempty"`
}

type Changes struct {
	Records []Record `json:"records"`
	Cursor  string   `json:"cursor"`
	More    bool     `json:"more"`
}

// Change is one write a client asks for: BaseRevision is the revision it last saw, 0 for a new record.
type Change struct {
	Kind         string          `json:"kind"`
	ID           string          `json:"id"`
	BaseRevision int64           `json:"baseRevision"`
	Deleted      bool            `json:"deleted"`
	Data         json.RawMessage `json:"data,omitempty"`
	Secret       *string         `json:"secret,omitempty"`
}

type Push struct {
	Changes []Change `json:"changes"`
}

// Result is the outcome of one change: Revision when ok, Current when it conflicted, Error when rejected.
type Result struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	Status   string  `json:"status"`
	Revision int64   `json:"revision,omitempty"`
	Current  *Record `json:"current,omitempty"`
	Error    string  `json:"error,omitempty"`
	Field    string  `json:"field,omitempty"`
}

type PushResult struct {
	Results []Result `json:"results"`
	Cursor  string   `json:"cursor"`
}

// Error is an error response's body, and the error the client returns for it.
type Error struct {
	Status     int    `json:"-"`
	Code       string `json:"error"`
	Field      string `json:"field,omitempty"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

func (e *Error) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("sync: %d %s (%s)", e.Status, e.Code, e.Field)
	}
	return fmt.Sprintf("sync: %d %s", e.Status, e.Code)
}

// IsCode reports whether err is a server error with code.
func IsCode(err error, code string) bool {
	e, ok := err.(*Error)
	return ok && e.Code == code
}

// ValidKind reports whether k is a record kind; HasSecret whether records of kind k may carry a secret.
func ValidKind(k string) bool { return contains(Kinds, k) }
func HasSecret(k string) bool { return contains(SecretKinds, k) }
func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// RefFields are the fields of a record's data that name other records, and the kind each names.
var RefFields = map[string]string{
	"folderId":     "folder",
	"parentId":     "folder",
	"keyId":        "key",
	"proxyId":      "proxy",
	"credentialId": "credential",
}
