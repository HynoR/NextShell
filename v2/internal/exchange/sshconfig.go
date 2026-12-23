package exchange

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Limits of an OpenSSH configuration with all it includes. The depth is OpenSSH's own.
const (
	sshConfigDepth = 16
	sshConfigFiles = 1000
	sshConfigBytes = 1 << 20
	sshConfigHosts = 5000
)

var errSSHConfigSize = errors.New("ssh config too large")

// sshBlock is what one Host line governs. Its options hold for an alias that every list of patterns
// matches: a file included under a Host line is under that line's patterns too.
type sshBlock struct {
	under [][]string
	opts  [][2]string // keyword in lower case, value
}

type sshConfig struct {
	home         string
	blocks       []*sshBlock
	open         []string // the files being read, outermost first
	files, bytes int
	aliases      []string // concrete names of Host lines, in order
	wildcards    []string
	matches      int
	notes        []string
	isAlias      map[string]bool
	isWildcard   map[string]bool
}

// DecodeSSHConfig reads the concrete hosts of an OpenSSH client configuration, as ssh would resolve
// them for user, and notes on what was left out. Relative Includes are of home's .ssh, as in OpenSSH.
// Private keys are never read: a host with an IdentityFile refers to it by its file name.
func DecodeSSHConfig(file, home, user string) ([]Entry, []string, error) {
	p := &sshConfig{home: home, isAlias: map[string]bool{}, isWildcard: map[string]bool{}}
	if e := p.read(file, nil); e != nil {
		return nil, nil, e
	}
	type host struct {
		Entry
		key string
	}
	var hosts []host
	var notes, proxied, noUser, same, keys []string
	seen := map[string]bool{}
	keyHosts := map[string][]string{} // host names by the path of their key
	for _, alias := range p.aliases {
		o := p.resolve(alias)
		h := host{Entry: Entry{Name: alias, Host: alias, Port: 22, Username: o["user"], AuthType: "password", Encoding: "utf-8", Tags: []string{}, Backspace: "ascii-backspace", Delete: "vt220-delete", Present: map[string]bool{}}}
		if v := o["hostname"]; v != "" {
			h.Host = strings.NewReplacer("%%", "%", "%h", alias).Replace(v)
		}
		if v := o["port"]; v != "" {
			n, e := strconv.Atoi(v)
			if e != nil || n < 1 || n > 65535 {
				notes = append(notes, fmt.Sprintf("「%s」的端口无效，已跳过", alias))
				continue
			}
			h.Port = n
		}
		if h.Username == "" {
			h.Username = user
			if strings.TrimSpace(user) != "" {
				noUser = append(noUser, alias)
			}
		}
		if strings.TrimSpace(h.Username) == "" || strings.TrimSpace(h.Host) == "" {
			notes = append(notes, fmt.Sprintf("「%s」没有用户名或地址，已跳过", alias))
			continue
		}
		if v := o["identityfile"]; v != "" && !strings.EqualFold(v, "none") {
			h.key = p.expand(strings.NewReplacer("%%", "%", "%h", h.Host, "%n", alias, "%r", h.Username, "%p", strconv.Itoa(h.Port), "%d", home).Replace(v))
			h.AuthType, h.Present["authType"] = "privateKey", true
		} else {
			h.PasswordUnavailable = true
		}
		proxy := o["proxy"]
		id := strings.Join([]string{h.Username, h.Host, strconv.Itoa(h.Port), h.key, proxy}, "\x00")
		if seen[id] {
			same = append(same, alias)
			continue
		}
		seen[id] = true
		if proxy != "" && !strings.EqualFold(proxy, "none") {
			proxied = append(proxied, alias)
		}
		if h.key != "" {
			if keyHosts[h.key] == nil {
				keys = append(keys, h.key)
			}
			keyHosts[h.key] = append(keyHosts[h.key], alias)
		}
		hosts = append(hosts, h)
	}
	named := map[string]int{}
	for _, k := range keys {
		named[keyFileName(k)]++
	}
	entries := make([]Entry, 0, len(hosts))
	for _, h := range hosts {
		// Two keys of one file name cannot be told apart by it: their hosts wait to be bound by hand.
		if name := keyFileName(h.key); h.key != "" && named[name] == 1 {
			h.KeyRef = &KeyRef{Name: name}
		}
		entries = append(entries, h.Entry)
	}
	if len(proxied) > 0 {
		notes = append(notes, "需经跳板机或代理命令连接，直接连接可能失败："+listed(proxied))
	}
	for _, k := range keys {
		notes = append(notes, fmt.Sprintf("密钥文件「%s」不会导入，使用它的主机：%s", keyFileName(k), listed(keyHosts[k])))
	}
	if len(noUser) > 0 {
		notes = append(notes, fmt.Sprintf("没有写用户名，使用本机用户名「%s」：%s", user, listed(noUser)))
	}
	if len(same) > 0 {
		notes = append(notes, "与前面的主机相同，已跳过："+listed(same))
	}
	if len(p.wildcards) > 0 {
		notes = append(notes, "通配符 Host 只用作默认值，不导入："+listed(p.wildcards))
	}
	if p.matches > 0 {
		notes = append(notes, fmt.Sprintf("不支持 Match，已跳过 %d 段", p.matches))
	}
	return entries, append(notes, p.notes...), nil
}

// read adds file's blocks, all of them under the patterns of the Host line that includes it.
func (p *sshConfig) read(file string, under [][]string) error {
	real, e := filepath.EvalSymlinks(file) // ssh follows links, which dotfile managers make
	if e != nil {
		return e
	}
	info, e := os.Stat(real)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("import source must be a regular file")
	}
	p.files++
	if p.files > sshConfigFiles || info.Size() > int64(sshConfigBytes-p.bytes) {
		return errSSHConfigSize
	}
	raw, e := os.ReadFile(real)
	if e != nil {
		return e
	}
	if p.bytes += len(raw); p.bytes > sshConfigBytes {
		return errSSHConfigSize
	}
	p.open = append(p.open, real)
	defer func() { p.open = p.open[:len(p.open)-1] }()
	block := p.block(under)
	skipping := false // in a Match block, up to the next Host line
	for i, line := range strings.Split(strings.TrimPrefix(string(raw), "\ufeff"), "\n") {
		key, args, ok := sshConfigLine(line)
		if key == "" {
			continue
		}
		switch key {
		case "host", "match", "include", "hostname", "user", "port", "identityfile", "proxyjump", "proxycommand":
		default:
			continue
		}
		if key == "match" {
			p.matches++
			skipping = true
			continue
		}
		if skipping && key != "host" {
			continue
		}
		if !ok || len(args) == 0 {
			p.note(fmt.Sprintf("「%s」第 %d 行无法识别，已跳过", filepath.Base(file), i+1))
			skipping = skipping || key == "host" // its options are of hosts unknown, not of the ones before
			continue
		}
		switch key {
		case "host":
			skipping = false
			block = p.block(append(slices.Clone(under), args))
			for _, a := range args {
				switch {
				case strings.HasPrefix(a, "!") || a == "":
				case strings.ContainsAny(a, "*?"):
					if !p.isWildcard[a] {
						p.isWildcard[a] = true
						p.wildcards = append(p.wildcards, a)
					}
				case !p.isAlias[a] && block.holds(a):
					p.isAlias[a] = true
					if p.aliases = append(p.aliases, a); len(p.aliases) > sshConfigHosts {
						return errSSHConfigSize
					}
				}
			}
		case "include":
			for _, a := range args {
				if e := p.include(a, block.under); e != nil {
					return e
				}
			}
			block = p.block(block.under) // what follows comes after what was included
		case "proxyjump", "proxycommand": // the first of either wins
			block.opts = append(block.opts, [2]string{"proxy", strings.Join(args, " ")})
		default:
			block.opts = append(block.opts, [2]string{key, args[0]})
		}
	}
	return nil
}

func (p *sshConfig) block(under [][]string) *sshBlock {
	b := &sshBlock{under: under}
	p.blocks = append(p.blocks, b)
	return b
}

func (p *sshConfig) note(s string) {
	if !slices.Contains(p.notes, s) {
		p.notes = append(p.notes, s)
	}
}

// include reads the files pattern names. One that cannot be read is noted, not fatal; a pattern that
// matches nothing is usual and passes in silence.
func (p *sshConfig) include(pattern string, under [][]string) error {
	full := p.expand(pattern)
	if !filepath.IsAbs(full) {
		full = filepath.Join(p.home, ".ssh", full)
	}
	files, e := filepath.Glob(full)
	if e != nil || len(files) == 0 && !strings.ContainsAny(pattern, "*?[") {
		p.note(fmt.Sprintf("找不到 Include 的文件「%s」", pattern))
		return nil
	}
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), ".") && !strings.HasPrefix(filepath.Base(full), ".") {
			continue // the shell's rule, which OpenSSH's glob follows
		}
		if real, e := filepath.EvalSymlinks(f); e == nil && slices.Contains(p.open, real) {
			p.note(fmt.Sprintf("「%s」循环 Include，已跳过", filepath.Base(f)))
			continue
		}
		if len(p.open) > sshConfigDepth {
			p.note(fmt.Sprintf("「%s」的 Include 层数过多，已跳过", filepath.Base(f)))
			continue
		}
		if e := p.read(f, under); errors.Is(e, errSSHConfigSize) {
			return e
		} else if e != nil {
			p.note(fmt.Sprintf("Include 的文件「%s」无法读取，已跳过", filepath.Base(f)))
		}
	}
	return nil
}

// expand replaces a leading "~/" with the home directory.
func (p *sshConfig) expand(name string) string {
	if rest, ok := strings.CutPrefix(name, "~/"); ok {
		return filepath.Join(p.home, rest)
	}
	return name
}

// resolve is alias's options: the first value of each wins.
func (p *sshConfig) resolve(alias string) map[string]string {
	out := map[string]string{}
	for _, b := range p.blocks {
		if len(b.opts) == 0 || !b.holds(alias) {
			continue
		}
		for _, o := range b.opts {
			if _, set := out[o[0]]; !set {
				out[o[0]] = o[1]
			}
		}
	}
	return out
}

func (b *sshBlock) holds(alias string) bool {
	for _, patterns := range b.under {
		matched := false
		for _, v := range patterns {
			v, not := strings.CutPrefix(v, "!")
			if hostPattern(v, alias) {
				if not {
					return false
				}
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// hostPattern reports whether s matches pattern, where * is any run of characters and ? any one.
func hostPattern(pattern, s string) bool {
	i, j, star, from := 0, 0, -1, 0
	for j < len(s) {
		switch {
		case i < len(pattern) && pattern[i] == '*':
			star, from = i, j
			i++
		case i < len(pattern) && (pattern[i] == '?' || pattern[i] == s[j]):
			i++
			j++
		case star >= 0:
			from++
			i, j = star+1, from
		default:
			return false
		}
	}
	return strings.Trim(pattern[i:], "*") == ""
}

// sshConfigLine splits a line into its keyword, in lower case, and arguments as OpenSSH does: "key value"
// or "key=value", quotes, backslash escapes, and a comment after a space. ok is false for an open quote.
func sshConfigLine(line string) (key string, args []string, ok bool) {
	const space = " \t\r\f"
	line = strings.Trim(line, space)
	if line == "" || line[0] == '#' {
		return "", nil, true
	}
	end := strings.IndexAny(line, space+"=")
	if end < 0 {
		return strings.ToLower(line), nil, true
	}
	key = strings.ToLower(line[:end])
	rest := strings.TrimLeft(line[end:], space)
	rest = strings.TrimLeft(strings.TrimPrefix(rest, "="), space)
	for rest != "" && rest[0] != '#' {
		var arg strings.Builder
		quote := byte(0)
		i := 0
		for ; i < len(rest) && (quote != 0 || !strings.ContainsRune(space, rune(rest[i]))); i++ {
			ch := rest[i]
			switch {
			case ch == '\\' && i+1 < len(rest) && (strings.IndexByte(`'"\`, rest[i+1]) >= 0 || quote == 0 && rest[i+1] == ' '):
				i++
				arg.WriteByte(rest[i])
			case quote == 0 && (ch == '"' || ch == '\''):
				quote = ch
			case quote != 0 && ch == quote:
				quote = 0
			default:
				arg.WriteByte(ch)
			}
		}
		if quote != 0 {
			return key, nil, false
		}
		args = append(args, arg.String())
		rest = strings.TrimLeft(rest[i:], space)
	}
	return key, args, true
}

func keyFileName(file string) string { return path.Base(strings.ReplaceAll(file, `\`, "/")) }

// listed names the first few of names, and how many there are when more.
func listed(names []string) string {
	const most = 8
	if len(names) <= most {
		return strings.Join(names, "、")
	}
	return fmt.Sprintf("%s 等 %d 个", strings.Join(names[:most], "、"), len(names))
}
