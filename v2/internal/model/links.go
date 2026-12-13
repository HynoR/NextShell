package model

import (
	"fmt"
	"net/url"
	"strings"
)

// Only public web URL schemes; no command/file/custom application handlers.
func ValidateTerminalURL(raw string) error {
	if len(raw) > 16384 || strings.ContainsAny(raw, "\x00\r\n") {
		return fmt.Errorf("终端链接无效")
	}
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return fmt.Errorf("只打开不含登录信息的 http/https 链接，不打开远程文件或自定义协议")
	}
	return nil
}

// A server-supplied directory entry must never turn an automatic download into path traversal.
func ValidateDownloadName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00\r\n") {
		return fmt.Errorf("此远程文件名不能用作本地文件名，请先在主机上重命名")
	}
	return nil
}
