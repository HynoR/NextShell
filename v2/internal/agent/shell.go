package agent

import (
	"regexp"
	"strconv"
	"strings"
)

// segment is one simple command of a shell line: the words after quote removal and the operator
// that preceded it. The tokenizer is deliberately small. It understands quotes, backslashes,
// ; & && || | newlines, ( ), $(…), `…`, <(…), >(…) and heredocs, which is enough to know what stands in
// command position. It does not expand variables, globs or aliases, so it is a policy aid, not a sandbox.
type segment struct {
	sep     string   // operator before the segment: "", ";", "&&", "||", "|", "&", "\n", "(", ")"
	words   []string // quote-stripped words, redirections included
	subs    []string // bodies of $(…), `…`, <(…), >(…): analysed on their own
	subst   bool     // has $(…) or `…`
	procsub bool     // has <(…) or >(…)
	stdin   []string // heredoc bodies
}

type heredoc struct {
	idx   int // index the segment will have in the output
	delim string
	strip bool // <<-: leading tabs are ignored
}

type lexer struct {
	s       string
	i       int
	segs    []segment
	cur     segment
	word    strings.Builder
	inWord  bool
	start   int // where the current word starts in s
	pending []heredoc
}

const maxSubDepth = 4

func tokenize(s string) []segment {
	l := &lexer{s: s}
	l.run()
	l.endSeg("")
	return l.segs
}

func (l *lexer) endWord() {
	if l.inWord {
		l.cur.words = append(l.cur.words, l.word.String())
		l.word.Reset()
		l.inWord = false
	}
}
func (l *lexer) endSeg(next string) {
	l.endWord()
	if len(l.cur.words) > 0 || len(l.cur.subs) > 0 {
		l.segs = append(l.segs, l.cur)
		l.cur = segment{sep: next}
		return
	}
	if next != "" {
		l.cur.sep = next // an operator after an empty segment still orders what follows
	}
}
func (l *lexer) add(b byte) { l.word.WriteByte(b); l.inWord = true }

// redirSoFar matches the source of a word that is still the start of a redirection: an fd number,
// & (of &>) or an operator being spelled (>, >>, <, <>, 2>, &>, ...). A < or > after anything else
// starts a new word, as in the shell: "a>/etc/hosts" is "a" and ">/etc/hosts", "bash<<<x" is "bash" and "<<<x".
var redirSoFar = regexp.MustCompile(`^(?:[0-9]+|&)?[<>]*$`)

// opWord reports whether the current word, as written in the source, is a redirection being spelled.
func (l *lexer) opWord() bool {
	return l.inWord && redirSoFar.MatchString(l.s[l.start:l.i])
}

// redirStart ends the current word before a < or > unless the word is an fd number or an operator.
func (l *lexer) redirStart() {
	if l.inWord && !l.opWord() {
		l.endWord()
		l.start = l.i
	}
}

// matchClose returns the index of the closer that matches an opener whose body starts at i, or -1.
func matchClose(s string, i int, open, closer byte) int {
	depth := 1
	dollar := false // the previous byte was an unescaped $
	for ; i < len(s); i++ {
		afterDollar := dollar
		dollar = s[i] == '$'
		switch s[i] {
		case '\\':
			i++
		case '\'':
			if open == '`' {
				continue
			}
			if afterDollar { // $'…': \' does not end it
				for i++; i < len(s) && s[i] != '\''; i++ {
					if s[i] == '\\' {
						i++
					}
				}
				if i >= len(s) {
					return -1
				}
				continue
			}
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return -1
			}
			i += j + 1
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case closer:
			depth--
			if depth == 0 {
				return i
			}
		case open:
			if open != closer {
				depth++
			}
		}
	}
	return -1
}

// substitution consumes $(…), `…`, <(…) or >(…) whose body starts at l.i+skip, keeping its source in the word.
func (l *lexer) substitution(skip int, open, closer byte) {
	start := l.i + skip
	end := matchClose(l.s, start, open, closer)
	body := ""
	if end < 0 {
		body, end = l.s[start:], len(l.s)-1
	} else {
		body = l.s[start:end]
	}
	l.cur.subs = append(l.cur.subs, body)
	l.word.WriteString(l.s[l.i : end+1])
	l.inWord = true
	l.i = end + 1
}

func (l *lexer) run() {
	s := l.s
	for l.i < len(s) {
		if !l.inWord {
			l.start = l.i // a word begun in this step starts here
		}
		c := s[l.i]
		var next byte
		if l.i+1 < len(s) {
			next = s[l.i+1]
		}
		switch {
		case c == '\\':
			if next == '\n' {
				l.i += 2
			} else if next != 0 {
				l.add(next)
				l.i += 2
			} else {
				l.i++
			}
		case c == '\'':
			j := strings.IndexByte(s[l.i+1:], '\'')
			if j < 0 {
				l.word.WriteString(s[l.i+1:])
				l.inWord = true
				l.i = len(s)
			} else {
				l.word.WriteString(s[l.i+1 : l.i+1+j])
				l.inWord = true
				l.i += j + 2
			}
		case c == '"':
			l.inWord = true
			l.i++
			for l.i < len(s) && s[l.i] != '"' {
				switch {
				case s[l.i] == '\\' && l.i+1 < len(s):
					if n := s[l.i+1]; n == '$' || n == '`' || n == '"' || n == '\\' {
						l.add(n)
					} else if n != '\n' {
						l.add('\\')
						l.add(n)
					}
					l.i += 2
				case s[l.i] == '$' && l.i+1 < len(s) && s[l.i+1] == '(':
					l.cur.subst = true
					l.substitution(2, '(', ')')
				case s[l.i] == '`':
					l.cur.subst = true
					l.substitution(1, '`', '`')
				default:
					l.add(s[l.i])
					l.i++
				}
			}
			l.i++
		case c == '$' && next == '\'': // $'…': ANSI-C quoting, where \' does not end the string
			l.ansiC()
		case c == '$' && next == '"': // $"…": a translated string, quoted like "…"
			l.i++
		case c == '$' && next == '(':
			l.cur.subst = true
			l.substitution(2, '(', ')')
		case c == '`':
			l.cur.subst = true
			l.substitution(1, '`', '`')
		case (c == '<' || c == '>') && next == '(':
			l.cur.procsub = true
			l.word.WriteByte(c)
			l.i++
			l.substitution(1, '(', ')')
		case c == ' ' || c == '\t' || c == '\r':
			l.endWord()
			l.i++
		case c == '\n':
			l.endSeg("\n")
			l.i++
			l.consumeHeredocs()
		case c == ';':
			l.endSeg(";")
			l.i++
		case c == '&':
			switch {
			case next == '&':
				l.endSeg("&&")
				l.i += 2
			case l.opWord() && (strings.HasSuffix(l.word.String(), ">") || strings.HasSuffix(l.word.String(), "<")):
				l.add('&') // 2>&1, >&file
				l.i++
			case next == '>': // &>file always starts a word, as in the shell: "3&>f" is "3" and "&>f"
				l.endWord()
				l.start = l.i
				l.add('&')
				l.i++
			default:
				l.endSeg("&")
				l.i++
			}
		case c == '|':
			switch next {
			case '|':
				l.endSeg("||")
				l.i += 2
			case '&':
				l.endSeg("|")
				l.i += 2
			default:
				l.endSeg("|")
				l.i++
			}
		case c == '(' || c == ')':
			l.endSeg(string(c))
			l.i++
		case c == '<' && strings.HasPrefix(s[l.i:], "<<<"): // a here-string, not a heredoc
			l.redirStart()
			l.word.WriteString("<<<")
			l.inWord = true
			l.i += 3
		case c == '<' && next == '<':
			l.heredocStart()
		case c == '<' || c == '>':
			l.redirStart()
			l.add(c)
			l.i++
		default:
			l.add(c)
			l.i++
		}
	}
}

// ansiC reads $'…' at l.i into the word, decoding its backslash escapes as bash does.
func (l *lexer) ansiC() {
	s := l.s
	l.inWord = true
	j := l.i + 2
	for j < len(s) && s[j] != '\'' {
		if s[j] != '\\' || j+1 >= len(s) {
			l.word.WriteByte(s[j])
			j++
			continue
		}
		n := s[j+1]
		j += 2
		switch n {
		case 'n':
			l.word.WriteByte('\n')
		case 't':
			l.word.WriteByte('\t')
		case 'r':
			l.word.WriteByte('\r')
		case 'a':
			l.word.WriteByte('\a')
		case 'b':
			l.word.WriteByte('\b')
		case 'f':
			l.word.WriteByte('\f')
		case 'v':
			l.word.WriteByte('\v')
		case 'e', 'E':
			l.word.WriteByte(0x1b)
		case '\\', '\'', '"', '?':
			l.word.WriteByte(n)
		case 'c': // control character
			if j < len(s) {
				l.word.WriteByte(s[j] & 0x1f)
				j++
			}
		case 'x', 'u', 'U', '0', '1', '2', '3', '4', '5', '6', '7':
			base, most := 16, map[byte]int{'x': 2, 'u': 4, 'U': 8}[n]
			start := j
			if most == 0 {
				base, most, start = 8, 3, j-1
			}
			k := start
			for k < len(s) && k-start < most && strings.IndexByte("0123456789abcdefABCDEF"[:base+max(0, base-10)], s[k]) >= 0 {
				k++
			}
			if v, e := strconv.ParseUint(s[start:k], base, 32); e == nil && k > start {
				if n == 'u' || n == 'U' {
					l.word.WriteRune(rune(v))
				} else {
					l.word.WriteByte(byte(v))
				}
			} else {
				l.word.WriteByte('\\')
				l.word.WriteByte(n)
			}
			j = k
		default:
			l.word.WriteByte('\\')
			l.word.WriteByte(n)
		}
	}
	l.i = j + 1
}

// heredocStart reads "<<[-]WORD" and queues its body, which starts on the next line.
func (l *lexer) heredocStart() {
	s := l.s
	j := l.i + 2
	strip := j < len(s) && s[j] == '-'
	if strip {
		j++
	}
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	var delim strings.Builder
	for j < len(s) && !strings.ContainsRune(" \t\n;&|<>()", rune(s[j])) {
		if s[j] == '$' && j+1 < len(s) && s[j+1] == '\'' { // $'…' is decoded, as bash does: <<$'EOF' ends at EOF
			sub := &lexer{s: s, i: j}
			sub.ansiC()
			delim.WriteString(sub.word.String())
			j = sub.i
			continue
		}
		if s[j] == '$' && j+1 < len(s) && s[j+1] == '"' { // $"EOF" is "EOF"
			j++
			continue
		}
		if s[j] != '\'' && s[j] != '"' && s[j] != '\\' {
			delim.WriteByte(s[j])
		}
		j++
	}
	l.endWord()
	l.cur.words = append(l.cur.words, "<<"+delim.String())
	l.pending = append(l.pending, heredoc{idx: len(l.segs), delim: delim.String(), strip: strip})
	l.i = j
}

func (l *lexer) consumeHeredocs() {
	for _, h := range l.pending {
		var body []string
		for l.i < len(l.s) {
			end := strings.IndexByte(l.s[l.i:], '\n')
			line := l.s[l.i:]
			if end >= 0 {
				line = l.s[l.i : l.i+end]
				l.i += end + 1
			} else {
				l.i = len(l.s)
			}
			check := line
			if h.strip {
				check = strings.TrimLeft(line, "\t")
			}
			if check == h.delim {
				break
			}
			body = append(body, line)
		}
		if h.idx < len(l.segs) {
			l.segs[h.idx].stdin = append(l.segs[h.idx].stdin, strings.Join(body, "\n"))
		}
	}
	l.pending = nil
}

type redirect struct {
	op     string // ">", ">>", ">|", "&>", "<", "<<<", ...
	target string
}

func (r redirect) writes() bool {
	return strings.HasPrefix(r.op, ">") || strings.HasPrefix(r.op, "&>") || r.op == "<>" // <> opens for writing too
}

var redirWord = regexp.MustCompile(`(?s)^(?:[0-9]+|&)?(&>>|&>|>>|>\||>&|>|<<<|<<-?|<&|<>|<)(.*)$`)

// splitRedirects separates redirection operators and their targets from the arguments.
func splitRedirects(words []string) (args []string, redirs []redirect) {
	for i := 0; i < len(words); i++ {
		m := redirWord.FindStringSubmatch(words[i])
		if m == nil {
			args = append(args, words[i])
			continue
		}
		op, target := m[1], m[2]
		if target == "" && i+1 < len(words) {
			i++
			target = words[i]
		}
		if (op == ">&" || op == "<&") && (target == "-" || strings.Trim(target, "0123456789") == "") {
			continue // fd duplication such as 2>&1
		}
		redirs = append(redirs, redirect{op: op, target: target})
	}
	return args, redirs
}
