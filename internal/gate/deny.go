package gate

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The gate's modes. In denylist mode the daemon answers a gate dialog itself, with AllowOnce,
// unless some part of the command matches the denylist; ask-all hands every one to the
// supervisor.
const (
	ModeDenylist = "denylist"
	ModeAskAll   = "ask-all"
)

// DenyFile is the per-repo list of extra patterns, relative to the worker's dir: one regular
// expression per line, # starts a comment.
const DenyFile = ".pi-sup/deny"

// Denylist decides which gate commands still need the supervisor. Its zero value checks the
// built-in rules only, with no worker dir: every path then counts as outside.
type Denylist struct {
	Dir   string           // the worker's dir: cd and write targets must stay in it
	Extra []*regexp.Regexp // --deny and .pi-sup/deny patterns, matched against each part's text
}

// Check returns why the command needs a dialog, or "" when it may run without one. Each part of
// a chained command is checked on its own; one match is enough.
func (dl Denylist) Check(command string) string {
	return dl.check(command, 0)
}

// maxDepth bounds how far Check follows $(...), eval and sh -c into the commands they run.
const maxDepth = 4

func (dl Denylist) check(command string, depth int) string {
	if depth > maxDepth {
		return "hard to judge: commands nested too deep"
	}
	cwd := dl.Dir
	vars := map[string]string{} // NAME=literal set earlier in this command
	for _, p := range Split(command) {
		p.Words = expandVars(p.Words, vars)
		for _, re := range dl.Extra {
			if re.MatchString(p.Text) {
				return fmt.Sprintf("matches --deny %q", re.String())
			}
		}
		if why := dl.checkPart(p, &cwd, depth); why != "" {
			return why
		}
		noteAssignments(p.Words, vars)
	}
	return ""
}

var assignRe = regexp.MustCompile(`^([A-Za-z_]\w*)=(.*)$`)

// noteAssignments records the plain assignments of a part (B=/tmp/x, export B=/tmp/x) so later
// parts read $B as its value. A value that is itself computed is forgotten, not guessed.
func noteAssignments(words []string, vars map[string]string) {
	if len(words) > 0 && (words[0] == "export" || words[0] == "local" || words[0] == "readonly") {
		words = words[1:]
	}
	for _, w := range words {
		m := assignRe.FindStringSubmatch(w)
		if m == nil {
			return // a command follows: VAR=x cmd sets VAR for cmd only
		}
		if strings.ContainsAny(m[2], "$`") {
			delete(vars, m[1])
		} else {
			vars[m[1]] = m[2]
		}
	}
}

func expandVars(words []string, vars map[string]string) []string {
	if len(vars) == 0 {
		return words
	}
	out := make([]string, len(words))
	for i, w := range words {
		for name, v := range vars {
			w = strings.ReplaceAll(w, "${"+name+"}", v)
			w = regexp.MustCompile(`\$`+name+`\b`).ReplaceAllLiteralString(w, v)
		}
		out[i] = w
	}
	return out
}

// Part is one simple command of a chain: the text between two separators, and its words with
// quotes removed. Redirection operators are words of their own, flagged in Ops.
type Part struct {
	Text  string
	Words []string
	Ops   map[int]bool // indexes into Words that are redirection operators, not quoted text
	Inner []string     // the commands inside $(...), backticks, <(...) and >(...), checked like any other
	Piped bool         // this part reads the previous part's output through |
	Stdin []string     // heredoc bodies this part reads, which a shell or interpreter would run
	Alt   bool         // follows ||: it runs only when the part before failed
	Odd   string       // shell syntax pi-sup does not model; the command asks instead
}

// Split breaks a command into parts on &&, ||, ;, |, & and newlines, never inside single or
// double quotes or a heredoc body.
func Split(command string) []Part {
	var (
		parts   []Part
		cur     Part
		word    strings.Builder
		inWord  bool
		text    strings.Builder
		piped   bool
		heredoc []heredocAt // heredocs whose bodies start at the next newline
		alt     bool        // the next part follows ||
		odd     string      // the first unmodelled syntax seen
		casePat bool        // inside case ... in, before a pattern's )
	)
	strange := func(why string) {
		if odd == "" {
			odd = why
		}
	}
	var (
		rs = []rune(command)
	)
	endWord := func(op bool) {
		if !inWord {
			return
		}
		if op {
			if cur.Ops == nil {
				cur.Ops = map[int]bool{}
			}
			cur.Ops[len(cur.Words)] = true
		}
		cur.Words = append(cur.Words, word.String())
		word.Reset()
		inWord = false
		// "case WORD in" and "esac" are not commands; the patterns between "in" and ")" are not
		// either. What runs is the text after each pattern.
		w := cur.Words
		if !op && (len(w) == 3 && w[0] == "case" && w[2] == "in" || len(w) == 1 && w[0] == "esac") {
			casePat = w[0] == "case"
			cur.Words, cur.Ops = nil, nil
			text.Reset()
		}
	}
	endPart := func(nextPiped bool) {
		endWord(false)
		cur.Text = strings.TrimSpace(text.String())
		if cur.Text == "" {
			// "a |\n b" and "a | (b)" still pipe into b.
			piped = piped || nextPiped
			cur = Part{Inner: cur.Inner}
			return
		}
		cur.Piped, cur.Alt = piped, alt
		parts = append(parts, cur)
		cur, piped, alt = Part{}, nextPiped, false
		text.Reset()
	}
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch {
		case c == '\\' && i+1 < len(rs):
			if next != '\n' { // a backslash-newline joins lines
				word.WriteRune(next)
				inWord = true
			}
			text.WriteRune(c)
			text.WriteRune(next)
			i++
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if q := string(rs[i+1 : min(j, len(rs))]); len(cur.Words) == 0 && strings.Contains(word.String(), "=") && strings.ContainsAny(q, "$`") {
				strange("a variable that holds command text")
			}
			word.WriteString(string(rs[i+1 : min(j, len(rs))]))
			inWord = true
			text.WriteString(string(rs[i:min(j+1, len(rs))]))
			i = j
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) {
					word.WriteRune(rs[j+1])
					j += 2
					continue
				}
				if rs[j] == '$' && j+2 < len(rs) && rs[j+1] == '(' && rs[j+2] == '(' {
					inner, end := substitution(rs, j)
					cur.Inner = append(cur.Inner, substitutions(inner)...)
					word.WriteString(string(rs[j : end+1]))
					j = end + 1
					continue
				}
				if rs[j] == '`' || (rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(') {
					inner, end := substitution(rs, j)
					if why := oddInner(inner); why != "" {
						strange(why)
					}
					cur.Inner = append(cur.Inner, inner)
					word.WriteString(string(rs[j : end+1]))
					j = end + 1
					continue
				}
				word.WriteRune(rs[j])
				j++
			}
			inWord = true
			text.WriteString(string(rs[i:min(j+1, len(rs))]))
			i = j
		case c == '$' && next == '\'':
			strange("ANSI-C quoting $'...'")
			word.WriteRune(c)
			inWord = true
			text.WriteRune(c)
		case c == '(' && next == '(':
			strange("arithmetic (( ))")
			endPart(false)
		case c == '{' && !strings.HasSuffix(word.String(), "$") && braceExpansion(rs, i):
			strange("brace expansion {a,b}")
			word.WriteRune(c)
			inWord = true
			text.WriteRune(c)
		case c == '$' && next == '(' && i+2 < len(rs) && rs[i+2] == '(':
			// $(( )) is arithmetic: only a $(...) inside it runs.
			inner, end := substitution(rs, i)
			cur.Inner = append(cur.Inner, substitutions(inner)...)
			word.WriteString(string(rs[i : end+1]))
			inWord = true
			text.WriteString(string(rs[i : end+1]))
			i = end
		case c == '`' || ((c == '$' || c == '<' || c == '>') && next == '('):
			inner, end := substitution(rs, i)
			if why := oddInner(inner); why != "" {
				strange(why)
			}
			cur.Inner = append(cur.Inner, inner)
			word.WriteString(string(rs[i : end+1]))
			inWord = true
			text.WriteString(string(rs[i : end+1]))
			i = end
		case c == '\n':
			endPart(false)
			// A heredoc body is input, not a command line: it is kept with the part that reads
			// it, and an unquoted body's substitutions run, so they are checked too.
			for _, h := range heredoc {
				var body []string
				for i+1 < len(rs) {
					end := i + 1
					for end < len(rs) && rs[end] != '\n' {
						end++
					}
					line := string(rs[i+1 : end])
					i = end
					if strings.TrimLeft(line, "\t") == h.delim {
						break
					}
					body = append(body, line)
				}
				if h.owner < len(parts) {
					text := strings.Join(body, "\n")
					parts[h.owner].Stdin = append(parts[h.owner].Stdin, text)
					if !h.quoted {
						parts[h.owner].Inner = append(parts[h.owner].Inner, substitutions(text)...)
					}
				}
			}
			heredoc = nil
		case c == ';':
			endPart(false)
			if next == ';' || next == '&' { // ;; ;& ;;& end a case branch
				for i+1 < len(rs) && (rs[i+1] == ';' || rs[i+1] == '&') {
					i++
				}
				casePat = true
			}
		case c == '#' && !inWord:
			// A comment runs to the end of the line; a quote in it opens nothing.
			for i+1 < len(rs) && rs[i+1] != '\n' {
				i++
			}
		case casePat && (c == '(' || c == ')' || c == '|'):
			// a case pattern: (a|b) ... drop it; the branch's command follows the )
			endWord(false)
			if c == ')' {
				casePat = false
				cur.Words, cur.Ops = nil, nil
				text.Reset()
			}
		case c == '(' || c == ')':
			endPart(false) // subshells and groups: what is inside is a command
		case c == '|' && next == '&':
			i++
			endPart(true)
		case c == '|':
			if next == '|' {
				i++
				endPart(false)
				alt = true
			} else {
				endPart(true)
			}
		case c == '&' && next == '&':
			i++
			endPart(false)
		case c == '&' && next == '>':
			// &> and &>> redirect both streams.
			endWord(false)
			op := "&>"
			i++
			if i+1 < len(rs) && rs[i+1] == '>' {
				op += ">"
				i++
			}
			word.WriteString(op)
			inWord = true
			endWord(true)
			text.WriteString(op)
		case c == '&':
			endPart(false) // a background job is a part of its own
		case c == '<' || c == '>':
			// A redirection operator, with an fd number written right before it (2>).
			fd := ""
			if inWord && isDigits(word.String()) {
				fd = word.String()
				word.Reset()
				inWord = false
			} else {
				endWord(false)
			}
			op := fd + string(c)
			// >>, >|, >&, <<, <<<, <<-, <>, <&
			for i+1 < len(rs) {
				n := rs[i+1]
				if n == c || n == '&' || c == '>' && n == '|' || c == '<' && n == '>' || n == '-' && strings.HasSuffix(op, "<<") {
					op += string(n)
					i++
					continue
				}
				break
			}
			word.WriteString(op)
			inWord = true
			endWord(true)
			text.WriteString(op[len(fd):]) // the fd is already in the text
			if (strings.HasSuffix(op, "<<") || strings.HasSuffix(op, "<<-")) && !strings.Contains(op, "<<<") {
				// The next word is the heredoc delimiter, quoted or not.
				j := i + 1
				for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
					j++
				}
				k := j
				for k < len(rs) && !strings.ContainsRune(" \t\n;&|<>", rs[k]) {
					k++
				}
				raw := string(rs[j:k])
				if delim := strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(raw); delim != "" {
					heredoc = append(heredoc, heredocAt{delim: delim, quoted: delim != raw, owner: len(parts)})
				}
			}
		case c == ' ' || c == '\t' || c == '\r':
			endWord(false)
			text.WriteRune(c)
		default:
			word.WriteRune(c)
			inWord = true
			text.WriteRune(c)
		}
	}
	endPart(false)
	if odd != "" {
		if len(parts) == 0 {
			parts = []Part{{Text: strings.TrimSpace(command)}}
		}
		parts[0].Odd = odd
	}
	return parts
}

// braceExpansion reports whether the { at rs[i] opens a brace expansion: {a,b} or {1..3} within
// one word.
func braceExpansion(rs []rune, i int) bool {
	for j := i + 1; j < len(rs); j++ {
		switch rs[j] {
		case '}':
			body := string(rs[i+1 : j])
			return strings.Contains(body, ",") || strings.Contains(body, "..")
		case ' ', '\t', '\n', ';', '|', '&', '<', '>', '(', ')':
			return false
		}
	}
	return false
}

var heredocOpen = regexp.MustCompile(`<<-?\s*['"\\]?(\w+)`)

// oddInner says why a substitution's text cannot be trusted to end where it seems to: a case
// pattern or a comment can hold the ) that closes it early, and so can a heredoc body when the
// delimiter line is not inside.
func oddInner(inner string) string {
	if m := heredocOpen.FindStringSubmatch(inner); m != nil {
		// $(cat <<'EOF' ... EOF): the body is text, and a # heading in it is not a comment.
		lines := strings.Split(inner, "\n")
		end := slices.IndexFunc(lines, func(l string) bool { return strings.TrimLeft(l, "\t") == m[1] })
		if end < 0 {
			return "a heredoc inside $(...) that does not end there"
		}
		inner = lines[0] + "\n" + strings.Join(lines[end+1:], "\n")
	}
	if oddInnerRe.MatchString(inner) {
		return "case or a comment inside $(...)"
	}
	return ""
}

var oddInnerRe = regexp.MustCompile(`(^|[\s;(])(case|#)`)

type heredocAt struct {
	delim  string
	quoted bool // <<'EOF': the body is taken literally
	owner  int  // index the reading part gets in parts
}

// substitutions returns the commands inside every $(...) and backtick substitution in text.
func substitutions(text string) []string {
	var out []string
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		switch {
		case rs[i] == '\\':
			i++
		case rs[i] == '`' || rs[i] == '$' && i+1 < len(rs) && rs[i+1] == '(':
			inner, end := substitution(rs, i)
			out = append(out, inner)
			i = end
		}
	}
	return out
}

// substitution reads the $(...), <(...), >(...) or backtick substitution that starts at rs[i]:
// the command inside, and the index of its closing character (the last one, if unclosed).
func substitution(rs []rune, i int) (string, int) {
	if rs[i] == '`' {
		j := i + 1
		for ; j < len(rs) && rs[j] != '`'; j++ {
			if rs[j] == '\\' {
				j++
			}
		}
		j = min(j, len(rs)-1)
		return string(rs[i+1 : max(j, i+1)]), j
	}
	depth := 0
	for j := i + 1; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '\'':
			for j++; j < len(rs) && rs[j] != '\''; j++ {
			}
		case '"':
			for j++; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' {
					j++
				}
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return string(rs[i+2 : j]), j
			}
		}
	}
	return string(rs[min(i+2, len(rs)):]), len(rs) - 1
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// checkPart applies the built-in rules to one part. cwd follows cd from part to part.
func (dl Denylist) checkPart(p Part, cwd *string, depth int) string {
	if p.Odd != "" {
		return string(HardToJudge) + ": " + p.Odd
	}
	for _, in := range p.Inner {
		if why := dl.check(in, depth+1); why != "" {
			return why
		}
	}
	// Redirection targets first: they leave the argument list.
	var args, hereStrings []string
	stdinFrom := ""
	for i := 0; i < len(p.Words); i++ {
		w := p.Words[i]
		if !p.Ops[i] {
			args = append(args, w)
			continue
		}
		if i+1 >= len(p.Words) {
			break
		}
		target := p.Words[i+1]
		i++
		switch {
		case strings.Contains(w, "<<<"):
			hereStrings = append(hereStrings, target)
			continue
		case strings.Contains(w, "<<"):
			continue // heredoc delimiter
		case strings.HasSuffix(w, "&") && (isDigits(target) || target == "-"):
			continue // 2>&1
		case strings.Contains(w, "<") && !strings.Contains(w, ">"):
			if secret(target) {
				return string(ReadsSecrets) + ": " + target
			}
			stdinFrom = target
			continue
		}
		if dl.outside(target, *cwd) {
			return fmt.Sprintf("%s: > %s", WritesOutside, target)
		}
	}
	keys := keyPaths(args)
	for i, a := range args {
		if secret(a) && !keys[i] {
			return string(ReadsSecrets) + ": " + a
		}
	}
	first := ""
	if len(args) > 0 {
		first = filepath.Base(args[0])
	}
	args, viaXargs, why := stripPrefixes(args)
	if why != "" {
		return string(HardToJudge) + ": " + why
	}
	if len(args) == 0 {
		if first == "env" {
			return string(ReadsSecrets) + ": env prints the environment"
		}
		return ""
	}
	c := call{name: filepath.Base(args[0]), args: args[1:], piped: p.Piped, dl: dl, cwd: *cwd}
	if computed(args[0]) {
		return string(HardToJudge) + ": the command name is computed"
	}
	sub := c.subcommand()
	if computed(sub) {
		return string(HardToJudge) + ": the subcommand is computed"
	}
	if viaXargs && (isShell(c.name) || c.name == "eval" || sub == "" && hasSubcommands(c.name)) {
		return string(HardToJudge) + ": xargs builds the command from its input"
	}
	if runsStdin(c) || isShell(c.name) || c.name == "source" || c.name == "." {
		// What a shell runs from stdin or a file it cannot see: a here-string or heredoc fed to
		// a shell is checked as shell (one fed to python is python, not shell); a process
		// substitution or /dev/stdin is code pi-sup never reads.
		var bodies []string
		if isShell(c.name) || c.name == "source" || c.name == "." {
			bodies = append(p.Stdin, hereStrings...)
		}
		for _, body := range bodies {
			if why := dl.check(body, depth+1); why != "" {
				return why
			}
		}
		script := ""
		if ops := shellOperands(c.args); len(ops) > 0 {
			script = ops[0]
		}
		for _, src := range []string{stdinFrom, script} {
			if strings.HasPrefix(src, "<(") || strings.HasPrefix(src, "/dev/stdin") || strings.HasPrefix(src, "/dev/fd/") {
				return string(HardToJudge) + ": runs code from " + src
			}
		}
	}
	switch {
	case c.name == "cd" || c.name == "pushd":
		// cd alone changes nothing; it moves where later relative writes land. After || it
		// may not have run, so where things land is unknown.
		target := "~"
		if len(c.args) > 0 {
			target = c.args[len(c.args)-1]
		}
		*cwd = ""
		if !p.Alt && !strings.ContainsAny(target, "$`") && target != "-" {
			*cwd = resolve(target, c.cwd)
		}
		return ""
	case c.name == "eval":
		return dl.inner(strings.Join(c.args, " "), depth)
	case c.name == "trap" && len(c.args) > 0:
		return dl.inner(c.args[0], depth)
	case c.name == "function" || c.name == "coproc":
		// function f { ...; } and coproc [NAME] { ...; } wrap a command: what follows { is it.
		body := c.args
		if i := slices.Index(body, "{"); i >= 0 {
			body = body[i+1:]
		} else if c.name == "function" && len(body) > 0 {
			body = body[1:]
		}
		return dl.checkWords(body, p, *cwd, depth)
	case c.name == "watch":
		return dl.inner(strings.Join(skipValued(c.args, "-n", "--interval", "-d", "--differences"), " "), depth)
	case isShell(c.name) && flag(c.args, "c"):
		if ops := shellOperands(c.args); len(ops) > 0 {
			return dl.inner(ops[0], depth)
		}
		return ""
	case runner(c) >= 0:
		return dl.checkWords(c.args[runner(c):], p, *cwd, depth)
	case c.name == "git" && (sub == "submodule" || sub == "bisect"):
		// git submodule foreach CMD, git bisect run CMD
		_, r := gitSub(c.args)
		for i, a := range r {
			if a == "foreach" || a == "run" {
				return dl.inner(strings.Join(nonFlags(r[i+1:]), " "), depth)
			}
		}
	case c.name == "git" && sub == "rebase":
		_, r := gitSub(c.args)
		for _, cmd := range flagValue(r, "-x", "--exec") {
			if why := dl.inner(cmd, depth); why != "" {
				return why
			}
		}
	case c.name == "find":
		// -exec and friends run a command per file: check it as one.
		for i := 0; i < len(c.args); i++ {
			if !contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, c.args[i]) {
				continue
			}
			j := i + 1
			for j < len(c.args) && c.args[j] != ";" && c.args[j] != "+" {
				j++
			}
			if why := dl.checkWords(c.args[i+1:j], p, *cwd, depth); why != "" {
				return why
			}
			i = j
		}
	}
	for _, r := range Rules {
		if r.Match(c) {
			return string(r.Category) + ": " + r.Name
		}
	}
	return ""
}

var safeGitConfig = regexp.MustCompile(`(?i)^(color\.[\w.]+|user\.(name|email)|core\.quotepath|advice\.\w+|safe\.directory|init\.defaultbranch|log\.\w+|diff\.(noprefix|renames)|commit\.gpgsign|tag\.gpgsign)=`)

// keyPaths marks the words that hand ssh a key or config file to use: ssh -i KEY, -F CONFIG,
// -o IdentityFile=KEY (and scp, sftp, rsync), and GIT_SSH_COMMAND="ssh -i KEY". The tool reads
// the key to log in; nothing prints it. cat ~/.ssh/id_rsa still asks.
func keyPaths(args []string) map[int]bool {
	marks := map[int]bool{}
	sshAt := -1
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "GIT_SSH_COMMAND="); ok && sshUsesOnly(strings.Fields(v)) {
			marks[i] = true
		}
		if sshAt < 0 && contains([]string{"ssh", "scp", "sftp", "rsync"}, filepath.Base(a)) && !strings.Contains(a, "=") {
			sshAt = i
			continue
		}
		if sshAt < 0 {
			continue
		}
		prev := args[i-1]
		switch {
		case (prev == "-i" || prev == "-F") && i-1 > sshAt:
			marks[i] = true
		case prev == "-o" && sshOption.MatchString(a):
			marks[i] = true
		case len(a) > 2 && (strings.HasPrefix(a, "-i") || strings.HasPrefix(a, "-F")) && !strings.HasPrefix(a, "--"):
			marks[i] = true
		case strings.HasPrefix(a, "-oIdentityFile=") || strings.HasPrefix(a, "-oCertificateFile="):
			marks[i] = true
		}
	}
	return marks
}

var sshOption = regexp.MustCompile(`(?i)^(IdentityFile|CertificateFile|UserKnownHostsFile|IdentityAgent|ControlPath)=`)

// sshUsesOnly reports whether words are an ssh command whose secret paths are only key options.
func sshUsesOnly(words []string) bool {
	if len(words) == 0 || filepath.Base(words[0]) != "ssh" {
		return false
	}
	keys := keyPaths(words)
	for i, w := range words {
		if secret(w) && !keys[i] {
			return false
		}
	}
	return true
}

// checkWords checks a command given as words already unquoted (uv run python -c "CODE"): joining
// and re-reading them would read CODE as shell.
func (dl Denylist) checkWords(words []string, p Part, cwd string, depth int) string {
	if depth+1 > maxDepth {
		return string(HardToJudge) + ": commands nested too deep"
	}
	return dl.checkPart(Part{Text: strings.Join(words, " "), Words: words, Piped: p.Piped}, &cwd, depth+1)
}

var positional = regexp.MustCompile(`\$(\d|@|\*|#|\{\d\})`)

// shellOperands returns a shell's operands: its words after the options, -o NAME and the like
// taking a value.
func shellOperands(args []string) []string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return args[i+1:]
		case a == "-o" || a == "+o" || a == "-O" || a == "+O" || a == "--rcfile" || a == "--init-file":
			i++
		case strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+"):
		default:
			return args[i:]
		}
	}
	return nil
}

// skipValued drops options (and the value after those named) from the front of args.
func skipValued(args []string, valued ...string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		f := args[0]
		args = args[1:]
		if contains(valued, f) && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

// runner returns where the command starts in the args of a tool that runs another command
// (uv run, pnpm exec, npm exec, yarn exec, bundle exec, poetry run), or -1.
func runner(c call) int {
	verbs := map[string][]string{"uv": {"run"}, "pnpm": {"exec"}, "npm": {"exec"}, "yarn": {"exec"}, "bundle": {"exec"}, "poetry": {"run"}, "pipenv": {"run"}, "mise": {"exec", "x"}}
	valued := []string{"--with", "--python", "-p", "--project", "--directory", "--package", "--extra", "--group", "--index", "--env-file", "-C", "--dir", "--filter", "-F", "--workspace", "-w"}
	vs, ok := verbs[c.name]
	if !ok {
		return -1
	}
	for i, a := range c.args {
		if contains(vs, a) {
			rest := skipValued(c.args[i+1:], valued...)
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			return len(c.args) - len(rest)
		}
		if !strings.HasPrefix(a, "-") {
			return -1
		}
	}
	return -1
}

// inner checks the command text that eval or sh -c runs. Text that is still computed when it
// runs ($X, $(...)) cannot be read ahead of time.
func (dl Denylist) inner(command string, depth int) string {
	// $1 and "$@" are the arguments sh -c is handed (find -exec sh -c '... "$1"' _ {}): data,
	// judged where they land like any other word.
	if strings.ContainsAny(positional.ReplaceAllString(command, ""), "$`") {
		return string(HardToJudge) + ": runs computed text"
	}
	return dl.check(command, depth+1)
}

// outside reports whether a path lands outside the worker's dir, the system temp dir and /dev.
// A path pi-sup cannot resolve ($X, a relative path after cd $X) counts as outside.
func (dl Denylist) outside(target, cwd string) bool {
	home, _ := os.UserHomeDir()
	target = strings.NewReplacer("${TMPDIR}", os.TempDir(), "$TMPDIR", os.TempDir(), "${HOME}", home, "$HOME", home, "${PWD}", cwd, "$PWD", cwd).Replace(target)
	if target == "-" || strings.Contains(target, "`") {
		return true
	}
	if i := strings.Index(target, "$"); i >= 0 {
		// /tmp/pib/n$n: the computed part is below a known directory, so judge that directory.
		j := strings.LastIndex(target[:i], "/")
		if j <= 0 {
			return true
		}
		target = target[:j]
	}
	p := resolve(target, cwd)
	if devStream.MatchString(filepath.ToSlash(p)) {
		return false
	}
	roots := []string{os.TempDir(), "/tmp", "/private/tmp", "/var/tmp"}
	if dl.Dir != "" {
		roots = append(roots, dl.Dir)
	}
	for _, r := range roots {
		if inside(r, p) {
			return false
		}
	}
	return true
}

var devStream = regexp.MustCompile(`^/dev/(null|stdout|stderr|stdin|tty|fd/\d+)$`)

// resolve turns a shell path into an absolute, clean one: ~ is home, a relative path starts at
// cwd. It returns "" for what it cannot place (~user, or a relative path with no cwd).
func resolve(p, cwd string) string {
	if strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return "" // ~user
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		p = home + p[1:]
	}
	if strings.HasPrefix(p, "/") {
		// The command line is a POSIX shell's: /etc is rooted even where Go's filepath (Windows)
		// would call it relative.
		return filepath.Clean(p)
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return "" // no worker dir: nothing relative is known to be inside
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// inside reports whether p is root or below it, compared as written and with symlinks resolved
// (macOS's /tmp is /private/tmp). A path that does not exist yet resolves through its parent.
func inside(root, p string) bool {
	if root == "" || p == "" {
		return false
	}
	if within(filepath.Clean(root), p) {
		return true
	}
	return within(realpath(root), realpath(p))
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// realpath resolves symlinks in the longest prefix of p that exists.
func realpath(p string) string {
	tail := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, tail)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}

var (
	secretRe    = regexp.MustCompile(`(?i)(^|[/:=])\.env([.\w-]*)$|(^|[/:=])\.env[.\w-]*/|(^|[/:=~])(\.ssh|\.aws|\.gnupg|\.kube)(/|$)|(^|[/:=])(\.netrc|\.git-credentials|\.npmrc|\.pypirc)$|\.config/gh/hosts\.yml$|\.docker/config\.json$|\.pem$|\.keychain(-db)?$|(^|/)Keychains(/|$)`)
	secretNames = []string{".env", ".ssh", ".aws", ".gnupg", ".kube", ".netrc", ".git-credentials", ".npmrc", ".pypirc"}
	exampleRe   = regexp.MustCompile(`(?i)\.(example|sample|template|dist)$`)
)

// secret reports whether a word names a file of credentials. .env.example and the like are not.
func secret(w string) bool {
	w = strings.TrimLeft(w, "<>&0123456789")
	// A quoted Windows path keeps its backslashes: 'C:\Users\me\.ssh\id_rsa'.
	w = strings.ReplaceAll(w, `\`, "/")
	if exampleRe.MatchString(w) {
		return false
	}
	if secretRe.MatchString(w) {
		return true
	}
	// A glob that would expand to one: cat .env*, cat ~/.s?h/id_rsa
	if strings.ContainsAny(w, "*?[") {
		for _, seg := range strings.Split(w, "/") {
			for _, n := range secretNames {
				// A glob only matches a dotfile when it starts with the dot itself.
				if ok, _ := filepath.Match(seg, n); ok && strings.HasPrefix(seg, ".") && strings.ContainsAny(seg, "*?[") {
					return true
				}
			}
		}
	}
	return false
}

// wrappers run the command that follows them. Each maps to its options that take a value in
// the next word, so "nice -n 5 git push" is git push.
var wrappers = map[string][]string{
	"env":        {"-u", "--unset", "-C", "--chdir", "-P"},
	"command":    nil,
	"builtin":    nil,
	"nohup":      nil,
	"exec":       {"-a"},
	"time":       {"-o", "-f", "--output", "--format"},
	"nice":       {"-n", "--adjustment"},
	"timeout":    {"-s", "--signal", "-k", "--kill-after"},
	"xargs":      {"-I", "-J", "-R", "-S", "-n", "-P", "-L", "-d", "-E", "-s", "-a", "--max-args", "--max-procs", "--delimiter", "--arg-file", "--max-lines", "--max-chars", "--eof"},
	"stdbuf":     {"-i", "-o", "-e", "--input", "--output", "--error"},
	"caffeinate": {"-t", "-w"},
	"ionice":     {"-c", "-n", "-p", "--class", "--classdata", "--pid"},
	"setsid":     nil,
	"unbuffer":   nil,
	"xcrun":      {"--sdk", "--toolchain"},
	"arch":       {"-arch", "-e"},
	"flock":      {"-w", "--wait", "--timeout", "-E", "--conflict-exit-code"},
	"!":          nil, "{": nil, "if": nil, "then": nil, "else": nil, "elif": nil,
	"while": nil, "until": nil, "do": nil,
}

// stripPrefixes drops VAR=value assignments, shell keywords and wrappers (with their options)
// from the front of a command, leaving the command that runs. It says why when it cannot.
func stripPrefixes(args []string) (rest []string, viaXargs bool, why string) {
	for len(args) > 0 {
		a := args[0]
		name := filepath.Base(a)
		if strings.Contains(a, "=") && !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "=") {
			args = args[1:]
			continue
		}
		valued, ok := wrappers[name]
		if !ok {
			return args, viaXargs, ""
		}
		viaXargs = viaXargs || name == "xargs"
		args = args[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
			f := args[0]
			if name == "env" && (f == "-S" || strings.HasPrefix(f, "--split-string") || strings.HasPrefix(f, "-S")) {
				return nil, false, "env -S splits a string into a command"
			}
			args = args[1:]
			if f == "--" {
				break
			}
			if contains(valued, f) && len(args) > 0 {
				args = args[1:]
			}
			if name == "flock" && (f == "-c" || f == "--command") {
				return nil, false, "flock -c runs a string"
			}
		}
		if name == "flock" && len(args) > 0 {
			args = args[1:] // the lock file
		}
		if name == "env" {
			for len(args) > 0 && strings.Contains(args[0], "=") {
				args = args[1:]
			}
		}
		if name == "timeout" && len(args) > 0 {
			args = args[1:] // the duration
		}
	}
	return args, viaXargs, ""
}

// computed reports whether a word is only known when the shell expands it.
func computed(w string) bool {
	if w == "[" || w == "[[" {
		return false // test
	}
	return strings.ContainsAny(w, "$`*?") || strings.Contains(w, "[") && strings.Contains(w, "]")
}

func hasSubcommands(name string) bool {
	return contains([]string{"git", "gh", "brew", "npm", "pnpm", "yarn", "cargo", "go", "uv", "pipx", "defaults", "launchctl", "systemctl", "docker"}, name)
}

// subcommand returns the first operand of a command that has subcommands (git push, gh pr,
// brew install), or "".
func (c call) subcommand() string {
	switch c.name {
	case "git":
		s, _ := gitSub(c.args)
		return s
	case "gh":
		if a := ghArgs(c.args); len(a) > 0 {
			return a[0]
		}
	case "defaults":
		// defaults -currentHost write, defaults -host H write
		if a := skipValued(c.args, "-host"); len(a) > 0 {
			return a[0]
		}
	case "brew", "npm", "pnpm", "yarn", "cargo", "go", "uv", "pipx", "launchctl", "systemctl", "docker":
		for _, o := range nonFlags(c.args) {
			if !strings.HasPrefix(o, "+") { // cargo +nightly install
				return o
			}
		}
	}
	return ""
}

// runsStdin reports whether a command runs what it reads on stdin as code: a shell or an
// interpreter given no script, or given - or -s.
func runsStdin(c call) bool {
	ops := nonFlags(c.args)
	switch {
	case isShell(c.name):
		return len(ops) == 0 || flag(c.args, "s")
	case strings.HasPrefix(c.name, "python") || contains([]string{"node", "ruby", "perl", "php", "osascript"}, c.name):
		return len(ops) == 0 || ops[0] == "-" || contains(c.args, "-")
	}
	return false
}

func nonFlags(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

func isShell(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "csh", "tcsh":
		return true
	}
	return false
}

// flag reports whether args carry one of the long flags, or a short-flag cluster holding one of
// the letters (-rf has r and f).
func flag(args []string, letters string, long ...string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		for _, l := range long {
			if a == l || strings.HasPrefix(a, l+"=") {
				return true
			}
			// git and getopt_long accept a unique abbreviation: --har is --hard.
			if ab, _, _ := strings.Cut(a, "="); len(ab) >= 4 && strings.HasPrefix(ab, "--") && strings.HasPrefix(l, ab) {
				return true
			}
		}
		if letters != "" && len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters) {
			return true
		}
	}
	return false
}

// flagValue returns the value of -X/--request style flags: "-X POST", "-XPOST", "--request=POST".
func flagValue(args []string, short string, long ...string) []string {
	var out []string
	for i, a := range args {
		switch {
		case a == short || contains(long, a):
			if i+1 < len(args) {
				out = append(out, args[i+1])
			}
		case short != "" && len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a[1:], short[1:]):
			// -XPOST, or -X at the end of a cluster (-sX POST) or inside it (-sXPOST)
			k := strings.Index(a[1:], short[1:]) + 1 + len(short) - 1
			if k < len(a) {
				out = append(out, a[k:])
			} else if i+1 < len(args) {
				out = append(out, args[i+1])
			}
		default:
			for _, l := range long {
				if strings.HasPrefix(a, l+"=") {
					out = append(out, a[len(l)+1:])
				}
			}
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// gitSub returns git's subcommand and its arguments, past global options such as -C DIR.
func gitSub(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-c":
			// -c alias.p=push or core.pager=CMD would change what git runs; plain settings pass.
			if i+1 < len(args) && !safeGitConfig.MatchString(args[i+1]) {
				return "?", nil
			}
			i++
		case strings.HasPrefix(a, "--config-env") || strings.HasPrefix(a, "--exec-path="):
			return "?", nil
		case contains([]string{"-C", "--git-dir", "--work-tree", "--namespace", "--attr-source", "--super-prefix"}, a):
			i++
		case strings.Contains(a, "="), contains([]string{"--bare", "--no-pager", "-p", "--paginate", "-P", "--no-replace-objects",
			"--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-optional-locks", "--no-lazy-fetch", "--no-advice"}, a):
		case strings.HasPrefix(a, "-"):
			return "?", nil // an option pi-sup does not know: it may take the next word
		default:
			return a, args[i+1:]
		}
	}
	return "", nil
}

// Category is why a rule asks. Every rule names one, and a dialog's deny_rule starts with it.
type Category string

const (
	DestroysWork  Category = "destroys work"
	LeavesMachine Category = "leaves the machine"
	ChangesSystem Category = "changes the system"
	Installs      Category = "installs software"
	ReadsSecrets  Category = "reads a secret"
	WritesOutside Category = "writes outside the repo"
	HardToJudge   Category = "hard to judge"
)

// Rule is one entry of the built-in denylist.
type Rule struct {
	Category Category
	Name     string
	Match    func(c call) bool
}

// call is one simple command: its name (path stripped), its arguments, and where it runs.
type call struct {
	name  string
	args  []string
	piped bool // reads the previous part's output
	dl    Denylist
	cwd   string
}

// sub returns git's subcommand and its arguments when c is git, else "".
func (c call) sub() (string, []string) {
	if c.name != "git" {
		return "", nil
	}
	return gitSub(c.args)
}

// Rules is the built-in denylist: only what cannot be undone from the repo, leaves the machine,
// or changes it outside the repo. Redirections, secret paths and nested commands are checked by
// Check itself, under the same categories. Order only decides which reason is shown.
var Rules = []Rule{
	{DestroysWork, "rm -r of the repo, its .git, or outside it", func(c call) bool {
		if c.name != "rm" || !flag(c.args, "rR", "--recursive") {
			return false
		}
		targets := nonFlags(c.args)
		if len(targets) == 0 {
			return true // from xargs or a glob pi-sup cannot see
		}
		for _, t := range targets {
			p := resolve(t, c.cwd)
			if c.dl.outside(t, c.cwd) || filepath.Base(p) == ".git" || c.dl.Dir != "" && inside(p, c.dl.Dir) {
				return true
			}
		}
		return false
	}},
	{DestroysWork, "git push --force", func(c call) bool {
		s, r := c.sub()
		return s == "push" && (flag(r, "f", "--force", "--force-with-lease", "--mirror", "--delete") || anyPrefix(r, "+"))
	}},
	{DestroysWork, "git reset --hard", func(c call) bool {
		s, r := c.sub()
		return s == "reset" && flag(r, "", "--hard")
	}},
	{DestroysWork, "git clean", func(c call) bool { s, _ := c.sub(); return s == "clean" }},
	{DestroysWork, "git filter-branch, filter-repo", func(c call) bool {
		s, _ := c.sub()
		return c.name == "git-filter-repo" || s == "filter-branch" || s == "filter-repo"
	}},

	{LeavesMachine, "git push to the default branch", func(c call) bool {
		s, r := c.sub()
		if s != "push" {
			return false
		}
		if flag(r, "", "--all", "--branches") {
			return true
		}
		ops := nonFlags(skipValued(r, "-o", "--push-option", "--repo", "--receive-pack", "--exec"))
		var dsts []string
		if len(ops) < 2 {
			dsts = []string{"HEAD"} // git push [remote]: the current branch
		}
		for _, ref := range ops[min(1, len(ops)):] {
			ref = strings.TrimPrefix(ref, "+")
			if _, dst, ok := strings.Cut(ref, ":"); ok {
				ref = dst
			}
			dsts = append(dsts, ref)
		}
		repo := gitRepo(c.cwd)
		for _, d := range dsts {
			if d == "HEAD" || d == "@" || d == "" {
				d = repo.branch
			}
			d = strings.TrimPrefix(d, "refs/heads/")
			if d == "" || contains(repo.defaults, d) {
				return true // an unknown current branch counts as the default one
			}
		}
		return false
	}},
	{LeavesMachine, "gh pr merge, gh release, gh repo delete or transfer, gh api DELETE", func(c call) bool {
		if c.name != "gh" {
			return false
		}
		a := ghArgs(c.args)
		if len(a) < 2 {
			return false
		}
		switch a[0] {
		case "pr":
			return a[1] == "merge"
		case "release":
			return contains([]string{"create", "delete", "edit", "upload", "delete-asset"}, a[1])
		case "repo":
			return contains([]string{"delete", "archive", "transfer", "rename"}, a[1]) || a[1] == "edit" && flag(a, "", "--visibility")
		case "api":
			for _, m := range flagValue(a[1:], "-X", "--method") {
				if strings.EqualFold(m, "DELETE") {
					return true
				}
			}
		}
		return false
	}},

	{LeavesMachine, "npm publish, docker push", func(c call) bool {
		s := c.subcommand()
		return s == "publish" && (c.name == "npm" || c.name == "pnpm" || c.name == "yarn" || c.name == "cargo") || c.name == "docker" && s == "push"
	}},

	{ChangesSystem, "sudo, su, doas, pkexec", is("sudo", "sudoedit", "su", "doas", "pkexec")},
	{ChangesSystem, "launchctl, systemctl, crontab, security, osascript", func(c call) bool {
		if c.name == "crontab" {
			return !(len(c.args) == 1 && c.args[0] == "-l")
		}
		return contains([]string{"launchctl", "systemctl", "security", "osascript"}, c.name)
	}},
	{ChangesSystem, "defaults write", func(c call) bool {
		return c.name == "defaults" && contains([]string{"write", "delete", "import", "rename"}, c.subcommand())
	}},
	{ChangesSystem, "chmod or chown outside the repo", func(c call) bool {
		if c.name != "chmod" && c.name != "chown" && c.name != "chgrp" {
			return false
		}
		// Options are -R -f -v -h -H -L -P; anything else, -x included, is the mode, owner or a path.
		var ops []string
		for _, a := range c.args {
			if strings.HasPrefix(a, "--") || len(a) > 1 && a[0] == '-' && strings.Trim(a[1:], "RfvhHLPc") == "" {
				continue
			}
			ops = append(ops, a)
		}
		for i := 1; i < len(ops); i++ {
			if c.dl.outside(ops[i], c.cwd) {
				return true
			}
		}
		return false
	}},

	{Installs, "anything piped into a shell or interpreter", func(c call) bool {
		return c.piped && runsStdin(c)
	}},
	{Installs, "brew install", func(c call) bool {
		return c.name == "brew" && contains([]string{"install", "reinstall", "upgrade", "tap", "uninstall", "remove", "rm", "bundle", "services"}, c.subcommand())
	}},
	{Installs, "npm, pnpm or yarn global install", func(c call) bool {
		if c.name == "yarn" {
			return c.subcommand() == "global"
		}
		if c.name != "npm" && c.name != "pnpm" {
			return false
		}
		global := flag(c.args, "g", "--global") || contains(c.args, "--location=global")
		for i, a := range c.args {
			if a == "--location" && i+1 < len(c.args) && c.args[i+1] == "global" {
				global = true
			}
		}
		return global && contains([]string{"install", "i", "add", "remove", "rm", "uninstall", "un", "update", "up", "link", "ln"}, c.subcommand())
	}},
	{Installs, "pipx install, uv tool install", func(c call) bool {
		ops := nonFlags(c.args)
		return c.name == "pipx" && c.subcommand() == "install" || c.name == "uv" && len(ops) > 1 && ops[0] == "tool" && ops[1] == "install"
	}},
	{Installs, "cargo install, go install", func(c call) bool {
		return (c.name == "cargo" || c.name == "go") && c.subcommand() == "install"
	}},

	{ReadsSecrets, "printenv, gh auth token, git credential", func(c call) bool {
		s := c.subcommand()
		return c.name == "printenv" || c.name == "gh" && s == "auth" && contains(c.args, "token") || c.name == "git" && s == "credential"
	}},

	{WritesOutside, "tee, cp, mv, ln, sed -i, curl -o outside the repo", func(c call) bool {
		var targets []string
		ops := nonFlags(c.args)
		switch c.name {
		case "tee":
			targets = ops
		case "cp", "mv", "ln", "install", "rsync":
			targets = flagValue(c.args, "-t", "--target-directory")
			if len(targets) == 0 && len(ops) > 1 {
				targets = ops[len(ops)-1:]
			}
		case "sed", "gsed":
			if flag(c.args, "i", "--in-place") {
				if len(ops) > 0 && ops[0] == "" {
					ops = ops[1:] // BSD sed -i '': the empty backup suffix
				}
				if len(flagValue(c.args, "-e", "--expression")) == 0 && !flag(c.args, "f", "--file") && len(ops) > 0 {
					ops = ops[1:] // the script
				}
				targets = ops
			}
		case "curl":
			targets = append(flagValue(c.args, "-o", "--output"), flagValue(c.args, "", "--output-dir")...)
		case "wget":
			targets = append(flagValue(c.args, "-O", "--output-document"), flagValue(c.args, "-P", "--directory-prefix")...)
		case "dd":
			for _, a := range c.args {
				if v, ok := strings.CutPrefix(a, "of="); ok {
					targets = append(targets, v)
				}
			}
		}
		for _, t := range targets {
			if c.dl.outside(t, c.cwd) {
				return true
			}
		}
		return false
	}},
}

type repoInfo struct {
	branch   string   // the checked-out branch, "" when unknown or detached
	defaults []string // main, master, and origin's HEAD branch
}

// gitRepo reads the branch and default branches of the repo around dir from its files, without
// running git. A worktree's .git file points at its own gitdir.
func gitRepo(dir string) repoInfo {
	info := repoInfo{defaults: []string{"main", "master"}}
	for d := dir; d != ""; {
		dotgit := filepath.Join(d, ".git")
		if st, err := os.Stat(dotgit); err == nil {
			gitdir, common := dotgit, dotgit
			if !st.IsDir() {
				b, _ := os.ReadFile(dotgit)
				g, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
				if !ok {
					return info
				}
				if !filepath.IsAbs(g) {
					g = filepath.Join(d, g)
				}
				gitdir, common = g, g
				if b, err := os.ReadFile(filepath.Join(g, "commondir")); err == nil {
					common = filepath.Join(g, strings.TrimSpace(string(b)))
				}
			}
			if b, err := os.ReadFile(filepath.Join(gitdir, "HEAD")); err == nil {
				info.branch, _ = strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
				if !strings.HasPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/") {
					info.branch = "" // detached
				}
			}
			if b, err := os.ReadFile(filepath.Join(common, "refs", "remotes", "origin", "HEAD")); err == nil {
				if h, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/remotes/origin/"); ok {
					info.defaults = append(info.defaults, h)
				}
			}
			return info
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return info
}

// ghArgs drops gh's global options (-R OWNER/REPO, --repo, --hostname) from the front.
func ghArgs(args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		f := args[0]
		args = args[1:]
		if (f == "-R" || f == "--repo" || f == "--hostname") && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

func is(names ...string) func(call) bool {
	return func(c call) bool { return contains(names, c.name) }
}

func anyPrefix(args []string, p string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, p) {
			return true
		}
	}
	return false
}

// LoadDenyFile reads dir/.pi-sup/deny. A missing file is no patterns; a bad pattern is an error
// naming its line, so a typo cannot silently allow what it meant to stop.
func LoadDenyFile(dir string) ([]*regexp.Regexp, error) {
	f, err := os.Open(filepath.Join(dir, DenyFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []*regexp.Regexp
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		re, err := regexp.Compile(line)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %v", DenyFile, n, err)
		}
		out = append(out, re)
	}
	return out, sc.Err()
}

// CommandOf returns the shell tool and the command a gate dialog asks about, or "" and "" for
// any other dialog.
func CommandOf(title string, options []string) (tool, command string) {
	if !Owns(title, options) {
		return "", ""
	}
	rest := strings.TrimPrefix(title, TitlePrefix)
	if tool, cmd, ok := strings.Cut(rest, "\n\n"); ok {
		return tool, cmd
	}
	return "", ""
}
