package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
)

// commit is one line of a worker's branch: short hash and subject.
type commit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
}

// gitBudget is how long each git call in branchCommits may take. One call took about 5 s on a
// Windows machine whose endpoint scanner slows every process start.
var gitBudget = 10 * time.Second

// branchCommits lists the commits on dir's branch since it left the default branch, newest first.
// With no origin/HEAD or origin/main to measure from, it takes the last 30 commits. A dir that is
// not a git repository gives nil. known is false when git ran out of time: the branch's commits
// are then not known, which is not the same as having none.
func branchCommits(dir string) (cs []commit, known bool) {
	if dir == "" {
		return nil, true
	}
	known = true
	git := func(args ...string) (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), gitBudget)
		defer cancel()
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		if ctx.Err() != nil {
			known = false
		}
		return strings.TrimSpace(string(out)), err == nil
	}
	rng := []string{"-n", "30", "HEAD"}
	for _, ref := range []string{"origin/HEAD", "origin/main"} {
		if base, ok := git("merge-base", "HEAD", ref); ok && base != "" {
			rng = []string{"-n", "200", base + "..HEAD"}
			break
		}
	}
	if !known {
		return nil, false
	}
	out, ok := git(append([]string{"log", "--format=%h%x09%s"}, rng...)...)
	if !ok || out == "" {
		return nil, known
	}
	for _, line := range strings.Split(out, "\n") {
		hash, subject, _ := strings.Cut(line, "\t")
		cs = append(cs, commit{Hash: hash, Subject: subject})
	}
	return cs, true
}

// commitsUnknown is the warning shown when git was too slow to list the branch's commits.
const commitsUnknown = "git took too long to list the branch's commits: recent_commits is empty and repeated commits are not checked"

// gitCommit finds a `git commit` and the message source that follows it on the same line: -m with
// a quoted message, or -F/--file with "-" (a heredoc on stdin) or a file path.
var gitCommit = regexp.MustCompile(`\bgit\s+(?:-C\s+\S+\s+)?commit\b[^\n]*?\s(?:-[a-zA-Z]*m\s*(?:"((?:[^"\\]|\\.)*)"|'([^']*)')|(?:-[a-zA-Z]*F\s*|--file[=\s]\s*)(\S+))`)

// heredocStart finds a heredoc operator and its delimiter word.
var heredocStart = regexp.MustCompile(`<<-?\s*['"]?\w+['"]?`)

// commitSubject returns the subject a dialog's command would commit. It reads the forms pi uses:
// `-m "..."`, `-m "$(cat <<'MSG' ...)"`, `-F - <<'MSG'` and `cat > FILE <<'MSG' ... git commit -F FILE`. A message built
// any other way (a variable, a file written earlier) is not found.
func commitSubject(command string) (string, bool) {
	m := gitCommit.FindStringSubmatchIndex(command)
	if m == nil {
		return "", false
	}
	group := func(i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return command[m[2*i]:m[2*i+1]]
	}
	var msg string
	switch file := group(3); {
	case m[2] >= 0:
		// The shell keeps \n in double quotes literal, and pi writes it that way: cut there too.
		msg = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n").Replace(group(1))
		if strings.HasPrefix(strings.TrimSpace(msg), "$(") {
			// -m "$(cat <<'EOF' ... EOF)": the message is the heredoc inside the substitution.
			msg = heredocBody(msg, 0)
		}
	case m[4] >= 0:
		msg = group(2)
	case file == "-":
		msg = heredocBody(command, m[6])
	default:
		write := regexp.MustCompile(`>\s*` + regexp.QuoteMeta(file) + `\s*<<`).FindStringIndex(command)
		if write == nil {
			return "", false
		}
		msg = heredocBody(command, write[0])
	}
	for _, line := range strings.Split(msg, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line, true
		}
	}
	return "", false
}

// heredocBody returns the text after the first heredoc operator at or after from: the lines that
// follow the operator's line. The caller takes only its first line, so the end is not searched.
func heredocBody(command string, from int) string {
	loc := heredocStart.FindStringIndex(command[from:])
	if loc == nil {
		return ""
	}
	rest := command[from+loc[1]:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		return rest[nl+1:]
	}
	return ""
}

// commitTopic is what two commits share when one redoes the other. A packet commit's title is
// "TOPIC: what changed" (`P17b fix 3e: table names that carry a quote`), and a redo keeps the
// topic but rewords the rest. A one-word topic is a conventional-commit type (`fix:`, `docs:`)
// that every other commit shares, so it does not count, and the whole subject is the topic.
func commitTopic(subject string) string {
	if topic, _, ok := strings.Cut(subject, ":"); ok && strings.Contains(strings.TrimSpace(topic), " ") {
		return strings.TrimSpace(topic)
	}
	return subject
}

// repeatsCommit reports the branch commit whose topic the command would commit again.
func repeatsCommit(command string, cs []commit) (commit, bool) {
	subject, ok := commitSubject(command)
	if !ok {
		return commit{}, false
	}
	for _, c := range cs {
		if commitTopic(c.Subject) == commitTopic(subject) {
			return c, true
		}
	}
	return commit{}, false
}

// commitWarnings names each pending dialog that would commit a topic the branch already has, so
// the supervisor sees the redo before answering. A sanctioned follow-up looks the same; the
// warning only puts the earlier commit in front of the supervisor.
func commitWarnings(pending []daemon.Dialog, cs []commit) []string {
	var out []string
	for _, dg := range pending {
		if c, ok := repeatsCommit(dg.Title+"\n"+dg.Message, cs); ok {
			out = append(out, fmt.Sprintf("dialog %s would commit %q again (already %s %q)", dg.ID, commitTopic(c.Subject), c.Hash, c.Subject))
		}
	}
	return out
}

// statusView is `pi-sup status`: the daemon's snapshot plus what git says about the branch.
type statusView struct {
	daemon.Status
	RecentCommits []commit `json:"recent_commits"`
	Warnings      []string `json:"warnings,omitempty"`
}

func cmdStatus(args []string) error {
	pos, f, err := parseArgs(args, []string{"name"}, nil)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if len(pos) > 0 {
		return fail(exitUsage, "status takes no arguments (flags: --name)")
	}
	resp, err := daemon.Call(stateDir(), f.str("name", "pi"), daemon.Request{Cmd: "status"}, 0)
	if err != nil {
		return callFail(err)
	}
	if !resp.OK {
		return fail(codeOr(resp.Code, exitNothing), "%s", resp.Error)
	}
	st, err := decodeStatus(resp.Data)
	if err != nil {
		return fail(exitUsage, "bad status reply: %v", err)
	}
	cs, known := branchCommits(st.Dir)
	view := statusView{Status: st, RecentCommits: cs[:min(len(cs), 5)], Warnings: commitWarnings(st.Pending, cs)}
	if !known {
		view.Warnings = append(view.Warnings, commitsUnknown)
	}
	if view.RecentCommits == nil {
		view.RecentCommits = []commit{}
	}
	return printJSON(view)
}
