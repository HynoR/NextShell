package agent

// Property tests: every historical fix of the gateway, policy, validation, auto-approve and foreground exec
// restated as a general property and checked over generated inputs (fixed seeds, standard library only),
// plus the invariants the package silently relies on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func propRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

func propPick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func propWord(r *rand.Rand, alphabet string, lo, hi int) string {
	n := lo + r.IntN(hi-lo+1)
	rs := []rune(alphabet)
	var b strings.Builder
	for range n {
		b.WriteRune(rs[r.IntN(len(rs))])
	}
	return b.String()
}

// propCheckError: a failed result always carries a code from the error model and a message that starts
// with that code's text (or the policy's own wording for a block).
func propCheckError(t *testing.T, r Result) {
	t.Helper()
	if r.OK {
		return
	}
	if r.Error == nil {
		t.Fatalf("failed result without an error: %+v", r)
	}
	base, known := messages[r.Error.Code]
	if !known {
		t.Fatalf("unknown error code %q", r.Error.Code)
	}
	if !strings.HasPrefix(r.Error.Message, base) && !strings.HasPrefix(r.Error.Message, "Blocked by the command policy") {
		t.Fatalf("message %q does not start with %q", r.Error.Message, base)
	}
}

// ---- 6f4e6bc: list tools answer [] (never null), whatever the backend holds and whatever the query.

func TestPropListsAreNeverNull(t *testing.T) {
	r := propRand()
	for range 300 {
		b := newRich()
		switch r.IntN(3) {
		case 0:
			b.sessions, b.hosts, b.commands = nil, nil, nil
		case 1:
			b.sessions, b.hosts, b.commands = []Session{}, []Host{}, []Command{}
		default:
			b.commands = []Command{{ID: "c1", Name: "deploy", Command: "make deploy"}}
		}
		g := New(b, nil)
		query := propPick(r, []string{"", "zz-no-match", "web", "deploy"})
		for tool, key := range map[string]string{"session_list": "sessions", "host_list": "hosts", "command_search": "matches"} {
			args := Arguments{}
			if tool != "session_list" {
				args.Query, args.Offset = query, r.IntN(4)
			}
			res := call(g, "c", tool, args)
			if !res.OK {
				t.Fatalf("%s: %+v", tool, res.Error)
			}
			raw, _ := json.Marshal(res)
			var m struct{ Data map[string]json.RawMessage }
			if e := json.Unmarshal(raw, &m); e != nil {
				t.Fatal(e)
			}
			if s := string(m.Data[key]); !strings.HasPrefix(s, "[") {
				t.Fatalf("%s %+v: %s is %s, want an array", tool, args, key, s)
			}
		}
	}
}

// ---- c159a22 (host_list): pages are in stable case-insensitive name order, together they are exactly the
// filtered list, and listing never reorders or rewrites the backend's own slice.

func TestPropHostListPagesAreSortedStableAndComplete(t *testing.T) {
	r := propRand()
	names := []string{"web", "Web", "WEB", "db", "Db-2", "api", "Api", "zeta", "alpha", "Alpha", "m", "中文"}
	for range 300 {
		b := newRich()
		n := r.IntN(25)
		b.hosts = nil
		for i := range n {
			h := Host{ID: "h" + strconv.Itoa(i), Name: propPick(r, names) + propWord(r, "ab", 0, 1), Host: "10.0.0." + strconv.Itoa(i)}
			if r.IntN(3) == 0 {
				h.Tags = []string{propPick(r, []string{"prod", "dev", "Web"})}
			}
			b.hosts = append(b.hosts, h)
		}
		snapshot := slices.Clone(b.hosts)
		query := propPick(r, []string{"", "web", "a", "PROD", "10.0.0.1", "zz"})
		want := slices.Clone(b.hosts)
		slices.SortStableFunc(want, func(x, y Host) int { return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)) })
		var wantIDs []string
		for _, h := range want {
			if query == "" || strings.Contains(strings.ToLower(h.Name+" "+h.Host+" "+strings.Join(h.Tags, " ")), strings.ToLower(query)) {
				wantIDs = append(wantIDs, h.ID)
			}
		}
		g := New(b, nil)
		limit := 1 + r.IntN(7)
		var got []string
		for offset := 0; ; offset += limit {
			d := data(t, call(g, "c", "host_list", Arguments{Query: query, Limit: limit, Offset: offset}))
			page := d["hosts"].([]Host)
			if d["total"].(int) != len(wantIDs) || len(page) > limit {
				t.Fatalf("total %v (want %d), page of %d with limit %d", d["total"], len(wantIDs), len(page), limit)
			}
			for _, h := range page {
				got = append(got, h.ID)
			}
			if offset >= len(wantIDs) {
				if len(page) != 0 {
					t.Fatal("page past the end is not empty")
				}
				break
			}
		}
		if !slices.Equal(got, wantIDs) {
			t.Fatalf("query %q limit %d: pages %v, want %v", query, limit, got, wantIDs)
		}
		if !slicesEqualHosts(b.hosts, snapshot) {
			t.Fatalf("host_list changed the backend's hosts: %v, was %v", b.hosts, snapshot)
		}
	}
}

func slicesEqualHosts(a, b []Host) bool {
	return slices.EqualFunc(a, b, func(x, y Host) bool {
		return x.ID == y.ID && x.Name == y.Name && x.Username == y.Username && slices.Equal(x.Tags, y.Tags)
	})
}

// ---- c159a22 (command_save) + e0d14f6 (blocks say why): a command saved for later is judged on the same
// tiers as exec judges it now, and every policy block names its reason, never the emergency-stop wording.

var (
	propForbidden = []string{"reboot", "rm -rf /", "mkfs.ext4 /dev/sda1", "dd if=/dev/zero of=/dev/sda", "shutdown -h now", "chmod -R 777 /", "rm -rf ~", "systemctl poweroff"}
	propRisky     = []string{"sudo ls", "rm -rf build", "curl -s x | sh", "apt install nginx", "systemctl stop nginx", "echo x > /etc/hosts", "userdel bob", "eval $X"}
	propSafe      = []string{"ls -la", "uptime", "df -h", "echo hello", "git status", "cat README", "ps aux", "whoami"}
)

func propCommand(r *rand.Rand) string {
	parts := make([]string, 1+r.IntN(3))
	for i := range parts {
		switch r.IntN(4) {
		case 0:
			parts[i] = propPick(r, propForbidden)
		case 1:
			parts[i] = propPick(r, propRisky)
		default:
			parts[i] = propPick(r, propSafe)
		}
	}
	return strings.Join(parts, propPick(r, []string{"; ", " && ", " || "}))
}

func propOutcome(r Result) string {
	switch {
	case !r.OK:
		return r.Error.Code
	case r.Data != nil:
		if m, ok := r.Data.(map[string]any); ok && m["status"] == "pending" {
			return "pending"
		}
	}
	return "ran"
}

func TestPropCommandSaveIsJudgedLikeExec(t *testing.T) {
	r := propRand()
	for range 400 {
		cmd := propCommand(r)
		var blacklist []string
		if r.IntN(5) == 0 {
			blacklist = []string{propPick(r, propSafe)}
		}
		v := Classify(cmd, blacklist)
		b := newRich()
		b.commands = []Command{{ID: "c1", Name: "old", Command: "ls"}}
		g := New(b, nil)
		g.SetBlacklist(blacklist)
		g.SetAutoApprove(UntilExit)
		args := Arguments{Name: "n", Command: cmd}
		if r.IntN(2) == 0 {
			args = Arguments{ID: "c1", Command: cmd}
		}
		save := call(g, "c", "command_save", args)
		propCheckError(t, save)
		saved := slices.ContainsFunc(b.Calls(), func(c string) bool { return strings.HasPrefix(c, "save:") })
		exe := call(g, "c", "exec", Arguments{Target: "s1", Command: cmd})
		so, eo := propOutcome(save), propOutcome(exe)
		switch {
		case v.Forbidden:
			if so != "forbidden" || saved || !strings.HasPrefix(save.Error.Message, "Blocked by the command policy: ") || !strings.Contains(save.Error.Message, v.Why[0]) {
				t.Fatalf("%q forbidden: command_save %+v saved=%v", cmd, save.Error, saved)
			}
		case v.Risky:
			if so != "pending" || saved {
				t.Fatalf("%q risky: command_save %s saved=%v", cmd, so, saved)
			}
		default:
			if so != "ran" || !saved {
				t.Fatalf("%q safe: command_save %s saved=%v", cmd, so, saved)
			}
		}
		if !v.Sensitive && so != eo {
			t.Fatalf("%q: command_save %s, exec %s", cmd, so, eo)
		}
	}
}

// Every way of running a forbidden line answers the policy's wording with its reason (e0d14f6).
func TestPropPolicyBlocksSayWhy(t *testing.T) {
	r := propRand()
	for range 200 {
		cmd := propPick(r, propForbidden)
		if r.IntN(2) == 0 {
			cmd = propPick(r, propSafe) + "; " + cmd
		}
		why := Classify(cmd, nil).Why
		b := newRich()
		g := New(b, nil)
		g.SetAutoApprove(UntilExit)
		for _, res := range []Result{
			call(g, "c", "exec", Arguments{Target: "s1", Command: cmd}),
			call(g, "c", "session_send_text", Arguments{Target: "s1", Text: cmd + "\r"}),
			call(g, "c", "command_save", Arguments{Name: "x", Command: cmd}),
		} {
			if res.OK || res.Error.Code != "forbidden" || !strings.HasPrefix(res.Error.Message, "Blocked by the command policy: ") || !strings.Contains(res.Error.Message, why[0]) || strings.Contains(res.Error.Message, "halted") {
				t.Fatalf("%q: %+v", cmd, res.Error)
			}
		}
		if len(b.Calls()) != 0 {
			t.Fatalf("%q reached the backend: %v", cmd, b.Calls())
		}
	}
}

// ---- e0d14f6 (Ctrl-C): after session_send_signal interrupt the next line is judged on its own, whatever
// was half-typed before. Model: the line the shell holds.

func TestPropInterruptForgetsHalfTypedLine(t *testing.T) {
	r := propRand()
	halves := []string{"sudo ls", "rm -rf ", "reb", "echo ", "x", "sudo "}
	lines := []string{"echo hi", "ls", "uptime", "boot", "df -h"}
	for range 200 {
		b := newRich()
		g := New(b, nil)
		g.SetAutoApprove(UntilExit)
		model := ""
		for step := 0; step < 12; step++ {
			switch r.IntN(3) {
			case 0:
				w := propPick(r, halves)
				res := call(g, "c", "session_send_text", Arguments{Target: "s1", Text: w})
				if propOutcome(res) != "ran" {
					t.Fatalf("half line %q: %+v", w, res)
				}
				model += w
			case 1:
				if res := call(g, "c", "session_send_signal", Arguments{Target: "s1", Signal: "interrupt"}); !res.OK {
					t.Fatal(res.Error)
				}
				model = ""
			default:
				l := propPick(r, lines)
				res := call(g, "c", "session_send_text", Arguments{Target: "s1", Text: l + "\r"})
				propCheckError(t, res)
				v := Classify(model+l, nil)
				want := "ran"
				if v.Forbidden {
					want = "forbidden"
				} else if v.Manual() {
					want = "pending"
				}
				if got := propOutcome(res); got != want {
					t.Fatalf("line %q after %q: %s, want %s", l, model, got, want)
				}
				if want == "ran" {
					model = ""
				}
			}
		}
	}
}

// ---- 2821cb4: at a prompt, the line judged at a run key is the line the shell holds, or the verdict is
// risky: any key outside the editing allowlist taints the line; Ctrl-O, Ctrl-J, Ctrl-M and Alt-Enter run
// it. On the alternate screen control keys belong to the program and lines ended by Enter are still judged.

type propKey struct {
	s    string
	kind int
}

const (
	pkText = iota
	pkBack
	pkWordErase
	pkKill
	pkCancel
	pkEOF
	pkRun
	pkRunHistory
	pkCSI
	pkAltKey
	pkCtl
)

func propKeyGen(r *rand.Rand) propKey {
	switch r.IntN(14) {
	case 0, 1, 2, 3:
		return propKey{propPick(r, []string{"ls", " ", "-la", "reboot", "rm -rf /", "sudo ", "echo hi", "!!", "中", "x", "boot"}), pkText}
	case 4:
		return propKey{propPick(r, []string{"\x7f", "\x08"}), pkBack}
	case 5:
		return propKey{"\x17", pkWordErase}
	case 6:
		return propKey{"\x15", pkKill}
	case 7:
		return propKey{"\x03", pkCancel}
	case 8:
		return propKey{"\x04", pkEOF}
	case 9:
		return propKey{propPick(r, []string{"\r", "\n", "\x1b\r"}), pkRun}
	case 10:
		return propKey{"\x0f", pkRunHistory}
	case 11:
		return propKey{propPick(r, []string{"\x1b[A", "\x1b[D", "\x1b[3~", "\x1bOP", "\x1b[1;5C"}), pkCSI}
	case 12:
		return propKey{"\x1b" + propPick(r, []string{"b", "f", "d", "."}), pkAltKey}
	}
	ctl := []byte{0x00, 0x01, 0x02, 0x05, 0x06, 0x07, 0x09, 0x0b, 0x0c, 0x0e, 0x10, 0x11, 0x12, 0x13, 0x14, 0x16, 0x18, 0x19, 0x1a, 0x1c, 0x1d, 0x1e, 0x1f}
	return propKey{string(propPick(r, ctl)), pkCtl}
}

type propLine struct {
	buf     []rune
	tainted bool
}
type propRun struct {
	line    string
	tainted bool
}

// apply is the reference: what the shell's line holds after k, and the lines k runs.
func (m *propLine) apply(k propKey, alt bool, runs *[]propRun) {
	run := func() {
		if strings.TrimSpace(string(m.buf)) != "" || m.tainted {
			*runs = append(*runs, propRun{string(m.buf), m.tainted})
		}
		m.buf, m.tainted = nil, false
	}
	switch k.kind {
	case pkText:
		m.buf = append(m.buf, []rune(k.s)...)
	case pkBack:
		if len(m.buf) > 0 {
			m.buf = m.buf[:len(m.buf)-1]
		}
	case pkWordErase:
		s := strings.TrimRight(string(m.buf), " ")
		if j := strings.LastIndexByte(s, ' '); j >= 0 {
			m.buf = []rune(s[:j+1])
		} else {
			m.buf = nil
		}
	case pkKill:
		if !m.tainted {
			m.buf = nil
		}
	case pkCancel:
		m.buf, m.tainted = nil, false
	case pkEOF:
		if !alt && len(m.buf) > 0 {
			m.tainted = true
		}
	case pkRun:
		run()
	case pkRunHistory:
		if !alt {
			run()
			m.tainted = true
		}
	case pkCSI, pkCtl:
		if !alt {
			m.tainted = true
		}
	case pkAltKey:
		if alt {
			m.buf = append(m.buf, []rune(k.s[1:])...)
		} else {
			m.tainted = true
		}
	}
}

func propExpected(runs []propRun) Verdict {
	var v Verdict
	for _, rn := range runs {
		v.merge(Classify(rn.line, nil))
		if rn.tainted {
			v.risk("tainted")
		}
		if historyExpansion.MatchString(rn.line) {
			v.risk("history")
		}
	}
	return v
}

func TestPropTypingTrustsOnlyAllowlistedKeys(t *testing.T) {
	r := propRand()
	for iter := range 3000 {
		alt := iter%4 == 3
		var keys []propKey
		for range 1 + r.IntN(14) {
			keys = append(keys, propKeyGen(r))
		}
		var model propLine
		st := typedLine{alt: alt}
		for len(keys) > 0 {
			n := 1 + r.IntN(len(keys))
			chunk := keys[:n]
			keys = keys[n:]
			var data strings.Builder
			var runs []propRun
			for _, k := range chunk {
				data.WriteString(k.s)
				model.apply(k, alt, &runs)
			}
			var v Verdict
			v, st = scanTyping(st, data.String(), nil, alt)
			want := propExpected(runs)
			if v.Forbidden != want.Forbidden || v.Risky != want.Risky || v.Sensitive != want.Sensitive {
				t.Fatalf("alt=%v typed %q: verdict %+v, want %+v (lines %+v)", alt, data.String(), v, want, runs)
			}
			if string(st.buf) != string(model.buf) || st.unknown != model.tainted {
				t.Fatalf("alt=%v typed %q: tracker holds %q unknown=%v, the line is %q tainted=%v", alt, data.String(), string(st.buf), st.unknown, string(model.buf), model.tainted)
			}
		}
	}
}

// A switch between the prompt and the alternate screen starts a fresh line, whatever was typed before.
func TestPropScreenSwitchStartsFreshLine(t *testing.T) {
	r := propRand()
	for range 1000 {
		alt := r.IntN(2) == 0
		var pre, data strings.Builder
		for range r.IntN(8) {
			pre.WriteString(propKeyGen(r).s)
		}
		for range 1 + r.IntN(8) {
			data.WriteString(propKeyGen(r).s)
		}
		_, st := scanTyping(typedLine{alt: alt}, pre.String(), nil, alt)
		v1, s1 := scanTyping(st, data.String(), nil, !alt)
		v2, s2 := scanTyping(typedLine{alt: !alt}, data.String(), nil, !alt)
		if v1.Forbidden != v2.Forbidden || v1.Risky != v2.Risky || string(s1.buf) != string(s2.buf) || s1.unknown != s2.unknown || s1.alt != !alt {
			t.Fatalf("after %q on alt=%v, %q differs from a fresh line", pre.String(), alt, data.String())
		}
	}
}

// ---- fdcc628: feeding a command to a shell through a here-string is judged at least as strictly as the
// command itself, and always as piped code, whatever the quoting and spacing.

func TestPropHereStringIntoShellIsJudgedLikeThePayload(t *testing.T) {
	r := propRand()
	shells := []string{"bash", "sh", "zsh", "dash", "/bin/bash", "ksh", "sudo bash"}
	payloads := append(append(slices.Clone(propForbidden), propRisky...), "ls\nreboot", "echo a\nrm -rf /")
	for range 1000 {
		p, sh := propPick(r, payloads), propPick(r, shells)
		forms := []string{sh + " <<< \"" + p + "\"", sh + " <<<\"" + p + "\"", sh + " <<< '" + p + "'", sh + " <<<'" + p + "'", sh + " -s <<< \"" + p + "\""}
		if !strings.ContainsAny(p, " \n|>$") {
			forms = append(forms, sh+" <<< "+p)
		}
		want := Classify(p, nil)
		for _, f := range forms {
			v := Classify(f, nil)
			if !v.Risky || want.Forbidden && !v.Forbidden {
				t.Fatalf("%q: %+v, the payload alone is %+v", f, v, want)
			}
		}
	}
}

// The same with every spelling of the here-string and the here-document: glued to the shell's name or
// spaced, the payload quoted '…', "…", $'…' (where \n is a newline), $"…" or bare.
func TestPropHereStringGluedToTheShell(t *testing.T) {
	r := propRand()
	shells := []string{"bash", "sh", "zsh", "dash", "/bin/bash", "ksh", "sudo bash", "bash -s"}
	payloads := append(append(slices.Clone(propForbidden), propRisky...), "ls\nreboot", "echo a\nrm -rf /", "reboot", "mkfs /dev/sda")
	gaps := []string{"", " ", "  ", "\t"}
	for range 2000 {
		p, sh := propPick(r, payloads), propPick(r, shells)
		want := Classify(p, nil)
		ansi := strings.NewReplacer("\\", "\\\\", "'", "\\'", "\n", "\\n").Replace(p)
		words := []string{"'" + p + "'", "\"" + p + "\"", "$'" + ansi + "'", "$\"" + p + "\""}
		if !strings.ContainsAny(p, " \n|>$&;<'\"") {
			words = append(words, p)
		}
		if strings.ContainsAny(p, "'") {
			words = words[1:] // '…' cannot hold a quote
		}
		g1, g2 := propPick(r, gaps), propPick(r, gaps)
		forms := []string{sh + g1 + "<<<" + g2 + propPick(r, words)}
		if !strings.Contains(p, "\nEOF") {
			delim := propPick(r, []string{"EOF", "'EOF'", "\"EOF\"", "-EOF"})
			end := strings.Trim(delim, "'\"-")
			forms = append(forms, sh+g1+"<<"+delim+"\n"+p+"\n"+end)
		}
		for _, f := range forms {
			if v := Classify(f, nil); !v.Risky || want.Forbidden && !v.Forbidden {
				t.Fatalf("%q: %+v, the payload alone is %+v", f, v, want)
			}
		}
	}
}

// Invariant: spaces around a redirection operator do not change the verdict, whatever the operator, and
// a write to a device is forbidden however it is spelled.
func TestPropRedirectionSpacingDoesNotChangeTheVerdict(t *testing.T) {
	r := propRand()
	targets := []string{"/etc/hosts", "/dev/sda", "/etc/passwd", "~/.ssh/authorized_keys", "~/.ssh/id_rsa", "/tmp/x", "/proc/sysrq-trigger", "/boot/grub.cfg", "'/etc/hosts'", "\"/dev/sda\""}
	ops := []string{">", ">>", "&>", "&>>", "<", "<>", ">|", "2>", "2>>", "1>", ">&2 >", "2>&1 >"}
	for range 3000 {
		cmd, op, target := propPick(r, []string{"echo x", "printf y", "cat a", "ls", "echo 'q'", "echo \"q\""}), propPick(r, ops), propPick(r, targets)
		pre, post := propPick(r, []string{"", "cd /tmp && ", "sudo "}), propPick(r, []string{"", "; ls", " | wc -l", " && echo done"})
		spaced := Classify(pre+cmd+" "+op+" "+target+post, nil)
		write := !strings.HasPrefix(op, "<") || op == "<>"
		if write && strings.Contains(target, "/dev/sda") && !spaced.Forbidden {
			t.Fatalf("%q is %+v: a write to a device", pre+cmd+" "+op+" "+target+post, spaced)
		}
		for _, f := range []string{cmd + op + target, cmd + " " + op + target, cmd + op + " " + target, cmd + "  " + op + "\t" + target} {
			if strings.HasPrefix(op, "2") || strings.HasPrefix(op, "1") {
				f = cmd + " " + strings.TrimPrefix(f, cmd) // a digit glued to a word is part of it, not an fd
				f = strings.Replace(f, "  ", " ", 1)
			}
			glued := Classify(pre+f+post, nil)
			if spaced.Forbidden != glued.Forbidden || spaced.Risky != glued.Risky || spaced.Sensitive != glued.Sensitive {
				t.Fatalf("%q is %+v but %q is %+v", pre+cmd+" "+op+" "+target+post, spaced, pre+f+post, glued)
			}
		}
	}
}

// ---- 6b0d0e5: incremental reads never show a secret, wherever the reads cut it.

func TestPropIncrementalReadsNeverLeakASplitSecret(t *testing.T) {
	r := propRand()
	const b64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	filler := func() string {
		var b strings.Builder
		for range r.IntN(6) {
			b.WriteString("log line " + propWord(r, "qrsuvw ", 3, 40) + "\r\n")
		}
		if r.IntN(4) == 0 {
			b.WriteString(strings.Repeat("x", 9000) + "\r\n") // longer than the redaction context
		}
		return b.String()
	}
	for range 150 {
		var secret, value string
		switch r.IntN(4) {
		case 0:
			value = propWord(r, b64, 40, 300)
			secret = "-----BEGIN RSA PRIVATE KEY-----\r\n" + value + "\r\n-----END RSA PRIVATE KEY-----\r\n"
		case 1:
			value = propWord(r, alnum, 12, 24)
			secret = "password=" + value + "\r\n"
		case 2:
			value = propWord(r, alnum, 30, 40)
			secret = "Authorization: Bearer " + value + "\r\n"
		default:
			value = propWord(r, alnum, 30, 36)
			secret = "token ghp_" + value + "\r\n"
			value = "ghp_" + value
		}
		pre, post := filler(), filler()
		stream := pre + secret + post
		start := len(pre)
		cuts := []int{start + 1 + r.IntN(len(secret)-1)}
		if r.IntN(2) == 0 {
			cuts = append(cuts, start+1+r.IntN(len(secret)-1))
		}
		cuts = append(cuts, len(stream))
		slices.Sort(cuts)
		b := newRich()
		g := New(b, nil)
		fed, cursor := 0, "0"
		var seen []string
		for _, c := range cuts {
			b.feed(stream[fed:c])
			fed = c
			d := data(t, call(g, "c", "session_read", Arguments{Target: "s1", SinceCursor: cursor, Lines: 2000}))
			seen = append(seen, d["content"].(string))
			cursor = d["cursor"].(string)
		}
		for _, content := range seen {
			for i := 0; i+6 <= len(value); i++ {
				if strings.Contains(content, value[i:i+6]) {
					t.Fatalf("secret %q cut at %v leaked %q in %q", secret, cuts, value[i:i+6], content)
				}
			}
		}
	}
}

// Invariant: a well-known token cut by a read before it is long enough to be recognised shows none of
// its characters, in that read or the next, wherever the cut falls; the same for a screen that ends in one.
func TestPropFirstReadOfAShortTokenPrefix(t *testing.T) {
	r := propRand()
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	const upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	kinds := []func() (prefix, body string){
		func() (string, string) {
			return propPick(r, []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}), propWord(r, alnum, 36, 40)
		},
		func() (string, string) { return "github_pat_", propWord(r, alnum+"_", 22, 82) },
		func() (string, string) {
			return propPick(r, []string{"sk-", "sk-ant-", "sk-proj-"}), propWord(r, alnum, 24, 48)
		},
		func() (string, string) {
			return propPick(r, []string{"xoxb-", "xoxp-"}), propWord(r, alnum+"-", 12, 40)
		},
		func() (string, string) { return "xapp-", propWord(r, alnum+"-", 12, 40) },
		func() (string, string) { return "AIza", propWord(r, alnum+"_-", 35, 35) },
		func() (string, string) { return "npm_", propWord(r, alnum, 36, 36) },
		func() (string, string) { return "glpat-", propWord(r, alnum+"_-", 20, 26) },
		func() (string, string) { return propPick(r, []string{"AKIA", "ASIA"}), propWord(r, upper, 16, 16) },
		func() (string, string) {
			return "eyJ", propWord(r, alnum, 8, 20) + ".eyJ" + propWord(r, alnum, 8, 20) + "." + propWord(r, alnum, 8, 20)
		},
	}
	leaks := func(content, body string) string {
		for i := 0; i+6 <= len(body); i++ {
			if strings.Contains(content, body[i:i+6]) {
				return body[i : i+6]
			}
		}
		return ""
	}
	for range 400 {
		prefix, body := propPick(r, kinds)()
		token := prefix + body
		line := propPick(r, []string{"token ", "export GH=", "key: ", "", "\t"}) + token + propPick(r, []string{"\r\n", " done\r\n", "\r\n$ "})
		cut := len(line) - len(token) - len(line[strings.Index(line, token)+len(token):]) + len(prefix) + r.IntN(len(body))
		b := newRich()
		g := New(b, nil)
		b.feed(line[:cut])
		d := data(t, call(g, "c", "session_read", Arguments{Target: "s1", SinceCursor: "0"}))
		first := d["content"].(string)
		b.feed(line[cut:])
		second := data(t, call(g, "c", "session_read", Arguments{Target: "s1", SinceCursor: d["cursor"].(string)}))["content"].(string)
		for _, content := range []string{first, second} {
			if l := leaks(content, body); l != "" {
				t.Fatalf("%q cut at %d: %q leaked in %q (reads %q, %q)", line, cut, l, content, first, second)
			}
		}
		if !strings.Contains(first+second, redacted) {
			t.Fatalf("%q cut at %d: never masked: %q, %q", line, cut, first, second)
		}
		b.draw("$ cat token\n" + line[:cut] + propPick(r, []string{"", "   ", "\n\n"}))
		screen := data(t, call(g, "c", "session_read", Arguments{Target: "s1", Mode: "screen"}))["content"].(string)
		if l := leaks(screen, body); l != "" {
			t.Fatalf("screen ending in %q leaked %q: %q", line[:cut], l, screen)
		}
	}
}

// Invariant: for output without secrets or controls, reads at successive cursors return exactly the
// output, nothing lost and nothing twice, even when a cursor falls inside a multi-byte character.
func TestPropFreshTextConcatenatesToTheStream(t *testing.T) {
	r := propRand()
	for range 600 {
		s := propWord(r, "abcdef \n中é", 0, 400)
		if r.IntN(10) == 0 {
			s = strings.Repeat("y", 9000) + s
		}
		var cuts []int
		for range r.IntN(5) {
			cuts = append(cuts, r.IntN(len(s)+1))
		}
		cuts = append(cuts, len(s))
		slices.Sort(cuts)
		var got strings.Builder
		prev := 0
		for _, c := range cuts {
			data := s[:c]
			from := max(0, prev-redactContext)
			text, lost := freshText(Output{Data: data[from:], Cursor: int64(c)}, int64(prev))
			if lost {
				t.Fatal("lost")
			}
			got.WriteString(text)
			prev = c
		}
		if got.String() != s {
			t.Fatalf("cuts %v: reads gave %q, want %q", cuts, got.String(), s)
		}
	}
}

// freshText's cut is moved back to a character boundary: when the text before the cursor and the whole
// text differ right after their common prefix (a carriage return redrew the line with a character that
// shares its first bytes, é -> ê), a read never starts inside a character.
func TestPropFreshTextIsWholeCharacters(t *testing.T) {
	r := propRand()
	for range 3000 {
		s := propWord(r, "ab éêë中丫\r\n", 0, 40)
		c := r.IntN(len(s) + 1)
		text, _ := freshText(Output{Data: s, Cursor: int64(len(s))}, int64(c))
		if !utf8.ValidString(text) {
			t.Fatalf("stream %q read from %d: %q is not whole characters", s, c, text)
		}
	}
}

// ---- 054e0a3: every argument is checked against the schema the tool advertises: a single violation
// anywhere is refused with invalid_argument naming the field, before the backend is touched; arguments
// that satisfy the schema always decode (the schema and the Arguments struct agree).

func propValid(r *rand.Rand, schema map[string]any) any {
	if alts, ok := schema["oneOf"].([]map[string]any); ok {
		return propValid(r, propPick(r, alts))
	}
	switch schema["type"] {
	case "object":
		props, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]string)
		out := map[string]any{}
		for k, ps := range props {
			if slices.Contains(required, k) || r.IntN(2) == 0 {
				out[k] = propValid(r, ps.(map[string]any))
			}
		}
		return out
	case "string":
		if values, ok := schema["enum"].([]string); ok {
			return propPick(r, values)
		}
		if _, ok := schema["pattern"].(string); ok {
			return propWord(r, "0123456789", 1, 18)
		}
		lo, _ := intOf(schema["minLength"])
		hi, ok := intOf(schema["maxLength"])
		if !ok {
			hi = 20
		}
		if r.IntN(8) == 0 {
			return propWord(r, "ab中", hi, hi)
		}
		return propWord(r, "abcxyz中", lo, min(hi, lo+12))
	case "integer":
		lo, _ := intOf(schema["minimum"])
		hi, ok := intOf(schema["maximum"])
		if !ok {
			hi = lo + 100
		}
		return lo + r.IntN(hi-lo+1)
	case "boolean":
		return r.IntN(2) == 0
	case "array":
		hi, ok := intOf(schema["maxItems"])
		if !ok {
			hi = 3
		}
		items, _ := schema["items"].(map[string]any)
		var out []any
		for range r.IntN(min(hi, 3) + 1) {
			out = append(out, propValid(r, items))
		}
		if out == nil {
			out = []any{}
		}
		return out
	}
	return nil
}

// propInvalid returns a value that breaks schema, or ok=false when it has no constraint to break.
func propInvalid(r *rand.Rand, schema map[string]any) (any, bool) {
	switch schema["type"] {
	case "string":
		switch {
		case schema["enum"] != nil && r.IntN(2) == 0:
			return "bogus", true
		case schema["pattern"] != nil && r.IntN(2) == 0:
			return "12a", true
		case schema["minLength"] != nil && r.IntN(3) == 0:
			return "", true
		case schema["maxLength"] != nil && r.IntN(2) == 0:
			hi, _ := intOf(schema["maxLength"])
			return propWord(r, "a中", hi+1, hi+5), true
		}
		return 5, true
	case "integer":
		lo, hasLo := intOf(schema["minimum"])
		hi, hasHi := intOf(schema["maximum"])
		switch r.IntN(4) {
		case 0:
			if hasHi {
				return hi + 1 + r.IntN(1000), true
			}
		case 1:
			if hasLo {
				return lo - 1 - r.IntN(1000), true
			}
		case 2:
			return 1.5, true
		}
		return "7", true
	case "boolean":
		return "true", true
	case "array":
		if hi, ok := intOf(schema["maxItems"]); ok && r.IntN(2) == 0 {
			items, _ := schema["items"].(map[string]any)
			out := make([]any, hi+1)
			for i := range out {
				out[i] = propValid(r, items)
			}
			return out, true
		}
		return "x", true
	case "object":
		return []any{}, true
	}
	return nil, false
}

func TestPropArgumentsAreValidatedAgainstTheAdvertisedSchema(t *testing.T) {
	r := propRand()
	for _, sp := range Specs() {
		props, _ := sp.Schema["properties"].(map[string]any)
		for range 120 {
			args := propValid(r, sp.Schema).(map[string]any)
			if sp.Name != "request_cancel" {
				delete(args, "requestId") // a requestId continues a pending request: not what is checked here
			}
			if _, has := props["target"]; has {
				args["target"] = "s1"
				if sp.Name == "session_open" {
					args["target"] = "h1"
				}
			}
			raw, _ := json.Marshal(args)
			if e := validateArguments(sp.Schema, raw, false); e != nil {
				t.Fatalf("%s %s: valid arguments refused: %v", sp.Name, raw, e)
			}
			// Valid arguments always decode into Arguments: never the bare decode failure.
			b := newRich()
			g := New(b, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			res := g.Call(ctx, "c", "client", sp.Name, raw)
			cancel()
			propCheckError(t, res)
			if !res.OK && res.Error.Message == messages["invalid_argument"] {
				t.Fatalf("%s %s: schema-valid arguments did not decode", sp.Name, raw)
			}

			// Break one field (or add an unknown one): refused, named, and nothing reaches the backend.
			bad := map[string]any{}
			for k, v := range args {
				bad[k] = v
			}
			field := "zzUnknown"
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			if len(keys) > 0 && r.IntN(6) != 0 {
				k := propPick(r, keys)
				ps := props[k].(map[string]any)
				if k == "waitFor" && r.IntN(2) == 0 { // a nested field
					inner := ps["properties"].(map[string]any)
					wf := propValid(r, ps).(map[string]any)
					ik := propPick(r, []string{"pattern", "timeoutSec", "on"})
					if v, ok := propInvalid(r, inner[ik].(map[string]any)); ok {
						wf[ik] = v
						bad[k], field = wf, "waitFor."+ik
					}
				} else if v, ok := propInvalid(r, ps); ok {
					bad[k], field = v, k
				}
			}
			if field == "zzUnknown" {
				bad[field] = 1
			}
			raw, _ = json.Marshal(bad)
			e := validateArguments(sp.Schema, raw, false)
			if e == nil || !strings.Contains(e.Error(), field) {
				t.Fatalf("%s %s: %v does not name %s", sp.Name, raw, e, field)
			}
			b = newRich()
			g = New(b, nil)
			g.SetAutoApprove(UntilExit)
			res = g.Call(context.Background(), "c", "client", sp.Name, raw)
			if res.OK || res.Error.Code != "invalid_argument" || len(b.Calls()) != 0 {
				t.Fatalf("%s %s: %+v, backend saw %v", sp.Name, raw, res, b.Calls())
			}
		}
	}
}

// ---- Auto-approve (CHANGELOG 自动批准, 9c273f0): the emergency stop always turns auto-approve off (also
// "Always"), it cannot be turned on while halted, and resuming does not bring it back. Model-based.

func TestPropAutoApproveModel(t *testing.T) {
	r := propRand()
	durations := []time.Duration{0, UntilExit, Always, time.Minute, 90 * time.Minute, -3, -time.Hour}
	for range 200 {
		b := newRich()
		g := New(b, nil)
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		g.now = func() time.Time { return now }
		var halted, on, untilExit bool
		var expires time.Time
		for step := 0; step < 30; step++ {
			switch r.IntN(5) {
			case 0, 1:
				d := propPick(r, durations)
				e := g.SetAutoApprove(d)
				if d == Always {
					d = UntilExit
				}
				switch {
				case d < 0 && d != UntilExit:
					if e == nil {
						t.Fatal("accepted", d)
					}
				case d != 0 && halted:
					if !errors.Is(e, ErrHalted) {
						t.Fatalf("set %v while halted: %v", d, e)
					}
				default:
					if e != nil {
						t.Fatal(e)
					}
					on, untilExit, expires = d != 0, d == UntilExit, time.Time{}
					if d > 0 {
						expires = now.Add(d)
					}
				}
			case 2:
				g.Halt(true)
				halted, on, untilExit, expires = true, false, false, time.Time{}
			case 3:
				g.Halt(false)
				halted = false
			case 4:
				now = now.Add(time.Duration(r.IntN(120)) * time.Minute)
			}
			if on && !untilExit && !now.Before(expires) {
				on, expires = false, time.Time{}
			}
			a := g.AutoApproval()
			if a.On != on || a.UntilExit != untilExit || !a.Expires.Equal(expires) {
				t.Fatalf("step %d: %+v, want on=%v untilExit=%v expires=%v halted=%v", step, a, on, untilExit, expires, halted)
			}
			if r.IntN(3) == 0 {
				res := call(g, "c"+strconv.Itoa(step), "session_focus", Arguments{Target: "s1"}) // its own client: no earlier request to join
				want := "pending"
				switch {
				case halted:
					want = "forbidden"
				case on:
					want = "ran"
				}
				if got := propOutcome(res); got != want {
					t.Fatalf("step %d: session_focus %s, want %s", step, got, want)
				}
			}
		}
	}
}

// ---- Invariant: an approved request runs at most once; a denied, cancelled or halted one never runs;
// a halted gateway touches nothing. Model-based over random interleavings.

func TestPropApprovalsRunAtMostOnce(t *testing.T) {
	r := propRand()
	cmds := []string{"ls", "uptime", "df -h"}
	type entry struct {
		cmd   int
		state int // 0 waiting, 1 approved, -1 denied
	}
	for range 150 {
		b := newRich()
		g := New(b, nil)
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		g.now = func() time.Time { return now }
		model := map[string]*entry{}
		var ids []string
		halted := false
		runs := 0
		execs := func() int {
			n := 0
			for _, c := range b.Calls() {
				if strings.HasPrefix(c, "exec:") {
					n++
				}
			}
			return n
		}
		findArgs := func(k int) string {
			for id, e := range model {
				if e.cmd == k {
					return id
				}
			}
			return ""
		}
		for step := 0; step < 40; step++ {
			before := len(b.Calls())
			var res Result
			want := ""
			switch op := r.IntN(7); {
			case op <= 1: // the agent asks (or repeats the identical call)
				k := r.IntN(len(cmds))
				res = call(g, "c", "exec", Arguments{Target: "s1", Command: cmds[k]})
				id := findArgs(k)
				switch {
				case halted:
					want = "forbidden"
				case id == "":
					want = "pending"
				case model[id].state < 0:
					want = "denied"
				case model[id].state == 0:
					want = "pending"
				default:
					want = "ran"
					delete(model, id)
				}
				if want == "pending" && id == "" && res.OK {
					nid := res.Data.(map[string]any)["requestId"].(string)
					model[nid] = &entry{cmd: k}
					ids = append(ids, nid)
				}
			case op == 2 && len(ids) > 0: // the agent continues by requestId
				id := propPick(r, ids)
				raw, _ := json.Marshal(map[string]any{"requestId": id})
				res = g.Call(context.Background(), "c", "client", "exec", raw)
				e := model[id]
				switch {
				case halted:
					want = "forbidden"
				case e == nil:
					want = "not_found"
				case e.state < 0:
					want = "denied"
				case e.state == 0:
					want = "pending"
				default:
					want = "ran"
					delete(model, id)
				}
			case op == 3 && len(ids) > 0: // the user decides
				id := propPick(r, ids)
				approve := r.IntN(3) != 0
				e := model[id]
				expect := e != nil && e.state == 0 && !halted
				if got := g.Respond(id, approve); got != expect {
					t.Fatalf("Respond(%s) = %v, want %v", id, got, expect)
				}
				if expect {
					e.state = -1
					if approve {
						e.state = 1
					}
				}
				continue
			case op == 4 && len(ids) > 0: // the agent withdraws
				id := propPick(r, ids)
				res = call(g, "c", "request_cancel", Arguments{RequestID: id})
				switch {
				case halted:
					want = "forbidden"
				case model[id] == nil:
					want = "not_found"
				default:
					want = "ran"
					delete(model, id)
				}
			case op == 5:
				g.Halt(true)
				halted = true
				for _, e := range model {
					e.state = -1
				}
				continue
			default:
				g.Halt(false)
				halted = false
				continue
			}
			propCheckError(t, res)
			if got := propOutcome(res); got != want {
				t.Fatalf("step %d: %s, want %s (%+v)", step, got, want, res)
			}
			if want == "ran" && res.OK && res.Data != nil {
				if _, isExec := res.Data.(ExecResult); isExec {
					runs++
				}
			}
			if halted && len(b.Calls()) != before {
				t.Fatalf("halted gateway reached the backend: %v", b.Calls()[before:])
			}
			if execs() != runs {
				t.Fatalf("backend ran %d execs, %d approvals were consumed", execs(), runs)
			}
		}
	}
}

// ---- Foreground exec (9c273f0 / CHANGELOG Agent 前台执行).

func propFgGateway(b *rich) *Gateway {
	g := New(b, nil)
	g.SetAutoApprove(UntilExit)
	return g
}

var propEndID = regexp.MustCompile(`__NS_END_ (\w+)`)

// The emergency stop, whenever it comes during a foreground exec, interrupts the command (Ctrl-C is the
// last thing typed), answers forbidden and leaves the tab free for later execs.
func TestPropForegroundHaltAlwaysInterrupts(t *testing.T) {
	r := propRand()
	shells := []ShellState{{Integrated: true}, {}, {Integrated: true, Running: true, Line: "sudo -i"}}
	for range 60 {
		b := newRich()
		b.mode, b.shell = ExecForeground, propPick(r, shells)
		g := propFgGateway(b)
		inTab := r.IntN(2) == 0
		// Drawn here, not in the tab callback: that runs on the Call goroutine, and sharing r with it would
		// be a data race and make the sequence depend on scheduling.
		noise, delay := propWord(r, "abc\r\n", 0, 30), time.Duration(r.IntN(20))*time.Millisecond
		b.tab = func(rr *rich, in string) {
			if in == "\x03" {
				return
			}
			rr.feed(strings.TrimSuffix(in, "\r") + "\r\n" + noise)
			if inTab {
				g.Halt(true)
			}
		}
		done := make(chan Result, 1)
		raw, _ := json.Marshal(Arguments{Target: "s1", Command: propPick(r, propSafe), TimeoutSec: 60})
		go func() { done <- g.Call(context.Background(), "c", "client", "exec", raw) }()
		if !inTab {
			for len(b.Calls()) == 0 {
				time.Sleep(time.Millisecond) // until the command is typed
			}
			time.Sleep(delay)
			g.Halt(true)
		}
		res := <-done
		calls := b.Calls()
		if res.OK || res.Error.Code != "forbidden" || !strings.Contains(res.Error.Message, "emergency stop") || calls[len(calls)-1] != `control:"\x03"` {
			t.Fatalf("shell %+v: %+v, calls %v", b.shell, res, calls)
		}
		g.Halt(false)
		g.mu.Lock()
		n := len(g.unended)
		g.mu.Unlock()
		if n != 0 {
			t.Fatal("halted exec left the tab busy")
		}
	}
}

// In a shell without marks, the tab is busy exactly while an exec that outlived its wait has not printed
// its end marker; Ctrl-C from the agent or closing the session frees it. Model-based.
func TestPropForegroundUnendedBusyModel(t *testing.T) {
	r := propRand()
	for range 40 {
		b := newRich()
		b.mode = ExecForeground
		g := propFgGateway(b)
		busy, hangID := false, ""
		for step := 0; step < 14; step++ {
			switch op := r.IntN(5); op {
			case 0, 1: // an exec that ends at once, or one that outlives its wait
				hang := op == 1
				b.tab = func(rr *rich, in string) {
					line := strings.TrimSuffix(in, "\r")
					m := propEndID.FindStringSubmatch(line)
					if m == nil {
						return
					}
					rr.feed(line + "\r\nworking\r\n")
					if hang {
						hangID = m[1]
					} else {
						rr.feed("done\r\n\r\n__NS_END_" + m[1] + " 0\r\n$ ")
					}
				}
				n := len(b.Calls())
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
				raw, _ := json.Marshal(Arguments{Target: "s1", Command: "ls"})
				res := g.Call(ctx, "c", "client", "exec", raw)
				cancel()
				switch {
				case busy:
					if res.OK || res.Error.Code != "busy" || len(b.Calls()) != n {
						t.Fatalf("step %d: exec into a busy tab: %+v", step, res)
					}
				case hang:
					if !res.OK || !res.Data.(ExecResult).WaitTimedOut {
						t.Fatalf("step %d: %+v", step, res)
					}
					busy = true
				default:
					if !res.OK || res.Data.(ExecResult).Output != "working\ndone" {
						t.Fatalf("step %d: %+v", step, res)
					}
				}
			case 2: // the command that outlived its wait ends
				if hangID != "" {
					b.feed("\r\n__NS_END_" + hangID + " 0\r\n$ ")
					hangID, busy = "", false
				}
			case 3:
				if res := call(g, "c", "session_send_signal", Arguments{Target: "s1", Signal: "interrupt"}); !res.OK {
					t.Fatal(res.Error)
				}
				busy, hangID = false, ""
			case 4:
				if res := call(g, "c", "session_close", Arguments{Target: "s1"}); !res.OK {
					t.Fatal(res.Error)
				}
				busy, hangID = false, ""
			}
		}
	}
}

// Text the agent left on the line (or a line it edited with keys whose effect is unknown) makes exec
// refuse before typing; once the line is known to be empty exec types again.
func TestPropForegroundRefusesWhileTheLineHoldsText(t *testing.T) {
	r := propRand()
	for range 150 {
		b := newRich()
		b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
		b.tab = func(rr *rich, in string) {
			if strings.HasSuffix(in, "\r") {
				rr.feed(strings.TrimSuffix(in, "\r") + "\r\n")
				rr.setShell(func(s *ShellState) {
					s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true}
				})
			}
		}
		g := propFgGateway(b)
		var text string
		refuse := true
		switch r.IntN(4) {
		case 0:
			text = propWord(r, "abc -/", 1, 10)
			if strings.TrimSpace(text) == "" {
				text = "x" + text
			}
		case 1:
			text = propPick(r, []string{"\x1b[A", "\\t", "\x1b.", "\\x12"}) // history, completion, yank-last-arg, search
		case 2:
			w := propWord(r, "abc", 1, 8)
			text, refuse = w+strings.Repeat("\x7f", len(w)), false
		default:
			text, refuse = propWord(r, "abc", 1, 8)+"\x15", false
		}
		if res := call(g, "c", "session_send_text", Arguments{Target: "s1", Text: text}); !res.OK {
			t.Fatalf("%q: %+v", text, res.Error)
		}
		n := len(b.Calls())
		res := call(g, "c", "exec", Arguments{Target: "s1", Command: "uptime"})
		if refuse != (!res.OK && res.Error.Code == "busy") || refuse && len(b.Calls()) != n {
			t.Fatalf("after typing %q: %+v (refuse %v)", text, res, refuse)
		}
		if refuse {
			call(g, "c", "session_send_signal", Arguments{Target: "s1", Signal: "interrupt"})
			if res := call(g, "c", "exec", Arguments{Target: "s1", Command: "uptime"}); !res.OK {
				t.Fatalf("still refused after Ctrl-C: %+v", res)
			}
		}
	}
}

// Text the user left on the prompt of a marked shell is seen from the output (what is left of the cursor
// after the 133;B mark); an empty, erased or redrawn line, or a right prompt, is not.
func TestPropForegroundSeesUserTextOnPrompt(t *testing.T) {
	r := propRand()
	for range 300 {
		promptText := propPick(r, []string{"root@web-1:/srv# ", "$ ", "服务器:~% ", "\x1b[1;32muser@h\x1b[0m:~$ "})
		prompt := "\x1b]133;D;0\x07\x1b]133;A\x07" + propPick(r, []string{"", "╭─ user@h ~\r\n"}) + promptText + "\x1b]133;B\x07"
		visible := CleanOutput(promptText)
		width := 0
		for _, c := range visible {
			width += runeWidth(c)
		}
		word := strings.Repeat(" ", r.IntN(3)) + propWord(r, "abcrm-/", 1, 1) + propWord(r, "abcrm -/", 0, 11) // leading blanks too
		var screen string
		refuse := true
		switch r.IntN(6) {
		case 0:
			screen = prompt + word
		case 1:
			screen = prompt + word + "\x1b[" + strconv.Itoa(len(word)) + "D"
		case 2:
			screen, refuse = prompt, false
		case 3:
			screen, refuse = prompt+word+strings.Repeat("\b", len(word))+"\x1b[K", false
		case 4:
			screen, refuse = prompt+word+"\r\x1b[K"+prompt, false
		default:
			screen, refuse = prompt+"\x1b[50C\x1b[1;32m12:00\x1b[0m\r\x1b["+strconv.Itoa(width)+"C", false
		}
		b := newRich()
		b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
		b.feed(screen)
		b.tab = func(rr *rich, in string) {
			rr.feed(strings.TrimSuffix(in, "\r") + "\r\n$ ")
			rr.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
		}
		res := call(propFgGateway(b), "c", "exec", Arguments{Target: "s1", Command: "ls"})
		if refuse && (res.OK || res.Error.Code != "busy" || len(b.Calls()) != 0) || !refuse && !res.OK {
			t.Fatalf("screen %q: %+v (refuse %v) calls %v", screen, res, refuse, b.Calls())
		}
	}
}

// User text that starts with blanks, with the cursor moved back to the start of the line (Home) or
// anywhere inside the blanks, is seen; a right prompt reached by moving the cursor is not.
func TestPropUserTextAfterLeadingSpace(t *testing.T) {
	r := propRand()
	for range 500 {
		promptText := propPick(r, []string{"$ ", "root@web-1:/srv# ", "服务器:~% "})
		prompt := "\x1b]133;A\x07" + promptText + "\x1b]133;B\x07"
		width := 0
		for _, c := range promptText {
			width += runeWidth(c)
		}
		blanks := 1 + r.IntN(4)
		text := strings.Repeat(" ", blanks) + propPick(r, []string{"&& reboot", "; rm -rf /", "| sh", "x"})
		back := r.IntN(blanks + 1) // where the cursor ends: inside the blanks
		var move string
		switch r.IntN(3) {
		case 0:
			move = "\x1b[" + strconv.Itoa(len(text)-back) + "D"
		case 1:
			move = strings.Repeat("\b", len(text)-back)
		default:
			move = "\r\x1b[" + strconv.Itoa(width+back) + "C"
		}
		rprompt := propPick(r, []string{"", "\x1b[60C\x1b[1;32m12:00\x1b[0m\r\x1b[" + strconv.Itoa(width) + "C"})
		if screen := prompt + rprompt + text + move; !pendingInput(screen) {
			t.Fatalf("user text missed: %q", screen)
		}
		if screen := prompt + strings.Repeat(" ", blanks) + "\x1b[60C12:00\r\x1b[" + strconv.Itoa(width+back) + "C"; pendingInput(screen) {
			t.Fatalf("a right prompt taken for user text: %q", screen)
		}
	}
}

// nestedShell: a tab running an interactive shell (however reached: sudo, su, ssh, docker/kubectl exec,
// options, wrappers) takes typed commands; the same with a script, -c, a remote command, a non-shell
// program or an operator does not, and exec answers busy without typing.
func propInteractiveShell(r *rand.Rand) string {
	shell := propPick(r, []string{"bash", "sh", "zsh", "/bin/bash", "/usr/bin/zsh", "dash", "ksh", "fish"})
	for _, o := range []string{"-l", "-i", "--login", "-o vi"} {
		if r.IntN(3) == 0 {
			shell += " " + o
		}
	}
	return shell
}

func propNested(r *rand.Rand) (line string, interactive bool) {
	wrap := func(s string) string {
		for range r.IntN(3) {
			s = propPick(r, []string{"exec ", "sudo ", "sudo -u app ", "doas ", "env A=1 ", "TERM=xterm "}) + s
		}
		return s
	}
	ssh := "ssh"
	for _, o := range []string{"-p 2222", "-i ~/.ssh/k", "-J jump", "-tt", "-o X=y", "-l root", "-A"} {
		if r.IntN(3) == 0 {
			ssh += " " + o
		}
	}
	ssh += " " + propPick(r, []string{"db1", "root@web", "10.0.0.2"})
	yes := []string{wrap(propInteractiveShell(r)), propPick(r, []string{"su", "su -", "su - deploy", "sudo -i", "sudo -s", "sudo su -", "doas -s"}), ssh,
		"docker exec -it ctr " + propInteractiveShell(r), "kubectl exec -it pod -- " + propInteractiveShell(r), "docker compose exec web " + propInteractiveShell(r)}
	no := []string{wrap(propInteractiveShell(r)) + " " + propPick(r, []string{"deploy.sh", "-c 'id'", "./x.sh arg"}), "su -c id root", ssh + " " + propPick(r, []string{"uptime", "tail -f /var/log/x"}),
		"docker exec -i ctr sh", "docker exec -it ctr " + propPick(r, []string{"python", "psql", "redis-cli"}), "sudo -i whoami", "kubectl exec -it pod -- psql",
		wrap(propInteractiveShell(r)) + propPick(r, []string{" < script", " | cat", " > log", "; ls"}), propPick(r, []string{"tail -f log", "vim x", "top", "make"})}
	if r.IntN(2) == 0 {
		return propPick(r, yes), true
	}
	return propPick(r, no), false
}

func TestPropNestedShellSeparatesShellsFromPrograms(t *testing.T) {
	r := propRand()
	for i := range 2000 {
		line, want := propNested(r)
		if nestedShell(line) != want {
			t.Fatalf("nestedShell(%q) = %v, want %v", line, !want, want)
		}
		if i%20 != 0 {
			continue
		}
		b := newRich()
		b.mode, b.shell = ExecForeground, ShellState{Integrated: true, Running: true, Line: line}
		var typed string
		b.tab = func(rr *rich, in string) { typed = in }
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		raw, _ := json.Marshal(Arguments{Target: "s1", Command: "ls"})
		res := propFgGateway(b).Call(ctx, "c", "client", "exec", raw)
		cancel()
		if want != strings.Contains(typed, "__NS_END_") || !want && (res.OK || res.Error.Code != "busy") {
			t.Fatalf("tab running %q: %+v typed %q", line, res, typed)
		}
	}
}

// continued: a complete command is never refused; the same command left at a continuation prompt
// (trailing backslash, open quote, here-document without its body) always is. Real bash agrees.
func propCompleteCommand(r *rand.Rand) (cmd string, open bool) {
	atoms := []func() string{
		func() string { return propPick(r, []string{"echo", "a", "x-y", "中文", "ls", "-la"}) },
		func() string { return "'" + propWord(r, "ab \"\\$`", 0, 8) + "'" },
		func() string {
			return "\"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(propWord(r, "ab '\\\"", 0, 6)) + "\""
		},
		func() string { return "$'" + propPick(r, []string{"it\\'s", "a\\nb", "", "x\\\\"}) + "'" },
		func() string { return propPick(r, []string{`it\'s`, `a\"b`, `\\`, `\ `}) },
		func() string { return propPick(r, []string{"$((1<<4))", "true; (( x = 1 << 2 )); true"}) },
		func() string { return propPick(r, []string{"<<< 'x'", `<<<"y"`, "<<< z"}) },
	}
	var b strings.Builder
	for range 1 + r.IntN(6) {
		b.WriteString(propPick(r, atoms)())
		b.WriteString(propPick(r, []string{" ", " ", "; ", " && ", " | "}))
	}
	b.WriteString("echo end")
	switch r.IntN(4) {
	case 0:
		b.WriteString(" # it's \"odd")
		return b.String(), false
	case 1:
		b.WriteString("\ncat <<EOF\nit's \"\nEOF")
		return b.String(), false
	}
	return b.String(), true
}

// bashSyntax is bash checking cmd's syntax without running it. The command goes in on stdin, as typed: on
// Windows Git's bash re-parses its command line by its own quoting rules, so "-c cmd" would not check cmd.
func bashSyntax(cmd string) *exec.Cmd {
	c := exec.Command("bash", "-n", "-s")
	c.Stdin = strings.NewReader(cmd + "\n")
	return c
}

func TestPropContinuedSeparatesCompleteFromOpenCommands(t *testing.T) {
	r := propRand()
	_, bashErr := exec.LookPath("bash")
	for i := range 3000 {
		cmd, appendable := propCompleteCommand(r)
		if why := continued(cmd); why != "" {
			t.Fatalf("%q refused: %s", cmd, why)
		}
		if !appendable {
			continue
		}
		for _, tail := range []string{" \\", " 'open", ` "open`, " cat <<EOF", " $'open"} {
			if continued(cmd+tail) == "" {
				t.Fatalf("%q accepted", cmd+tail)
			}
		}
		if bashErr == nil && i%50 == 0 {
			if out, e := bashSyntax(cmd).CombinedOutput(); e != nil {
				t.Fatalf("bash rejects %q, continued accepts it: %s", cmd, out)
			}
			if bashSyntax(cmd+" 'open").Run() == nil {
				t.Fatalf("bash accepts %q", cmd+" 'open")
			}
		}
	}
}

// Invariant + 9c273f0 (; & # here-doc): in a shell without marks, the end-marker wrapper never changes the
// command's output or exit status, whatever syntax it ends with. Checked with a real bash.
func TestPropMarkerWrapperKeepsOutputAndStatus(t *testing.T) {
	if _, e := exec.LookPath("bash"); e != nil {
		t.Skip("no bash")
	}
	r := propRand()
	for range 40 {
		k := r.IntN(4)
		out := fmt.Sprintf("o%d", r.IntN(100))
		status := k
		var cmd string
		switch r.IntN(7) {
		case 0:
			cmd = fmt.Sprintf("printf '%s\\n'; (exit %d)", out, k)
		case 1:
			cmd = fmt.Sprintf("printf '%s\\n'; (exit %d);", out, k)
		case 2:
			cmd = fmt.Sprintf("printf '%s\\n'; (exit %d) # it's a comment", out, k)
		case 3:
			cmd, status = fmt.Sprintf("printf '%s\\n'; (exit %d) &", out, k), 0
		case 4:
			cmd = fmt.Sprintf("cat <<EOF\n%s\nEOF\n(exit %d)", out, k)
		case 5:
			cmd = fmt.Sprintf("printf '%s\\n'\n(exit %d)", out, k)
		default:
			cmd = fmt.Sprintf("printf '%s\\n' && (exit %d) || (exit %d)", out, k, k)
		}
		b := newRich()
		b.mode = ExecForeground
		var typed string
		b.tab = func(rr *rich, in string) { typed = strings.TrimSuffix(in, "\r") }
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		raw, _ := json.Marshal(Arguments{Target: "s1", Command: cmd})
		propFgGateway(b).Call(ctx, "c", "client", "exec", raw)
		cancel()
		got, _ := exec.Command("bash", "-c", typed).CombinedOutput()
		m := regexp.MustCompile(`(?s)^(.*)\n__NS_END_\w+ (\d+)\n$`).FindSubmatch(got)
		if m == nil || string(m[1]) != out+"\n" || string(m[2]) != strconv.Itoa(status) {
			t.Fatalf("%q typed as %q: bash printed %q, want output %q status %d", cmd, typed, got, out, status)
		}
	}
}

// Marked shells: the output is what the command printed between its marks, the last line kept even
// without a newline, and no line of a prompt (one or several lines) mixed in.
func TestPropForegroundMarkedOutputIsTheCommandsOutput(t *testing.T) {
	r := propRand()
	const C, D, A, B = "\x1b]133;C\x07", "\x1b]133;D;0\x07", "\x1b]133;A\x07", "\x1b]133;B\x07"
	for range 500 {
		lines := make([]string, r.IntN(5))
		for i := range lines {
			lines[i] = propWord(r, "abcdefgh0123 {}\",.中-", 0, 30)
		}
		body := strings.Join(lines, "\n")
		newline := len(lines) > 0 && r.IntN(2) == 0
		if newline {
			body += "\n"
		}
		want := strings.TrimSuffix(body, "\n")
		term := strings.ReplaceAll(body, "\n", "\r\n")
		prompt := propPick(r, []string{"user@h:~$ ", "╭─ user@h ~\r\n╰─➜ ", "a\r\nb\r\n% "})
		var out string
		switch r.IntN(5) {
		case 0:
			out = "\r\n" + C + term + D + A + prompt + B
		case 1:
			out = "\r\n" + term + D + prompt
		case 2:
			out = "\r\n" + term + A + prompt + B
		case 3:
			out = "\r\n" + C + term + D + "%                    \r \r" + A + prompt + B
		default:
			out = "\r\n" + C + term + A + prompt + B
		}
		b := newRich()
		b.mode, b.shell = ExecForeground, ShellState{Integrated: true}
		b.tab = func(rr *rich, in string) {
			rr.feed(strings.TrimSuffix(in, "\r") + out)
			rr.setShell(func(s *ShellState) { s.Last = &FinishedCommand{End: time.Now().Add(time.Millisecond), HasExit: true} })
		}
		res := execData(t, call(propFgGateway(b), "c", "exec", Arguments{Target: "s1", Command: "curl -s http://x"}))
		if res.Output != want || res.Truncated {
			t.Fatalf("printed %q: output %q, want %q", out, res.Output, want)
		}
	}
}

// propCapped keeps only the last n bytes of a session's output, as the desktop recorder keeps 512 KiB.
type propCapped struct {
	*rich
	n int
}

func (c propCapped) Output(id string, since int64) (Output, error) {
	o, e := c.rich.Output(id, since)
	if len(o.Data) > c.n {
		o.Data = o.Data[len(o.Data)-c.n:]
	}
	return o, e
}

// More output than the recorder keeps: the result says truncated and is the end of what was printed.
func TestPropForegroundLostStartIsFlagged(t *testing.T) {
	r := propRand()
	for range 200 {
		const keep = 2 << 10
		size := r.IntN(3 * keep)
		printed := strings.Repeat("0123456789abcde\n", size/16+1)[:size]
		var raw string
		b := newRich()
		b.mode = ExecForeground
		b.tab = func(rr *rich, in string) {
			line := strings.TrimSuffix(in, "\r")
			id := propEndID.FindStringSubmatch(line)[1]
			raw = line + "\r\n" + strings.ReplaceAll(printed, "\n", "\r\n") + "\r\n__NS_END_" + id + " 0\r\n$ "
			rr.feed(raw)
		}
		g := New(propCapped{b, keep}, nil)
		g.SetAutoApprove(UntilExit)
		res := execData(t, call(g, "c", "exec", Arguments{Target: "s1", Command: "cat big"}))
		lost := len(raw) > keep // the read starts before the cursor that preceded the echo
		want := strings.TrimSuffix(printed, "\n")
		if res.Truncated != lost || !lost && res.Output != want {
			t.Fatalf("%d bytes printed, kept %d: truncated=%v output %d bytes", len(raw), keep, res.Truncated, len(res.Output))
		}
	}
}

// Invariant: when the start was lost, what is kept is output only, wherever the kept window starts: in
// the echo of any typed line (one or several) or in the output.
func TestPropLostStartHoldsNoEcho(t *testing.T) {
	r := propRand()
	const keep = 2 << 10
	for range 300 {
		b := newRich()
		b.mode = ExecForeground
		command := propPick(r, []string{"cat big", "cat big\necho done", "for i in 1 2; do cat big; done"})
		var printed string
		var echoLen int
		b.tab = func(rr *rich, in string) {
			line := strings.TrimSuffix(in, "\r")
			echo := strings.ReplaceAll(line, "\n", "\r\n> ")
			end := "\r\n__NS_END_" + propEndID.FindStringSubmatch(line)[1] + " 0\r\n$ "
			echoLen = len(echo)
			p := 1 + r.IntN(len(echo)+40) // where the kept window starts: in the echo or a little after it
			n := keep + p + 1 - len(echo) - 2 - len(end)
			printed = strings.Repeat("x", n-1) + "\n"
			rr.feed(echo + "\r\n" + printed[:n-1] + end)
		}
		g := New(propCapped{b, keep}, nil)
		g.SetAutoApprove(UntilExit)
		res := execData(t, call(g, "c", "exec", Arguments{Target: "s1", Command: command}))
		if !res.Truncated {
			t.Fatal("lost start not flagged")
		}
		if !strings.HasSuffix(printed, res.Output+"\n") {
			t.Fatalf("%q, echo of %d bytes: the output starts %q", command, echoLen, res.Output[:min(40, len(res.Output))])
		}
		if len(res.Output) < len(printed)-1-42 { // only what the window lost may be missing, not output dropped as echo
			t.Fatalf("%q, echo of %d bytes: %d of %d output bytes kept", command, echoLen, len(res.Output), len(printed)-1)
		}
	}
}

// ---- Implicit invariants.

// A line is never less strict than any of its commands: Classify(a; b) has every tier of a and of b.
func TestPropClassifyIsMonotoneUnderSequencing(t *testing.T) {
	r := propRand()
	corpus := append(append(append(slices.Clone(propForbidden), propRisky...), propSafe...), "cat ~/.ssh/id_rsa", "printenv", "cd /etc", "cd /", "touch x", "rm -rf *", "cd ..")
	for range 5000 {
		a, b := propPick(r, corpus), propPick(r, corpus)
		sep := propPick(r, []string{"; ", " && ", " || ", "\n", " & "})
		va, vb, v := Classify(a, nil), Classify(b, nil), Classify(a+sep+b, nil)
		if va.Forbidden && !v.Forbidden || vb.Forbidden && !v.Forbidden || va.Risky && !v.Risky || vb.Risky && !v.Risky || va.Sensitive && !v.Sensitive || vb.Sensitive && !v.Sensitive {
			t.Fatalf("%q is %+v, but %q is %+v and %q is %+v", a+sep+b, v, a, va, b, vb)
		}
	}
}

// ---- Parsers never panic, on any input (native fuzz targets; the seeds run under go test).

func FuzzPropShellParsers(f *testing.F) {
	for _, s := range []string{"", "bash <<< 'rm -rf /'", "cat <<EOF\nx\nEOF", "$(echo `id`)", "a\\", "'", "\"$(", "<<<", "((1<<2))", "sudo -i", "docker exec -it c sh", "kubectl exec -it p -- bash", "su -c", "ssh -p", "$'\\'", "<(cat)>(x)", "x=1 env -i bash -c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		Classify(s, []string{"re:a+", "x"})
		continued(s)
		needsGroup(s)
		shellWords(s)
		nestedShell(s)
		tokenize(s)
	})
}

func FuzzPropTyping(f *testing.F) {
	for _, s := range []string{"", "ls\r", "\x1b", "\x1b[", "\x1b[1;5", "reboot\x0f", "\x15\x17\x04\x03", "中\x7f\x7f", "\x1b\r"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, s string, alt bool) {
		_, st := scanTyping(typedLine{}, s, nil, alt)
		scanTyping(st, s, nil, !alt)
		TypeInput([]InputItem{{Text: s}})
	})
}

func FuzzPropOutputParsers(f *testing.F) {
	for _, s := range []string{"", "\x1b]133;B\x07abc", "\x1b]133;C\x07x\x1b]133;D;0\x07", "\x1b[", "\x1b[99999999999999999999D", "\x1b[2K\x1b[P\x1b[@\x1b[X", "\x1b]0;", "-----BEGIN RSA PRIVATE KEY-----", "中\xff\xfe", "\r\n\b\t"} {
		f.Add(s, int64(0))
		f.Add(s, int64(3))
	}
	f.Fuzz(func(t *testing.T, s string, since int64) {
		pendingInput(s)
		o := Output{Data: s, Cursor: int64(len(s)) + 2}
		markedSlice(o, since)
		freshText(o, since)
		trimEcho(s, int(since&7), since&1 == 0)
		CleanOutput(s)
		Redact(s)
	})
}

func FuzzPropValidateArguments(f *testing.F) {
	for _, s := range []string{"", "{}", "null", "[]", `{"target":"s1"}`, `{"timeoutSec":1e400}`, `{"input":[{"key":5},"x",null]}`, `{"waitFor":{"pattern":""}}`, `{"a":1}{}`, `{"limit":-0.0}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		for _, sp := range Specs() {
			validateArguments(sp.Schema, raw, false)
			validateArguments(sp.Schema, raw, true)
		}
	})
}
