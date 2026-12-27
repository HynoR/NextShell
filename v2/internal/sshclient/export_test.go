package sshclient

import "time"

// SetSFTPIdle changes how long the shared SFTP channel stays open unused; before its first use.
func (s *Session) SetSFTPIdle(d time.Duration) { s.shared.idle = d }
