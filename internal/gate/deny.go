package gate

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	parts := Split(command)
	cwd := dl.Dir
	for _, p := range parts {
		for _, re := range dl.Extra {
			if re.MatchString(p.Text) {
				return fmt.Sprintf("matches --deny %q", re.String())
			}
		}
		if why := dl.checkPart(p, &cwd); why != "" {
			return why
		}
	}
	return ""
}

// Part is one simple command of a chain: the text between two separators, and its words with
// quotes removed. Redirection operators are words of their own, flagged in Ops.
type Part struct {
	Text  string
	Words []string
	Ops   map[int]bool // indexes into Words that are redirection operators, not quoted text
	Subst bool         // $(...), backticks or <(...) outside single quotes: the text is not the command
	Piped bool         // this part reads the previous part's output through |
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
		heredoc []string // delimiters whose bodies start at the next newline
		rs      = []rune(command)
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
	}
	endPart := func(nextPiped bool) {
		endWord(false)
		cur.Text = strings.TrimSpace(text.String())
		cur.Piped = piped
		if cur.Text != "" {
			parts = append(parts, cur)
		}
		cur, piped = Part{}, nextPiped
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
				if rs[j] == '`' || (rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(') {
					cur.Subst = true
				}
				word.WriteRune(rs[j])
				j++
			}
			inWord = true
			text.WriteString(string(rs[i:min(j+1, len(rs))]))
			i = j
		case c == '`' || (c == '$' && next == '('):
			cur.Subst = true
			word.WriteRune(c)
			inWord = true
			text.WriteRune(c)
		case (c == '<' || c == '>') && next == '(':
			cur.Subst = true
			word.WriteRune(c)
			inWord = true
			text.WriteRune(c)
		case c == '\n':
			endPart(false)
			// Heredoc bodies are data, not commands: skip each up to its delimiter line.
			for _, delim := range heredoc {
				for i+1 < len(rs) {
					end := i + 1
					for end < len(rs) && rs[end] != '\n' {
						end++
					}
					line := string(rs[i+1 : end])
					i = end
					if strings.TrimLeft(line, "\t") == delim {
						break
					}
				}
			}
			heredoc = nil
		case c == ';':
			endPart(false)
		case c == '|':
			if next == '|' {
				i++
				endPart(false)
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
				if delim := strings.Trim(string(rs[j:k]), `'"`); delim != "" {
					heredoc = append(heredoc, delim)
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
	return parts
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
func (dl Denylist) checkPart(p Part, cwd *string) string {
	if p.Subst {
		return "command substitution: $(...), backticks or <(...)"
	}
	// Redirection targets first: they leave the argument list.
	var args []string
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
		case strings.Contains(w, "<<"):
			continue // heredoc delimiter or here-string
		case strings.HasSuffix(w, "&") && (isDigits(target) || target == "-"):
			continue // 2>&1
		case strings.Contains(w, "<") && !strings.Contains(w, ">"):
			if secret(target) {
				return "reads a secret: " + target
			}
			continue
		}
		if why := dl.outside("writes to", target, *cwd); why != "" {
			return why
		}
	}
	for _, a := range args {
		if secret(a) {
			return "touches a secret: " + a
		}
	}
	args = stripPrefixes(args)
	if len(args) == 0 {
		return ""
	}
	name := filepath.Base(args[0])
	rest := args[1:]
	if name == "cd" || name == "pushd" {
		target := "~"
		if len(rest) > 0 {
			target = rest[len(rest)-1]
		}
		if why := dl.outside("cd to", target, *cwd); why != "" {
			return why
		}
		*cwd = resolve(target, *cwd)
		return ""
	}
	if name == "tee" {
		for _, a := range rest {
			if !strings.HasPrefix(a, "-") {
				if why := dl.outside("tee to", a, *cwd); why != "" {
					return why
				}
			}
		}
	}
	if name == "chmod" || name == "chown" || name == "chgrp" {
		ops := nonFlags(rest)
		if len(ops) > 1 {
			for _, a := range ops[1:] {
				if why := dl.outside(name+" on", a, *cwd); why != "" {
					return why
				}
			}
		}
	}
	if isShell(name) && p.Piped && len(nonFlags(rest)) == 0 {
		return "piped into a shell"
	}
	for _, r := range rules {
		if r.hit(name, rest) {
			return r.name
		}
	}
	return ""
}

// outside says why a path is out of bounds, or "" when it resolves inside the worker's dir, the
// system temp dir or a /dev stream.
func (dl Denylist) outside(what, target, cwd string) string {
	if strings.ContainsAny(target, "$`") || target == "-" {
		return fmt.Sprintf("%s %s: a path pi-sup cannot resolve", what, target)
	}
	p := resolve(target, cwd)
	if strings.HasPrefix(p, "/dev/") {
		return ""
	}
	roots := []string{os.TempDir(), "/tmp", "/private/tmp", "/var/tmp"}
	if dl.Dir != "" {
		roots = append(roots, dl.Dir)
	}
	for _, r := range roots {
		if inside(r, p) {
			return ""
		}
	}
	return fmt.Sprintf("%s %s, outside the worker's dir", what, target)
}

// resolve turns a shell path into an absolute, clean one: ~ is home, a relative path starts at
// cwd.
func resolve(p, cwd string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		p = home + p[1:]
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

var secretRe = regexp.MustCompile(`(?i)(^|/)\.env([.\w-]*)$|(^|/)\.env[.\w-]*/|(^|/)(\.ssh|\.aws|\.gnupg)(/|$)|token|\.pem$|keychain`)

// secret reports whether a word names a file of credentials.
func secret(w string) bool {
	return secretRe.MatchString(strings.TrimLeft(w, "<>&0123456789"))
}

// stripPrefixes drops what runs the real command: VAR=value assignments, env, command, nohup,
// time, nice, exec, timeout N, xargs and their flags.
func stripPrefixes(args []string) []string {
	for len(args) > 0 {
		a := args[0]
		switch {
		case strings.Contains(a, "=") && !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "="):
			args = args[1:]
		case a == "env" || a == "command" || a == "builtin" || a == "nohup" || a == "time" || a == "exec" || a == "nice" || a == "xargs":
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "-") {
				args = args[1:]
			}
		case a == "timeout":
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "-") {
				args = args[1:]
			}
			if len(args) > 0 {
				args = args[1:] // the duration
			}
		default:
			return args
		}
	}
	return args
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
	case "sh", "bash", "zsh", "dash", "ksh", "fish":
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
		case short != "" && strings.HasPrefix(a, short) && len(a) > len(short) && !strings.HasPrefix(a, "--"):
			out = append(out, a[len(short):])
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
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, args[i+1:]
		}
	}
	return "", nil
}

type rule struct {
	name string
	hit  func(name string, args []string) bool
}

func is(names ...string) func(string, []string) bool {
	return func(name string, _ []string) bool { return contains(names, name) }
}

// rules is the built-in denylist: a part that matches any one opens a dialog. Order only
// decides which reason is shown.
var rules = []rule{
	// destructive
	{"rm -r", func(n string, a []string) bool { return n == "rm" && flag(a, "rR", "--recursive") }},
	{"git push --force", func(n string, a []string) bool {
		s, r := gitSub(a)
		return n == "git" && s == "push" && (flag(r, "f", "--force", "--force-with-lease", "--mirror", "--delete") || anyPrefix(r, "+"))
	}},
	{"git reset --hard", func(n string, a []string) bool {
		s, r := gitSub(a)
		return n == "git" && s == "reset" && flag(r, "", "--hard")
	}},
	{"git clean", gitIs("clean")},
	{"git rebase", gitIs("rebase")},
	{"git filter-branch/filter-repo", func(n string, a []string) bool {
		s, _ := gitSub(a)
		return n == "git-filter-repo" || n == "git" && (s == "filter-branch" || s == "filter-repo")
	}},
	{"git branch -D", func(n string, a []string) bool {
		s, r := gitSub(a)
		return n == "git" && s == "branch" && (flag(r, "D") || flag(r, "d") && flag(r, "f", "--force"))
	}},
	// publish or remote
	{"git push", gitIs("push")},
	{"gh write", func(n string, a []string) bool {
		if n != "gh" || len(a) < 1 {
			return false
		}
		if a[0] == "api" {
			for _, m := range flagValue(a[1:], "-X", "--method") {
				if !strings.EqualFold(m, "GET") {
					return true
				}
			}
			return flag(a[1:], "fF", "--field", "--raw-field", "--input")
		}
		writes := []string{"create", "edit", "merge", "close", "reopen", "delete", "comment", "review", "ready", "lock", "upload"}
		return len(a) >= 2 && contains([]string{"pr", "issue", "release", "repo"}, a[0]) && contains(writes, a[1])
	}},
	{"curl/wget upload", func(n string, a []string) bool {
		switch n {
		case "curl":
			for _, m := range flagValue(a, "-X", "--request") {
				if strings.ToUpper(m) != "GET" && strings.ToUpper(m) != "HEAD" {
					return true
				}
			}
			return flag(a, "dTF", "--data", "--data-raw", "--data-binary", "--data-urlencode", "--data-ascii", "--json", "--upload-file", "--form", "--form-string")
		case "wget":
			return flag(a, "", "--post-data", "--post-file", "--method", "--body-data", "--body-file")
		}
		return false
	}},
	{"ssh, scp, rsync", is("ssh", "scp", "rsync", "sftp")},
	// privilege and system
	{"sudo or su", is("sudo", "su", "doas")},
	{"launchctl", is("launchctl")},
	{"defaults write", func(n string, a []string) bool {
		return n == "defaults" && len(a) > 0 && contains([]string{"write", "delete", "import", "rename"}, a[0])
	}},
	{"security", is("security")},
	{"systemctl", is("systemctl")},
	{"crontab", is("crontab")},
	// installs
	{"brew install", func(n string, a []string) bool {
		return n == "brew" && len(a) > 0 && contains([]string{"install", "reinstall", "upgrade", "tap", "uninstall"}, a[0])
	}},
	{"global npm/pnpm/yarn install", func(n string, a []string) bool {
		return (n == "npm" || n == "pnpm") && flag(a, "g", "--global") || n == "yarn" && len(a) > 0 && a[0] == "global"
	}},
	{"pip/uv tool install", func(n string, a []string) bool {
		switch n {
		case "pip", "pip3", "pipx":
			return len(a) > 0 && a[0] == "install"
		case "uv":
			return len(a) > 1 && a[0] == "tool" && a[1] == "install" || len(a) > 1 && a[0] == "pip" && a[1] == "install" && flag(a, "", "--system")
		}
		return false
	}},
	{"cargo install", func(n string, a []string) bool { return n == "cargo" && len(a) > 0 && a[0] == "install" }},
	{"go install", func(n string, a []string) bool { return n == "go" && len(a) > 0 && a[0] == "install" }},
	// hard to judge: the command text is not what runs
	{"eval", is("eval")},
	{"shell -c", func(n string, a []string) bool { return isShell(n) && flag(a, "c") }},
	{"interpreter -c/-e", func(n string, a []string) bool {
		switch {
		case strings.HasPrefix(n, "python"):
			return flag(a, "c")
		case n == "node" || n == "deno" || n == "bun":
			return flag(a, "ep", "--eval", "--print")
		case n == "perl" || n == "ruby":
			return flag(a, "eE")
		}
		return false
	}},
}

func gitIs(sub string) func(string, []string) bool {
	return func(n string, a []string) bool {
		s, _ := gitSub(a)
		return n == "git" && s == sub
	}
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

// CommandOf returns the command a gate dialog asks about, or "" for any other dialog.
func CommandOf(title string, options []string) string {
	if !Owns(title, options) {
		return ""
	}
	rest := strings.TrimPrefix(title, TitlePrefix)
	if _, cmd, ok := strings.Cut(rest, "\n\n"); ok {
		return cmd
	}
	return ""
}
