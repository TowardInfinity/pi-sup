package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/TowardInfinity/pi-sup/internal/daemon"
	"github.com/TowardInfinity/pi-sup/internal/gate"
)

func up(name, state string, dialogIDs ...string) sessionSnap {
	s := sessionSnap{Name: name, Result: pollUp, Status: daemon.Status{Name: name, State: state}}
	for _, id := range dialogIDs {
		s.Status.Pending = append(s.Status.Pending, daemon.Dialog{ID: id, Title: "pi-sup gate: bash\n\nls"})
	}
	return s
}

func gone(name string) sessionSnap { return sessionSnap{Name: name, Result: pollGone} }
func hung(name string) sessionSnap { return sessionSnap{Name: name, Result: pollHung} }

// stepAll feeds one round of polls to the fleet, in order, as the pollers would.
func stepAll(fl *fleet, snaps []sessionSnap, now time.Time) []watchEvent {
	var out []watchEvent
	for _, s := range snaps {
		out = append(out, fl.step(s, now)...)
	}
	return out
}

func eventKeys(evs []watchEvent) []string {
	out := []string{}
	for _, e := range evs {
		k := e.Name + " " + e.Event
		if e.Dialog != nil {
			k += " " + e.Dialog.ID
		}
		out = append(out, k)
	}
	return out
}

// One watch across a whole supervising session: each dialog once, the end of each run once,
// a stopped daemon once, and nothing for polls where nothing changed.
func TestFleetReportsEachThingOnce(t *testing.T) {
	fl := newFleet(0)
	polls := []struct {
		snaps []sessionSnap
		want  []string
	}{
		// What already needs the supervisor when the watch starts is shown: a pending dialog, and
		// an idle worker waiting for its next task. A restarted supervisor catches up this way.
		{[]sessionSnap{up("a", "waiting-on-dialog", "d1"), up("b", "idle")}, []string{"a dialog d1", "b idle"}},
		{[]sessionSnap{up("a", "waiting-on-dialog", "d1"), up("b", "idle")}, []string{}},
		// a's dialog is answered and a works on; b gets a prompt.
		{[]sessionSnap{up("a", "working"), up("b", "working")}, []string{}},
		// a asks twice in one poll.
		{[]sessionSnap{up("a", "waiting-on-dialog", "d5", "d6"), up("b", "working")}, []string{"a dialog d5", "a dialog d6"}},
		// Both ask at once.
		{[]sessionSnap{up("a", "waiting-on-dialog", "d2"), up("b", "waiting-on-dialog", "d3")}, []string{"a dialog d2", "b dialog d3"}},
		// b finishes; a's daemon stops answering.
		{[]sessionSnap{gone("a"), up("b", "idle")}, []string{"a gone", "b idle"}},
		{[]sessionSnap{gone("a"), up("b", "idle")}, []string{}},
		// A worker started after the watch began is picked up from its first dialog.
		{[]sessionSnap{gone("a"), up("b", "idle"), up("c", "waiting-on-dialog", "d4")}, []string{"c dialog d4"}},
		// c ends its run with pi exiting.
		{[]sessionSnap{gone("a"), up("b", "idle"), up("c", "exited")}, []string{"c exited"}},
		// a is started again under the same name and asks at once: started comes first.
		{[]sessionSnap{up("a", "waiting-on-dialog", "d7"), up("b", "idle")}, []string{"a started", "a dialog d7"}},
		// b's daemon hangs: reported once, and not as gone; it answers again and goes idle.
		{[]sessionSnap{up("a", "working"), hung("b")}, []string{"b unresponsive"}},
		{[]sessionSnap{up("a", "working"), hung("b")}, []string{}},
		{[]sessionSnap{up("a", "working"), up("b", "working")}, []string{"b responsive"}},
		{[]sessionSnap{up("a", "working"), up("b", "idle")}, []string{"b idle"}},
		// A worker idle before and after a hang is not reported idle twice.
		{[]sessionSnap{up("a", "working"), hung("b")}, []string{"b unresponsive"}},
		{[]sessionSnap{up("a", "working"), up("b", "idle")}, []string{"b responsive"}},
		{[]sessionSnap{up("a", "working"), up("b", "working")}, []string{}},
		// A hang that ends with the worker already settled says both.
		{[]sessionSnap{up("a", "working"), hung("b")}, []string{"b unresponsive"}},
		{[]sessionSnap{up("a", "working"), up("b", "exited")}, []string{"b responsive", "b exited"}},
	}
	for i, p := range polls {
		if got := eventKeys(stepAll(fl, p.snaps, time.Now())); !reflect.DeepEqual(got, p.want) {
			t.Fatalf("poll %d: got %v, want %v", i, got, p.want)
		}
	}
}

// A leftover state file from a crash is not reported as a daemon that just stopped.
func TestFleetIgnoresSessionsNeverSeenUp(t *testing.T) {
	fl := newFleet(0)
	for i := 0; i < 2; i++ {
		if got := stepAll(fl, []sessionSnap{gone("stale")}, time.Now()); len(got) != 0 {
			t.Fatalf("poll %d: got %v, want nothing", i, eventKeys(got))
		}
	}
}

// The fleet keeps polling a session it has seen until it reports it gone, because a daemon whose
// pi died deletes its state file and drops out of the state dir.
func TestFleetLiveKeepsSeenSessions(t *testing.T) {
	fl := newFleet(0)
	stepAll(fl, []sessionSnap{up("a", "working"), up("b", "idle")}, time.Now())
	got := fl.live()
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("live = %v, want both kept, whatever the state dir says", got)
	}
	stepAll(fl, []sessionSnap{gone("a"), up("b", "idle")}, time.Now())
	if got := fl.live(); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("live = %v, want a dropped once reported gone", got)
	}
}

func TestShutdownReason(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_SUP_STATE", dir)
	write := func(log string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "a.log"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("01:29:50 [a] started: pi 1 in /w\n01:29:52 [a] shutdown: pi exited: exit status 3\n")
	if got := shutdownReason("a"); got != "pi exited: exit status 3" {
		t.Fatalf("reason = %q", got)
	}
	// Restarted, then killed outright: the earlier run's shutdown is not this run's reason.
	write("01:29:50 [a] started: pi 1 in /w\n01:29:52 [a] shutdown: stop requested\n01:30:00 [a] started: pi 2 in /w\n")
	if got := shutdownReason("a"); got != "" {
		t.Fatalf("reason from an earlier run = %q", got)
	}
	if got := shutdownReason("missing"); got != "" {
		t.Fatalf("reason for a missing log = %q", got)
	}
}

func TestWatchEventLineIsOneLine(t *testing.T) {
	ev := watchEvent{Name: "pi-p17b", Event: "dialog",
		Dialog:  &daemon.Dialog{ID: "d9", Title: "pi-sup gate: bash\n\ngit add -A && git commit -m \"fix 3e\""},
		Repeats: &commit{Hash: "781522e", Subject: "fix 3e"}}
	got := watchEventLine(ev, time.Now())
	want := `pi-p17b dialog d9 bash ⏎ ⏎ git add -A && git commit -m "fix 3e" [repeats commit 781522e "fix 3e"]`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The commit forms are the ones pi-p17b used on 2026-12-03, trimmed to the lines that matter.
const (
	p17bFix3e = "pi-sup gate: bash\n\ncd /w/toin-pages-p17b && gofmt -l . | head -3; go test ./internal/backup/ 2>&1 | tail -2 && " +
		"cat > /tmp/msg3e.txt <<'MSG'\nP17b fix 3e: table names that carry a quote\n\nA table name comes from sqlite_master.\nMSG\n" +
		"git add internal/backup && git commit -q -F /tmp/msg3e.txt && git log --oneline -1"
	p17bRedo = "pi-sup gate: bash\n\ncd /w/toin-pages-p17b && cat > /tmp/msg3e2.txt <<'MSG'\nP17b fix 3e: table names with quotes\n\n" +
		"The two names that make the quoting load-bearing.\nMSG\n" +
		"git add internal/backup/tablekey_test.go && git commit -q -F /tmp/msg3e2.txt && git log --oneline -1"
	p17bStdin = "pi-sup gate: bash\n\ncd /w && go vet ./... && git add internal/backup/tablekey_test.go && git commit -q -F - <<'MSG'\n" +
		"P17b fix 3c: the shape cases the first pin missed\n\nThe three cases still missing.\nMSG"
	p17bInline = "pi-sup gate: bash\n\ncd /w && git add internal/backup docs/ops.md && " +
		`git commit -q -m "P17b fix 3c: read the table shape from PRAGMA table_info\n\nThe keyset pager parsed CREATE TABLE."`
)

func TestCommitSubject(t *testing.T) {
	cases := []struct {
		command, want string
		ok            bool
	}{
		{p17bFix3e, "P17b fix 3e: table names that carry a quote", true},
		{p17bRedo, "P17b fix 3e: table names with quotes", true},
		{p17bStdin, "P17b fix 3c: the shape cases the first pin missed", true},
		{p17bInline, "P17b fix 3c: read the table shape from PRAGMA table_info", true},
		{`cd /w && git add -A && git commit -qm 'fix 3e'`, "fix 3e", true},
		{`git -C /w commit -am "say \"hi\""`, `say "hi"`, true},
		{"git commit -m \"subject line\n\nbody text\"", "subject line", true},
		{"git commit -m \"$(cat <<'EOF'\nP17b fix 3e: quoted names\n\nbody\nEOF\n)\"", "P17b fix 3e: quoted names", true},
		{`git commit -m "$(cat msg.txt)"`, "", false}, // a substitution without a heredoc: not visible
		{`git commit -F msg.txt`, "", false},          // written before this command: not visible
		{`git log -m "x"`, "", false},
		{`echo commit -m "x"`, "", false},
	}
	for _, c := range cases {
		got, ok := commitSubject(c.command)
		if got != c.want || ok != c.ok {
			t.Errorf("%.60q: got %q %v, want %q %v", c.command, got, ok, c.want, c.ok)
		}
	}
}

func TestCommitTopic(t *testing.T) {
	for subject, want := range map[string]string{
		"P17b fix 3e: table names with quotes": "P17b fix 3e",
		"fix: a bug":                           "fix: a bug", // a one-word type is not a topic
		"feat(api): add list":                  "feat(api): add list",
		"Add pi-sup list":                      "Add pi-sup list",
	} {
		if got := commitTopic(subject); got != want {
			t.Errorf("%q: got %q, want %q", subject, got, want)
		}
	}
}

// The case that motivated the check: p17b's redo of fix 3e reworded the subject but kept its topic.
func TestCommitWarnings(t *testing.T) {
	cs := []commit{{"781522e", "P17b fix 3e: table names that carry a quote"}, {"4bf3161", "P17b fix 3c: the shape cases the first pin missed"}}
	pending := []daemon.Dialog{
		{ID: "d1", Title: p17bRedo},
		{ID: "d2", Title: "pi-sup gate: bash\n\ngit commit -m 'P17b fix 3f: next'"},
	}
	got := commitWarnings(pending, cs)
	want := []string{
		`dialog d1 would commit "P17b fix 3e" again (already 781522e "P17b fix 3e: table names that carry a quote")`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// branchCommits counts only the branch's own commits, measured from origin/main.
func TestBranchCommitsSinceMain(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "on main")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("switch", "-q", "-c", "work")
	git("commit", "-q", "--allow-empty", "-m", "fix 3e")
	git("commit", "-q", "--allow-empty", "-m", "fix 3e")

	cs, known := branchCommits(dir)
	if !known {
		t.Fatal("git finished, so the commits are known")
	}
	var subjects []string
	for _, c := range cs {
		subjects = append(subjects, c.Subject)
	}
	if strings.Join(subjects, "|") != "fix 3e|fix 3e" {
		t.Fatalf("subjects = %q, want the two branch commits only", subjects)
	}
	if cs, known := branchCommits(t.TempDir()); cs != nil || !known {
		t.Fatal("a dir that is not a repository should give no commits, and say so")
	}

	// git out of time is "not known", not "no commits", and both readers say so.
	defer func(b time.Duration) { gitBudget = b }(gitBudget)
	gitBudget = time.Nanosecond
	if cs, known := branchCommits(dir); cs != nil || known {
		t.Fatalf("a git call that ran out of time: commits %v, known %v", cs, known)
	}
	dg := daemon.Dialog{ID: "d1", Title: "pi-sup gate: bash\n\ngit commit -m 'fix 3e'"}
	rc := dialogRepeats(dir, dg)
	if !rc.unknown {
		t.Fatalf("dialogRepeats with git out of time: %+v", rc)
	}
	line := watchEventLine(watchEvent{Name: "w", Event: "dialog", Dialog: &dg, RepeatsUnknown: rc.unknown}, time.Now())
	if !strings.Contains(line, "[repeats: unknown") {
		t.Fatalf("watch line hides the unknown check: %s", line)
	}
}

// A dialog left pending past the threshold is reported once more, as stale, and only once.
func TestFleetReportsStaleDialogsOnce(t *testing.T) {
	fl := newFleet(15 * time.Minute)
	opened := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	snap := up("p17a", "waiting-on-dialog", "d1")
	snap.Status.Pending[0].OpenedAt = opened
	for _, p := range []struct {
		at   time.Duration
		want []string
	}{
		{0, []string{"p17a dialog d1"}},
		{14 * time.Minute, []string{}},
		{15 * time.Minute, []string{"p17a stale d1"}},
		{3 * time.Hour, []string{}},
	} {
		if got := eventKeys(fl.step(snap, opened.Add(p.at))); !reflect.DeepEqual(got, p.want) {
			t.Fatalf("at +%v: got %v, want %v", p.at, got, p.want)
		}
	}
	// A dialog with no opening time cannot be judged stale: it would read as 2000 years old.
	undated := up("p17b", "waiting-on-dialog", "d2")
	if got := eventKeys(fl.step(undated, opened.Add(3*time.Hour))); !reflect.DeepEqual(got, []string{"p17b dialog d2"}) {
		t.Fatalf("undated dialog: got %v, want only the dialog line", got)
	}
}

// The hook gets the event as JSON on stdin and its name in the environment.
func TestRunHook(t *testing.T) {
	out := filepath.Join(t.TempDir(), "hook.out")
	hook := `printf '%s %s ' "$PI_SUP_NAME" "$PI_SUP_EVENT" > '` + out + `' && cat >> '` + out + `'`
	if runtime.GOOS == "windows" {
		hook = `(echo %PI_SUP_NAME% %PI_SUP_EVENT% & more) > "` + out + `"`
	}
	runHook(hook, watchEvent{Name: "p13", Event: "stale", Dialog: &daemon.Dialog{ID: "d1"}})
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); !strings.HasPrefix(s, "p13 stale") || !strings.Contains(s, `{"name":"p13","event":"stale","dialog":{"id":"d1"`) {
		t.Fatalf("hook saw %q", got)
	}
}

// A hook that leaves a child running is killed with it at the timeout, and the queue moves on.
func TestRunHookKillsLeftovers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are unix-only")
	}
	start := time.Now()
	runHookWithin(time.Second, `sleep 30 & sleep 30`, watchEvent{Name: "p13", Event: "idle"})
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("hook held the queue for %v", d)
	}
}

// A session that is gone forgets its dialogs, so a long watch does not grow without bound.
func TestGoneForgetsDialogs(t *testing.T) {
	fl := newFleet(time.Minute)
	now := time.Now()
	dg := up("p16a", "waiting-on-dialog", "d1")
	dg.Status.Pending[0].OpenedAt = now.Add(-2 * time.Minute)
	fl.step(dg, now)
	fl.step(sessionSnap{Name: "p16a", Result: pollGone}, now)
	if len(fl.seen) != 0 || len(fl.stale) != 0 {
		t.Fatalf("still remembers %v and %v", fl.seen, fl.stale)
	}
}

func TestParseMinutes(t *testing.T) {
	for in, want := range map[string]time.Duration{"15": 15 * time.Minute, "0": 0, "90s": 90 * time.Second, "1h": time.Hour} {
		if got, err := parseMinutes(in); err != nil || got != want {
			t.Errorf("%q: got %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"-1", "soon", "-5m"} {
		if _, err := parseMinutes(in); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}

// The session-start hook tells a session only about workers in its own folder tree, and only
// live ones: another folder's workers belong to another supervisor.
func TestSessionStartContext(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "repo-wt")
	other := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(filepath.Join(worker, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	sessions := []daemon.Session{{Name: "w1", Dir: worker, PID: 10}, {Name: "dead", Dir: worker, PID: 11}, {Name: "far", Dir: other, PID: 12}}
	alive := func(pid int) bool { return pid != 11 }
	for _, tc := range []struct {
		cwd  string
		want []string
	}{
		{root, []string{"w1"}},
		{filepath.Join(worker, "sub"), []string{"w1"}},
		{t.TempDir(), nil},
	} {
		got := sessionStartContext(tc.cwd, sessions, alive)
		if (got == "") != (tc.want == nil) {
			t.Fatalf("cwd %s: got %q, want names %v", tc.cwd, got, tc.want)
		}
		for _, n := range tc.want {
			if !strings.Contains(got, "- "+n+" in ") {
				t.Fatalf("cwd %s: %q lacks %s", tc.cwd, got, n)
			}
		}
		if strings.Contains(got, "dead") || strings.Contains(got, "far") {
			t.Fatalf("cwd %s: %q names a dead or unrelated worker", tc.cwd, got)
		}
	}
}

// Commands the denylist let through show as auto lines, once each, from the second poll on.
func TestFleetReportsAutoAllowed(t *testing.T) {
	fl := newFleet(0)
	auto := func(ids ...string) sessionSnap {
		s := up("a", "working")
		for _, id := range ids {
			s.Status.AutoAllowed = append(s.Status.AutoAllowed, daemon.Dialog{ID: id, Title: gate.TitlePrefix + "bash\n\ngo test ./...", Options: gate.Options, Status: "auto-allowed"})
		}
		return s
	}
	for i, p := range []struct {
		snap sessionSnap
		want []string
	}{
		{auto("old"), []string{}}, // history from before the watch
		{auto("old", "n1"), []string{"a auto n1"}},
		{auto("old", "n1"), []string{}},
	} {
		if got := eventKeys(stepAll(fl, []sessionSnap{p.snap}, time.Now())); !reflect.DeepEqual(got, p.want) {
			t.Fatalf("poll %d: got %v, want %v", i, got, p.want)
		}
	}
	ev := watchEvent{Name: "a", Event: "auto", Dialog: &auto("x").Status.AutoAllowed[0]}
	if got := watchEventLine(ev, time.Now()); got != "a auto x go test ./..." {
		t.Fatalf("line = %q", got)
	}
}
