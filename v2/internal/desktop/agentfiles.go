package desktop

import (
	"context"
	"path/filepath"

	"nextshell.dev/v2/internal/sftpfs"
)

// SFTP serves the agent's file tools over the session's own SSH connection.
func (b agentBackend) SFTP(ctx context.Context, session string, fn func(*sftpfs.Client) error) error {
	return b.p.withSFTP(ctx, session, fn)
}

// AgentDownloadDir is NextShell under the download directory chosen in settings.
func (b agentBackend) AgentDownloadDir() string {
	dir, e := LocalPath(b.p.Preferences().DownloadDir)
	if e != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "NextShell")
}
