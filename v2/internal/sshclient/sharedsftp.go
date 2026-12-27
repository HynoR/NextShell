package sshclient

import (
	"cmp"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

// sftpIdle is how long the shared channel stays open unused: long enough to browse with, and then the
// slot is free again for servers with a low MaxSessions.
const sftpIdle = 30 * time.Second

// sharedSFTP is the one SFTP channel that a session's short reads share. It opens on first use.
type sharedSFTP struct {
	mu   sync.Mutex // never held over network calls
	now  *sftpChannel
	idle time.Duration // sftpIdle when zero
}

// sftpChannel lives until its ctx is cancelled, whose cause is why. That ctx is its own and not that of the
// operation that opened it, as others may be using the channel when that operation ends.
type sftpChannel struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	ready  chan struct{} // closed once client is set; never when the channel could not be opened
	client *sftp.Client
	users  int         // guarded by sharedSFTP.mu
	timer  *time.Timer // closes the channel when idle; guarded by sharedSFTP.mu
}

// ReadSFTP runs fn on the SFTP channel the session's reads share. It returns when ctx ends: that closes the
// channel, since the calls of pkg/sftp take no context, and the next read opens another. fn runs once more
// when a channel that was already in use turns out to be lost, so it must be safe to repeat.
func (s *Session) ReadSFTP(ctx context.Context, fn func(*sftp.Client) error) error {
	for retried := false; ; retried = true {
		if e := ctx.Err(); e != nil {
			return e
		}
		ch, reused := s.joinSFTP()
		stop := context.AfterFunc(ctx, func() { s.shared.drop(ch, ctx.Err()) })
		lost, e := ch.run(fn)
		stop()
		if lost {
			s.shared.drop(ch, sftp.ErrSSHFxConnectionLost)
		}
		s.shared.leave(ch)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !lost || !reused || retried {
			return e
		}
	}
}

// openError is the cause of a channel that never opened: another try would fail the same way.
type openError struct{ error }

// run waits for the channel and calls fn. lost says that the channel ended under it.
func (ch *sftpChannel) run(fn func(*sftp.Client) error) (lost bool, e error) {
	select {
	case <-ch.ready:
	case <-ch.ctx.Done():
		e = context.Cause(ch.ctx)
		if refused, ok := e.(openError); ok {
			return false, refused.error
		}
		return true, e
	}
	e = fn(ch.client)
	if ch.ctx.Err() != nil || errors.Is(e, sftp.ErrSSHFxConnectionLost) || errors.Is(e, io.EOF) {
		// pkg/sftp can take a closed channel for the end of a folder or file, so no error proves nothing here.
		return true, cmp.Or(e, error(sftp.ErrSSHFxConnectionLost))
	}
	return false, e
}

// joinSFTP makes the caller a user of the shared channel, and starts to open one if there is none.
func (s *Session) joinSFTP() (ch *sftpChannel, reused bool) {
	h := &s.shared
	h.mu.Lock()
	defer h.mu.Unlock()
	if ch = h.now; ch != nil {
		ch.users++
		if ch.timer != nil {
			ch.timer.Stop()
		}
		return ch, true
	}
	ch = &sftpChannel{ready: make(chan struct{}), users: 1}
	ch.ctx, ch.cancel = context.WithCancelCause(context.Background())
	h.now = ch
	go s.serveSFTP(ch)
	return ch, false
}

// serveSFTP opens ch and forgets it once it has ended, whoever closed it.
func (s *Session) serveSFTP(ch *sftpChannel) {
	c, _, e := s.openSFTP(ch.ctx, func(out io.Reader) io.Reader {
		// A read of the SSH channel ends only when the server answers the close, which a stalled one does not.
		r, w := io.Pipe()
		context.AfterFunc(ch.ctx, func() { r.Close() })
		go func() { _, e := io.Copy(w, out); w.CloseWithError(e) }()
		return r
	})
	if e != nil {
		s.shared.drop(ch, openError{e})
		return
	}
	ch.client = c
	close(ch.ready)
	c.Wait()
	s.shared.drop(ch, sftp.ErrSSHFxConnectionLost)
}

// leave ends one use of ch; the last one starts its idle time.
func (h *sharedSFTP) leave(ch *sftpChannel) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ch.users--; ch.users > 0 || h.now != ch {
		return
	}
	ch.timer = time.AfterFunc(cmp.Or(h.idle, sftpIdle), func() { h.closeUnused() })
}

// closeUnused closes the channel unless a read is using it, and reports whether it did. A channel that is
// still opening has its reader as a user.
func (h *sharedSFTP) closeUnused() bool {
	h.mu.Lock()
	ch := h.now
	if ch == nil || ch.users > 0 {
		h.mu.Unlock()
		return false
	}
	h.now = nil
	ch.timer.Stop()
	h.mu.Unlock()
	ch.cancel(sftp.ErrSSHFxConnectionLost)
	return true
}

// drop closes ch, so that its users are unblocked and the next read opens another.
func (h *sharedSFTP) drop(ch *sftpChannel, why error) {
	h.mu.Lock()
	if h.now == ch {
		h.now = nil
	}
	if ch.timer != nil {
		ch.timer.Stop()
	}
	h.mu.Unlock()
	ch.cancel(why)
}

// close closes the channel along with its session.
func (h *sharedSFTP) close() {
	h.mu.Lock()
	ch := h.now
	h.mu.Unlock()
	if ch != nil {
		h.drop(ch, sftp.ErrSSHFxConnectionLost)
	}
}
