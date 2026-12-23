package appui

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/monitor"
	"nextshell.dev/v2/internal/transfer"
)

func TestMonitorFilteringAndSorting(t *testing.T) {
	vs := []monitor.Process{{PID: 2, CPU: 10, MemoryMB: 3, Command: "nginx", User: "root"}, {PID: 1, CPU: 50, MemoryMB: 1, Command: "worker", User: "app"}}
	for _, v := range []struct {
		column string
		desc   bool
		want   int
	}{{"CPU", true, 1}, {"PID", true, 2}, {"内存", false, 1}, {"命令", false, 2}, {"用户", false, 1}, {"用户", true, 2}} {
		if got := filteredProcesses(vs, "", ui.SortOrder{Column: v.column, Descending: v.desc}); got[0].PID != v.want {
			t.Fatal(v, got)
		}
	}
	if got := filteredProcesses(vs, "ROOT", ui.SortOrder{}); len(got) != 1 || got[0].PID != 2 {
		t.Fatal(got)
	}
	if len(filteredProcesses(vs, "absent", ui.SortOrder{})) != 0 || vs[0].PID != 2 {
		t.Fatal("filter ignored or source mutated")
	}
}

func TestProcessMemoryReadsInGigabytesFrom1024M(t *testing.T) {
	for mb, want := range map[float64]string{12: "12M", 1023.4: "1023M", 1023.6: "1.0G", 1024: "1.0G", 2560: "2.5G"} {
		if got := procMemory(mb); got != want {
			t.Errorf("%v: %s, want %s", mb, got, want)
		}
	}
}

func TestEndpointsReadAsSSWritesThem(t *testing.T) {
	for _, v := range []struct {
		ip   string
		port int
		want string
	}{{"", 0, "*"}, {"0.0.0.0", 0, "*"}, {"::", 0, "*"}, {"10.0.9.4", 0, "10.0.9.4:*"}, {"", 443, "*:443"}, {"::", 22, "[::]:22"}, {"::1", 22, "[::1]:22"}, {"10.0.9.4", 51022, "10.0.9.4:51022"}} {
		if got := endpoint(v.ip, v.port); got != v.want {
			t.Errorf("%q %d: %s, want %s", v.ip, v.port, got, v.want)
		}
	}
}

func TestNetworkSortsListenersFirst(t *testing.T) {
	rows := []monitor.Network{{Protocol: "tcp", State: "ESTAB", LocalPort: 22, PID: 9, Process: "sshd"}, {Protocol: "tcp", State: "LISTEN", LocalPort: 443}, {Protocol: "udp", Listener: true, LocalPort: 53, PID: 3, Process: "dns"}}
	sortedNetwork(rows, ui.SortOrder{Column: "协议"})
	if rows[0].LocalPort != 443 || rows[1].LocalPort != 53 || rows[2].LocalPort != 22 {
		t.Fatal(rows)
	}
	sortedNetwork(rows, ui.SortOrder{Column: "进程"})
	if rows[0].Process != "dns" || rows[2].PID != 0 {
		t.Fatal("a hidden process sorts before a named one", rows)
	}
}

type sendRecorder struct {
	Platform
	sent []string
}

func (p *sendRecorder) ExecuteCommand(session, text string, appendCR ...bool) error {
	p.sent = append(p.sent, text)
	return nil
}

func TestConnectionStatesInWords(t *testing.T) {
	for in, want := range map[string]string{"LISTEN": "监听", "UNCONN": "监听", "ESTAB": "已建立", "ESTABLISHED": "已建立", "TIME-WAIT": "等待回收", "TIME_WAIT": "等待回收", "CLOSE_WAIT": "等待关闭", "FIN_WAIT2": "关闭中", "SYN-SENT": "连接中", "weird": "weird"} {
		if got := connState(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestSnippetParametersPreservedPerSnippet(t *testing.T) {
	p := &sendRecorder{}
	a := &App{P: p, Tabs: []*Session{{ID: "s"}}, Active: 0}
	one := model.Command{ID: "one", Text: "echo [#host] [#host] [#port]"}
	a.runSnippet(one, false)
	s := &a.snippets
	if !s.paramsOpen || len(s.params) != 2 {
		t.Fatal(s.params)
	}
	s.params[0].Value, s.params[1].Value = "localhost", "22"
	if got := s.render(); got != "echo localhost localhost 22" {
		t.Fatal(got)
	}
	a.runSnippet(model.Command{ID: "one", Text: "[#host]"}, false)
	if s.params[0].Value != "localhost" {
		t.Fatal("lost typing")
	}
	a.runSnippet(model.Command{ID: "two", Text: "[#host]"}, false)
	if s.params[0].Value != "" {
		t.Fatal("parameter leaked between snippets")
	}
	s.paramsOpen = false
	a.runSnippet(model.Command{ID: "plain", Text: "uptime"}, false)
	if s.paramsOpen || len(p.sent) != 1 || p.sent[0] != "uptime" {
		t.Fatal("plain snippet not sent", p.sent)
	}
}

func TestSnippetSearchAndMeterBounds(t *testing.T) {
	v := model.Command{Name: "deploy", Group: "prod", Description: "release", Text: "echo ok"}
	if !commandMatches(v, "RELEASE", "prod") || commandMatches(v, "deploy", "test") || commandMatches(v, "missing", "全部") {
		t.Fatal("search mismatch")
	}
	for _, v := range []struct {
		total, free uint64
		ratio       float64
	}{{0, 0, 0}, {10, 12, 0}, {100, 25, .75}} {
		if got := memoryRatio(v.total, v.free); got != v.ratio {
			t.Fatal(got)
		}
	}
	if !fuzzy("prod-web-01", "pw01") || fuzzy("prod", "dp") || !fuzzy("重启 nginx", "重启 ng") {
		t.Fatal("fuzzy")
	}
}

func TestFolderSubtree(t *testing.T) {
	a := App{Data: Snapshot{Folders: []model.Folder{{ID: "child", ParentID: "root"}, {ID: "root"}}, Connections: []model.Connection{{ID: "a", FolderID: "root"}, {ID: "b", FolderID: "child"}, {ID: "deleted", FolderID: "root", Deleted: true}, {ID: "c", FolderID: "other"}}}}
	a.rebuildTree()
	tree := a.hosts.tree
	hosts := tree.hostIDs([]treeNode{{folderNode, "root"}})
	if len(hosts) != 2 || !slices.Contains(hosts, "a") || !slices.Contains(hosts, "b") || tree.count[treeNode{folderNode, "child"}] != 1 {
		t.Fatal(hosts)
	}
	// A host whose folder is gone shows at the top.
	if up := tree.parent[treeNode{hostNode, "c"}]; up != (treeNode{scopeNode, model.LocalScope}) {
		t.Fatal("host of a missing folder is in", up)
	}
}

func TestHostDraftKeepaliveModes(t *testing.T) {
	base := model.Connection{Name: "n", Host: "h", Port: 22, User: "u", Auth: "password"}
	// An imported host inheriting the global switch with its own interval keeps both while untouched.
	interval := 45
	imported := base
	imported.KeepaliveIntervalSec = &interval
	a := &App{}
	a.editHost(imported)
	c, e := a.hosts.editor.draft()
	if e != nil || a.hosts.editor.keepaliveMode != keepaliveGlobal || c.KeepaliveEnabled != nil || c.KeepaliveIntervalSec == nil || c.EffectiveKeepalive() != 45 {
		t.Fatal(c, e)
	}
	a.hosts.editor.keepaliveMode = keepaliveOff
	if c, e = a.hosts.editor.draft(); e != nil || c.KeepaliveEnabled == nil || *c.KeepaliveEnabled || c.EffectiveKeepalive() != 0 {
		t.Fatal(c, e)
	}
	a.hosts.editor.keepaliveMode, a.hosts.editor.keepalive = keepaliveCustom, "20"
	if c, e = a.hosts.editor.draft(); e != nil || c.EffectiveKeepalive() != 20 {
		t.Fatal(c, e)
	}
	a.editHost(c)
	if a.hosts.editor.keepaliveMode != keepaliveCustom || a.hosts.editor.keepalive != "20" {
		t.Fatal(a.hosts.editor)
	}
	a.hosts.editor.keepaliveMode, a.hosts.editor.inheritOrig = keepaliveGlobal, false
	if c, e = a.hosts.editor.draft(); e != nil || c.KeepaliveEnabled != nil || c.KeepaliveIntervalSec != nil || c.Keepalive != 0 {
		t.Fatal(c, e)
	}
	a.hosts.editor.port = "x"
	if _, e = a.hosts.editor.draft(); e == nil {
		t.Fatal("bad port accepted")
	}
}

func TestHumanizeInteropErrorsAndNaturalOrder(t *testing.T) {
	for msg, want := range map[string]string{
		"ssh: handshake failed: EOF": "服务器不支持此认证方式",
		"ssh: handshake failed: ssh: unexpected message type 51 (expected 60)": "服务器不支持此认证方式",
		"wait: remote command exited without exit status or exit signal":       "连接已断开",
		"dial tcp 10.0.0.1:22: connect: connection refused":                    "连接被拒绝：目标端口未开启 SSH 服务",
		"resource is in use": "资源正在使用中，请先清空目录或解除关联",
		// Windows
		"dial tcp 10.0.0.1:22: connectex: No connection could be made because the target machine actively refused it.":                                                                                                             "连接被拒绝：目标端口未开启 SSH 服务",
		"dial tcp 10.0.0.1:22: connectex: A connection attempt failed because the connected party did not properly respond after a period of time, or established connection failed because connected host has failed to respond.": "连接超时",
		"read tcp 10.0.0.2:50000->10.0.0.1:22: wsarecv: An existing connection was forcibly closed by the remote host.":                                                                                                            "连接被服务器重置",
		"read tcp 10.0.0.2:50000->10.0.0.1:22: wsarecv: An established connection was aborted by the software in your host machine.":                                                                                               "连接已断开",
		"dial tcp 10.0.0.1:22: connectex: A socket operation was attempted to an unreachable host.":                                                                                                                                "无法访问主机",
		"dial tcp 10.0.0.1:22: connectex: A socket operation was attempted to an unreachable network.":                                                                                                                             "网络不可达",
	} {
		if got, ok := humanize(msg); !ok || got != want {
			t.Errorf("%q → %q", msg, got)
		}
	}
	if naturalCompare("file2", "File10") >= 0 || naturalCompare("a01", "a1") != 0 && naturalCompare("a01", "a2") >= 0 || naturalCompare("b", "a") <= 0 {
		t.Fatal("natural order")
	}
}

func TestTransferDetailLeavesOutASizeNothingMovedFor(t *testing.T) {
	for _, v := range []struct {
		job   transfer.Job
		state string
		want  string
	}{
		{transfer.Job{State: "queued", Attempt: 1}, "等待", "等待"},
		{transfer.Job{State: "failed", Attempt: 1}, "失败", "失败"},
		{transfer.Job{State: "cancelled", Attempt: 2}, "已取消", "已取消 · 第 2 次"},
		{transfer.Job{State: "done", Bytes: 2200000, Attempt: 1}, "完成", "完成 · 2.1M"},
		{transfer.Job{State: "running", Bytes: 5, Total: 20, Attempt: 1, Items: true}, "进行中", "进行中 · 已删除 5 / 20 项 · 25%"},
		{transfer.Job{State: "cancelled", Attempt: 1, Items: true}, "已取消", "已取消"},
		{transfer.Job{State: "done", Bytes: 15, Attempt: 1, Items: true}, "完成", "完成 · 已删除 15 项"},
		{transfer.Job{State: "failed", Bytes: 5 << 20, Total: 20 << 20, Attempt: 1}, "失败", "失败 · 25% · 5.0M / 20.0M"},
	} {
		if got := transferDetail(v.job, v.state); got != v.want {
			t.Errorf("%+v: %q, want %q", v.job, got, v.want)
		}
	}
}

// Every failure the platform's import can report is worded in Chinese, not passed on raw: the import
// dialog shows it in place of a toast. The raw message stays as the detail.
func TestImportErrorsAreWorded(t *testing.T) {
	for _, c := range []struct{ msg, format string }{
		{"no importable connections", "finalshell"},
		{"no importable connections", "nextshell"},
		{"empty connection export", "nextshell"},
		{"import directory exceeds 5000 files", "finalshell"},
		{"import directory exceeds 64 MiB", "finalshell"},
		{"import file exceeds 64 MiB", "nextshell"},
		{"import exceeds 64 MiB", "nextshell"},
		{"import source must be a regular file", "finalshell"},
		{"import source must be a regular file", "nextshell"},
		{"import source cannot be a symlink", "finalshell"},
		{"context deadline exceeded", "finalshell"},
		{"encrypted export requires password", "nextshell"},
		{"export decrypt: cipher: message authentication failed", "nextshell"},
		{"legacy XOR export intentionally unsupported; re-export encrypted using 1.x", "nextshell"},
		{"unsupported NextShell export format/version", "nextshell"},
		{"import preview expired", "finalshell"},
		{"import preview is stale; preview again", "finalshell"},
		{"import source not found: CreateFile D:\\finalshel: 系统找不到指定的文件。", "finalshell"},
		{"import source permission denied: open D:\\finalshell\\conn\\a.json: 拒绝访问。", "finalshell"},
		{"no importable connections (2 files unreadable, first: a.json: invalid FinalShell port)", "finalshell"},
		{"invalid character 'x' looking for beginning of value", "nextshell"},
		{"unexpected end of JSON input", "nextshell"},
		{"invalid connection in export", "nextshell"},
		{"invalid FinalShell port", "finalshell"},
		{"export decrypt: encrypted payload too short or invalid base64", "nextshell"},
		{"profile changed during preview; retry", "finalshell"},
		{"ambiguous overwrite endpoint; choose rename-copy or skip", "finalshell"},
		{"target import folder not found in local scope", "finalshell"},
		{"import source must be a regular file", "sshconfig"},
		{"ssh config too large", "sshconfig"},
		{"no importable connections (不支持 Match，已跳过 1 段)", "sshconfig"},
	} {
		text, detail := importError(c.msg, c.format)
		if strings.HasPrefix(text, "无法导入：") || detail != c.msg {
			t.Errorf("%q (%s): %q, detail %q", c.msg, c.format, text, detail)
		}
	}
	if text, _ := importError("something new", "finalshell"); text != "无法导入：something new" {
		t.Error(text)
	}
}

// The left column's short forms: SSH's own port is left out of the address, and a rate is a few characters.
func TestLeftColumnShortForms(t *testing.T) {
	for _, v := range []struct {
		cc   model.Connection
		want string
	}{{model.Connection{User: "root", Host: "10.0.0.1", Port: 22}, "root@10.0.0.1"}, {model.Connection{User: "u", Host: "h", Port: 2222}, "u@h:2222"}, {model.Connection{User: "u", Host: "::1", Port: 2200}, "u@[::1]:2200"}} {
		if got := shortAddress(v.cc); got != v.want {
			t.Errorf("%+v: %q, want %q", v.cc, got, v.want)
		}
	}
	for v, want := range map[float64]string{0: "0B", 512: "512B", 999: "999B", 1000: "1.0K", 7600: "7.4K", 72704: "71K", 219136: "214K", 1258291: "1.2M"} {
		if got := shortRate(v); got != want {
			t.Errorf("shortRate(%v) = %q, want %q", v, got, want)
		}
	}
}
