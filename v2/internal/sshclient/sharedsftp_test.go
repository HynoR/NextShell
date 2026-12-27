package sshclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"nextshell.dev/v2/internal/sshclient"
	"nextshell.dev/v2/internal/testutil"
)

func list(c *sftp.Client) error { _, e := c.ReadDir("."); return e }

func read(t *testing.T, s *sshclient.Session, fn func(*sftp.Client) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if e := s.ReadSFTP(ctx, fn); e != nil {
		t.Fatal(e)
	}
}
func opened(t *testing.T, server *testutil.Server, want int64) {
	t.Helper()
	if n := server.SFTP.Load(); n != want {
		t.Fatalf("%d SFTP channels were opened, want %d", n, want)
	}
}
func awaitNoSFTP(t *testing.T, server *testutil.Server) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); server.OpenSFTP() > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the shared channel was left open")
		}
	}
}

func TestReadsShareOneSFTPChannel(t *testing.T) {
	s, server := session(t)
	var wg sync.WaitGroup
	for range 8 { // the first users come at once
		wg.Go(func() {
			if e := s.ReadSFTP(context.Background(), list); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	e := s.ReadSFTP(context.Background(), func(c *sftp.Client) error { _, e := c.ReadDir("missing"); return e })
	if !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	read(t, s, list)
	opened(t, server, 1)
}

func TestReadReplacesASFTPChannelTheServerClosed(t *testing.T) {
	s, server := session(t)
	read(t, s, list)
	calls := 0
	read(t, s, func(c *sftp.Client) error {
		if calls++; calls == 1 {
			server.CloseSFTP()
			c.Wait()
		}
		return list(c)
	})
	if calls != 2 {
		t.Fatalf("%d calls", calls)
	}
	opened(t, server, 2)
}

// freezer passes a connection on until it is locked, like a network that stalls.
type freezer struct {
	sync.Mutex
	w io.Writer
}

func (f *freezer) Write(p []byte) (int, error) {
	f.Lock()
	defer f.Unlock()
	return f.w.Write(p)
}

func TestReadEndsWithItsContextOnAStalledServer(t *testing.T) {
	server, e := testutil.New(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.Close)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	stall := &freezer{}
	go func() {
		near, e := l.Accept()
		if e != nil {
			return
		}
		defer near.Close()
		far, e := net.Dial("tcp", server.Address)
		if e != nil {
			return
		}
		defer far.Close()
		stall.w = near
		go io.Copy(far, near)
		io.Copy(stall, far)
	}()
	o := server.Options()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	o.Connection.Port, _ = strconv.Atoi(port)
	s, e := sshclient.Dial(context.Background(), o)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()

	// Once while the channel opens, and once while a call waits for its answer.
	for _, warm := range []bool{false, true} {
		if warm {
			read(t, s, list)
		}
		stall.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- s.ReadSFTP(ctx, list) }()
		select {
		case e = <-done:
		case <-time.After(10 * time.Second):
			e = errors.New("the read did not end with its context")
		}
		cancel()
		stall.Unlock()
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("warm %v: %v", warm, e)
		}
		read(t, s, list)
	}
}

func TestReadSurvivesAnotherOnesContext(t *testing.T) {
	s, server := session(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, calls := make(chan error, 1), 0
	using := make(chan struct{})
	go func() {
		first <- s.ReadSFTP(ctx, func(c *sftp.Client) error { close(using); return c.Wait() })
	}()
	<-using
	read(t, s, func(c *sftp.Client) error {
		if calls++; calls == 1 {
			cancel() // the one that opened the channel gives up
			c.Wait()
		}
		return list(c)
	})
	if e := <-first; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	opened(t, server, 2)
}

func TestSharedSFTPChannelClosesWhenIdle(t *testing.T) {
	s, server := session(t)
	s.SetSFTPIdle(time.Millisecond)
	read(t, s, func(c *sftp.Client) error {
		read(t, s, list)
		time.Sleep(20 * time.Millisecond) // well past the idle time, but in use
		return list(c)
	})
	opened(t, server, 1)
	awaitNoSFTP(t, server)
	read(t, s, list)
	opened(t, server, 2)
}

func TestSharedSFTPChannelClosesWithItsSession(t *testing.T) {
	s, server := session(t)
	done := make(chan error, 1)
	using := make(chan struct{})
	go func() {
		done <- s.ReadSFTP(context.Background(), func(c *sftp.Client) error { close(using); return c.Wait() })
	}()
	<-using
	s.Close()
	if e := <-done; e == nil {
		t.Fatal("the read outlived its session")
	}
	awaitNoSFTP(t, server)
	if e := s.ReadSFTP(context.Background(), list); e == nil {
		t.Fatal("a closed session was read")
	}
	opened(t, server, 1)
}

func TestSharedSFTPChannelGivesWayWhenTheServerIsFull(t *testing.T) {
	s, server := session(t)
	server.SetMaxSessions(2) // the shell and one more
	refused := func(e error) bool { var no *ssh.OpenChannelError; return errors.As(e, &no) }

	read(t, s, func(c *sftp.Client) error {
		if _, _, e := s.OpenSFTPContext(context.Background()); !refused(e) {
			t.Errorf("a second channel beside one in use: %v", e)
		}
		return list(c)
	})
	opened(t, server, 1)

	_, cleanup, e := s.OpenSFTPContext(context.Background())
	if e != nil {
		t.Fatalf("the idle channel kept its slot: %v", e)
	}
	opened(t, server, 2)
	if e := s.ReadSFTP(context.Background(), list); !refused(e) { // nothing to drop, itself included
		t.Fatal(e)
	}
	cleanup()
}
