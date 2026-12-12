package keychain

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const tool = "/usr/bin/security"

// Exit statuses of the security tool.
const (
	notFound = 44 // errSecItemNotFound
)

// timeout bounds each run of the tool. A locked keychain asks for its password in a system dialog,
// so it leaves the user time to type it; a tool that never answers fails the call instead of keeping
// NextShell from starting.
var timeout = 60 * time.Second

func command(args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.WaitDelay = time.Second
	return cmd, cancel
}

// account and service names go into a command line of the tool's interactive mode: keep them to
// characters that need no quoting.
var plain = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func available() bool {
	_, e := os.Stat(tool)
	return e == nil
}

func check(service, account string) error {
	if !available() {
		return ErrUnavailable
	}
	if !plain.MatchString(service) || !plain.MatchString(account) {
		return errors.New("keychain: invalid service or account name")
	}
	return nil
}

func load(service, account string) ([]byte, bool, error) {
	if e := check(service, account); e != nil {
		return nil, false, e
	}
	var out, errOut bytes.Buffer
	cmd, cancel := command("find-generic-password", "-s", service, "-a", account, "-w")
	defer cancel()
	cmd.Stdout, cmd.Stderr = &out, &errOut
	e := cmd.Run()
	var exit *exec.ExitError
	if errors.As(e, &exit) && exit.ExitCode() == notFound {
		return nil, false, nil
	}
	if e != nil {
		return nil, false, fmt.Errorf("钥匙串读取失败：%s", strings.TrimSpace(errOut.String()+" "+e.Error()))
	}
	key, e := hex.DecodeString(strings.TrimSpace(out.String()))
	if e != nil {
		return nil, false, errors.New("钥匙串里的设备密钥已损坏")
	}
	return key, true, nil
}

func save(service, account string, key []byte) error {
	if e := check(service, account); e != nil {
		return e
	}
	// Interactive mode reads the command from stdin, so the key is not in any process's arguments.
	line := fmt.Sprintf("add-generic-password -U -s %s -a %s -l NextShell -D %s -w %s\n",
		service, account, "device-key", hex.EncodeToString(key))
	var out bytes.Buffer
	cmd, cancel := command("-i")
	defer cancel()
	cmd.Stdin = strings.NewReader(line)
	cmd.Stdout, cmd.Stderr = &out, &out
	if e := cmd.Run(); e != nil {
		return fmt.Errorf("钥匙串写入失败：%s", strings.TrimSpace(out.String()+" "+e.Error()))
	}
	return nil
}

func remove(service, account string) error {
	if e := check(service, account); e != nil {
		return e
	}
	var out bytes.Buffer
	cmd, cancel := command("delete-generic-password", "-s", service, "-a", account)
	defer cancel()
	cmd.Stdout, cmd.Stderr = &out, &out
	e := cmd.Run()
	var exit *exec.ExitError
	if errors.As(e, &exit) && exit.ExitCode() == notFound {
		return nil
	}
	if e != nil {
		return fmt.Errorf("钥匙串删除失败：%s", strings.TrimSpace(out.String()))
	}
	return nil
}
