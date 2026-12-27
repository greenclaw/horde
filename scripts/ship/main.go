// ship: horde's own ship command. Usage (from the main checkout): make ship-bin, then bin/horde-ship <pr>
// (not `go run`: it turns every non-zero exit of the program into 1, and the exit code carries failure 2 versus unknown 3)
//
// Runs the full tests (make test-full) on this machine on a pull request's head merged into origin/main, waits for the
// checks GitHub reports for it (Linux and security), merges it, waits for the CI run of the origin/main commit it installs
// (not when the pull request's own run already tested those very files), runs the full tests again only when that commit's
// files are not the ones tested before the merge, installs it from a clean scratch worktree, proves that the installed
// binary is that commit and lets it refresh the delegate skill and the review workflows (horde install). The macOS run on main (ci-macos.yml) is never waited for: a failure of it is a NOTE at the start
// of the next ship. A ship tags nothing: bin/horde-ship --release [--notes-file <file>] [vX.Y.Z] tags origin/main and
// creates one GitHub release for everything merged since the highest v* tag. The last line is DONE on success. Exit codes:
// 0 done, 2 a real failure (after the merge, such as MAIN CHECKS FAILED: merged, not installed), 3 nothing merged (GitHub
// unreachable, no checks, timeout, a PR that conflicts with its base). It changes the main checkout only by a clean
// --ff-only fast-forward of main to the shipped commit.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

const (
	pollEvery     = 15 * time.Second
	retryEvery    = 20 * time.Second
	noChecksLimit = 5 * time.Minute
	mainRunLimit  = 15 * time.Minute // CI on a push to main took 2-3 minutes (2026-12); past this the ship goes on: this machine tested the files
	sayEvery      = time.Minute
	maxFailures   = 5
)

// testLimit bounds one run of make test-full with its wait in the queue of heavy.
var testLimit = 2 * time.Hour

// mergeTimeout bounds the fast-forward of the main checkout; a variable so a test can shorten it.
var mergeTimeout = 30 * time.Second

// Everything outside the process goes through these three variables; tests replace the last two.
var (
	run   = func(name string, args ...string) (string, string, int) { return execRun(ctx, name, args...) }
	sleep = func(d time.Duration) {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}
	now = time.Now
)

// ctx is cancelled by SIGINT, SIGTERM or SIGHUP; it kills the running child and ends the polling.
var ctx = context.Background()

func execRun(c context.Context, name string, args ...string) (stdout, stderr string, code int) {
	return execLive(c, io.Discard, name, args...)
}

// execLive is execRun with stderr also written to live while the program runs. Both end with the error of a program that
// did not start, or that exited 0 while one it left behind held its output open (code 127).
func execLive(c context.Context, live io.Writer, name string, args ...string) (stdout, stderr string, code int) {
	var o, e bytes.Buffer
	cmd := exec.CommandContext(c, name, args...) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- every caller passes a literal program name; no shell
	cmd.Stdout, cmd.Stderr = &o, io.MultiWriter(&e, live)
	cmd.WaitDelay = 2 * time.Second
	if name == "make" { // a group of its own: killing make alone would leave its go test running for minutes
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = 127
		fmt.Fprintf(io.MultiWriter(&e, live), "%s: %v\n", name, err)
	}
	return o.String(), e.String(), code
}

func main() {
	repo.KeepAwake()
	var stop context.CancelFunc
	stops := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // a closed terminal; under nohup it stays ignored
		stops = append(stops, syscall.SIGHUP)
	}
	ctx, stop = signal.NotifyContext(context.Background(), stops...)
	defer stop()
	os.Exit(ship(os.Args[1:], os.Stdout))
}

// ship returns the exit code. Every exit path comes back here, so the scratch worktree is always removed.
func ship(args []string, out io.Writer) int {
	code := shipRun(args, out)
	if ctx.Err() != nil {
		fmt.Fprintln(out, "INTERRUPTED")
		return 3
	}
	return code
}

const usage = "usage: horde-ship <pr> | horde-ship --release [--notes-file <file>] [vX.Y.Z]"

func shipRun(args []string, out io.Writer) (code int) {
	say := func(format string, a ...any) { fmt.Fprintf(out, "ship: "+format+"\n", a...) }
	fail := func(msg string, c int) int { fmt.Fprintln(out, msg); return c }
	if len(args) > 0 && args[0] == "--release" {
		return release(args[1:], out)
	}
	if len(args) != 1 || strings.Trim(args[0], "0123456789") != "" || args[0] == "" {
		return fail(usage, 64)
	}
	pr := args[0]
	// gh asks until an answer holds a line re matches, retrying a failed call and an answer without that line alike.
	// After the fifth try in a row line is ""; answered says whether the last try exited 0, and o is its stdout.
	gh := func(re *regexp.Regexp, a ...string) (line, o string, answered bool) {
		for n := 1; ctx.Err() == nil; n++ {
			var c int
			o, _, c = run("gh", a...)
			if line, answered = ghLine(o, re), c == 0; answered && line != "" {
				return line, o, true
			}
			if n >= maxFailures {
				return "", o, answered
			}
			sleep(retryEvery)
		}
		return "", o, answered
	}
	unreachable := func() int { return fail("GH UNREACHABLE", 3) }

	root, repo, c := rootAndRepo(out)
	if c != 0 {
		return c
	}
	stateArgs := []string{"pr", "view", pr, "-R", repo, "--json", "state", "-q", ".state"}
	state, o, answered := gh(stateRe, stateArgs...)
	if state == "" {
		if answered {
			fmt.Fprintln(out, unusable(stateArgs, o))
		}
		return unreachable()
	}
	if state == "CLOSED" { // before the minutes of tests
		say("pr:#%s is closed and not merged", pr)
		return fail("MERGE FAILED", 2)
	}
	headArgs := []string{"pr", "view", pr, "-R", repo, "--json", "headRefOid", "-q", ".headRefOid"}
	readHead := func() string {
		h, o, answered := gh(shaRe, headArgs...)
		if h == "" && answered {
			fmt.Fprintln(out, unusable(headArgs, o))
		}
		return h
	}
	// checkHead says whether the merged pull request was merged at head want.
	checkHead := func(want, failMsg string, failCode int) int {
		got := readHead()
		if got == "" {
			say("could not read the head of pr:#%s to check it against %s; rerunning the same command is safe (a merged pull request is checked against HORDE_PR_HEAD)", pr, want)
			return fail(failMsg, failCode)
		}
		if got != want {
			say("pr:#%s is merged at head %s, not %s", pr, got, want)
			return fail("MERGE FAILED", 2)
		}
		return 0
	}
	noteMainFailures(repo, out)
	wantHead := os.Getenv("HORDE_PR_HEAD")
	prHead, tested := wantHead, "" // tested: the tree the full tests passed on here
	if state == "MERGED" {
		if wantHead != "" {
			if c := checkHead(wantHead, "GH UNREACHABLE", 3); c != 0 {
				return c
			}
		}
	} else {
		if prHead = readHead(); prHead == "" {
			return unreachable()
		}
		if wantHead != "" && prHead != wantHead {
			say("pr:#%s is at head %s, not HORDE_PR_HEAD %s", pr, prHead, wantHead)
			return fail("MERGE FAILED", 2)
		}
		if c := waitForMergeable(pr, repo, prHead, out); c != 0 {
			return c
		}
		// before the wait for GitHub: its Linux jobs run meanwhile
		if tested, c = testMerged(root, prHead, out); c != 0 {
			return c
		}
		if c := waitForChecks(pr, repo, prHead, out); c != 0 {
			return c
		}
		say("merging pr:#%s at head %s", pr, prHead)
		margs := []string{"pr", "merge", pr, "-R", repo, "--merge", "--delete-branch", "--match-head-commit", prHead}
		if o, e, c := run("gh", margs...); c != 0 {
			fmt.Fprint(out, o, e)
			// A lost reply after GitHub already merged the PR should not stop the install; re-read state without merging again.
			state, so, answered := gh(stateRe, stateArgs...)
			if state == "" {
				if answered {
					fmt.Fprintln(out, unusable(stateArgs, so))
				}
				say("could not read the state of pr:#%s; rerunning the same command is safe (a merged pull request is taken from there)", pr)
				return fail("MERGE FAILED", 2)
			}
			if state != "MERGED" {
				return fail("MERGE FAILED", 2)
			}
			if c := checkHead(prHead, "MERGE FAILED", 2); c != 0 {
				return c
			}
			say("the merge command failed, but pr:#%s is merged: going on", pr)
		}
	}
	say("checking that the merge is in origin/main")
	if _, e, c := run("git", "-C", root, "fetch", "--tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); c != 0 {
		fmt.Fprint(out, e)
		return fail("FETCH FAILED", 3)
	}
	shaArgs := []string{"pr", "view", pr, "-R", repo, "--json", "mergeCommit", "-q", ".mergeCommit.oid"}
	sha, o, answered := gh(shaRe, shaArgs...) // re-asked: a merge commit not shown yet is retried like a failed call
	if sha == "" {
		if !answered {
			return unreachable()
		}
		fmt.Fprintln(out, unusable(shaArgs, o))
		return fail("MERGE NOT IN MAIN", 2)
	}
	// Resolved once: the build and the version check are about this commit, wherever origin/main goes next.
	head, c := originMain(root, out)
	if c != 0 {
		return c
	}
	if _, _, c := run("git", "-C", root, "merge-base", "--is-ancestor", sha, head); c != 0 {
		return fail("MERGE NOT IN MAIN", 2)
	}
	why := "it is not the merge commit of pr:#" + pr
	if head == sha {
		if prHead == "" {
			prHead = readHead()
		}
		why = untestedByPR(root, repo, head, prHead, out)
	}
	passed := true
	if why != "" {
		if ctx.Err() == nil {
			say("no pull request run vouches for %s (%s): waiting for CI on main", head, why)
		}
		passed = mainPassed(repo, head, out)
	}
	if ctx.Err() != nil {
		say("interrupted while waiting for CI on main: pr:#%s is merged but not installed; rerun the same command", pr)
		return 3
	}
	if !passed {
		return fail("MAIN CHECKS FAILED", 2)
	}
	wt, remove, ok := scratch(root, head, out)
	if !ok {
		return 2
	}
	defer remove()
	why = ""
	if tree := treeOf(root, head); tested == "" {
		why = "pr:#" + pr + " was merged before this command"
	} else if tree == "" {
		why = "its tree cannot be read"
	} else if tree != tested {
		why = "main moved after the tests: its files are not the tested ones"
	}
	if why != "" {
		say("testing %s here before the install (%s)", head, why)
		if c, timedOut := testFull(wt, out); c != 0 {
			say("pr:#%s is merged but not installed; rerunning the same command is safe", pr)
			if timedOut {
				fmt.Fprintln(out, "LOCAL TESTS TIMED OUT")
			} else if c == 2 {
				fmt.Fprintln(out, "LOCAL TESTS FAILED")
			}
			return c
		}
	}
	say("installing origin/main from a clean worktree (make install-only)")
	if o, e, c := run("make", "-C", wt, "install-only"); c != 0 {
		fmt.Fprint(out, o, e)
		return fail("INSTALL FAILED", 2)
	}
	home, _ := os.UserHomeDir()
	bin := filepath.Join(home, ".local", "bin", "horde")
	ver, _, _ := run(bin, "version")
	want, _, _ := run("git", "-C", root, "rev-parse", "--short", head)
	ver = strings.TrimSpace(ver)
	want = strings.TrimSpace(want)
	if want == "" || (ver != want && !describesHead(root, head, ver, want)) {
		return fail("INSTALLED BINARY IS NOT MAIN", 2)
	}
	say("updating .horde in the main checkout")
	// init registers horde's own repository; init --all then refreshes every registered one
	for _, a := range [][]string{{"init", root}, {"init", "--all"}} {
		o, e, c := run(bin, a...)
		fmt.Fprint(out, o, e)
		if c != 0 {
			return fail("INIT FAILED", 2)
		}
	}
	pullMain(root, head, want, out)
	// last: a skills or workflows directory that cannot be written stops nothing else
	say("refreshing the delegate skill and the workflows (horde install)")
	o, e, c := run(bin, "install")
	if c != 0 {
		fmt.Fprint(out, o, e)
		say("pr:#%s is merged and the binary installed; rerunning the same command is safe", pr)
		return fail("INSTALL FAILED (horde install)", 2)
	}
	for _, line := range strings.SplitAfter(o, "\n") { // the rest repeats on every ship, such as the hooks for an administrator
		if strings.HasPrefix(line, "skill ") || strings.HasPrefix(line, "workflow ") {
			fmt.Fprint(out, line)
		}
	}
	fmt.Fprintln(out, "DONE")
	return 0
}

// scratch checks commit out in a new worktree outside the repository; the caller runs remove when ok. A false ok has its line printed.
func scratch(root, commit string, out io.Writer) (dir string, remove func(), ok bool) {
	dir, err := os.MkdirTemp("", "horde-ship-")
	if err != nil {
		fmt.Fprintln(out, err)
		fmt.Fprintln(out, "WORKTREE FAILED")
		return "", nil, false
	}
	remove = func() {
		execRun(context.Background(), "git", "-C", root, "worktree", "remove", "--force", dir) // not ctx: it is cancelled when we get here after a signal
		os.RemoveAll(dir)
	}
	if o, e, c := run("git", "-C", root, "worktree", "add", "-q", "--detach", dir, commit); c != 0 {
		fmt.Fprint(out, o, e)
		remove()
		fmt.Fprintln(out, "WORKTREE FAILED")
		return "", nil, false
	}
	return dir, remove, true
}

// treeOf is the id of the tree rev names in dir, "" when git cannot say.
func treeOf(dir, rev string) string {
	o, _, c := run("git", "-C", dir, "rev-parse", "--verify", rev+"^{tree}")
	if c != 0 {
		return ""
	}
	return strings.TrimSpace(o)
}

// testFull runs the full tests in the worktree wt: 0 passed, 2 failed or, after testLimit, timed out (make's output is
// printed), 3 interrupted. What make says on stderr, such as heavy in its queue, is printed at once.
func testFull(wt string, out io.Writer) (code int, timedOut bool) {
	fmt.Fprintln(out, "ship: the tests may first wait for other heavy runs on this machine (make test-full uses the queue of heavy)")
	start := now()
	limit, cancel := context.WithTimeout(ctx, testLimit)
	defer cancel()
	o, _, c := execLive(limit, out, "make", "-C", wt, "test-full")
	switch {
	case ctx.Err() != nil:
		return 3, false
	case c != 0 && limit.Err() != nil:
		fmt.Fprintf(out, "%sship: make test-full was stopped after %s, its wait for the queue included\n", o, testLimit)
		return 2, true
	case c != 0:
		fmt.Fprint(out, o)
		return 2, false
	}
	fmt.Fprintf(out, "ship: the full tests passed here (%s)\n", now().Sub(start).Round(time.Second))
	return 0, false
}

// testMerged runs the full tests on the files main will have: head merged into origin/main in a scratch worktree. It
// returns the tested tree; a non-zero code has its lines printed.
func testMerged(root, head string, out io.Writer) (tree string, code int) {
	if _, e, c := run("git", "-C", root, "fetch", "origin", "+refs/heads/main:refs/remotes/origin/main", head); c != 0 {
		fmt.Fprint(out, e)
		fmt.Fprintln(out, "FETCH FAILED")
		return "", 3
	}
	base, c := originMain(root, out)
	if c != 0 {
		return "", c
	}
	wt, remove, ok := scratch(root, base, out)
	if !ok {
		return "", 2
	}
	defer remove()
	// The owner's git setup must not matter: no hooks, no signing, an identity of its own.
	o, e, c := run("git", "-C", wt, "-c", "core.hooksPath=/dev/null", "-c", "user.name=horde-ship", "-c", "user.email=horde-ship@localhost",
		"merge", "--no-ff", "--no-edit", "--no-gpg-sign", "-q", head)
	if c != 0 {
		fmt.Fprint(out, o, e)
		if c == 1 { // git's code for a conflict; anything else is a merge that never started
			fmt.Fprintln(out, "PR CONFLICTS WITH BASE")
			return "", 3
		}
		fmt.Fprintln(out, "LOCAL MERGE FAILED")
		return "", 2
	}
	if tree = treeOf(wt, "HEAD"); tree == "" {
		fmt.Fprintln(out, "LOCAL MERGE FAILED")
		return "", 2
	}
	fmt.Fprintf(out, "ship: running the full tests here on %s merged into main %s; this takes a few minutes\n", head, base)
	if c, timedOut := testFull(wt, out); timedOut {
		fmt.Fprintln(out, "LOCAL TESTS TIMED OUT") // nothing is known about the files and nothing is merged
		return "", 3
	} else if c != 0 {
		if c == 2 {
			fmt.Fprintln(out, "LOCAL TESTS FAILED")
		}
		return "", c
	}
	return tree, 0
}

var describeRe = regexp.MustCompile(`^\S+-\d+-g([0-9a-f]{4,40})$`)

// describesHead says whether ver, as `horde version` prints it for a build with a describe name ("<describe> (<short>)",
// the describe part from `git describe --tags --always`: a tag, or <tag>-N-g<abbrev> on an untagged commit), names head.
// The -g form is matched as a prefix of head without git, so an abbreviation that has become ambiguous since the build
// still passes; a bare tag must resolve, as refs/tags/<tag>, to head.
func describesHead(root, head, ver, short string) bool {
	desc, ok := strings.CutSuffix(ver, " ("+short+")")
	if !ok || desc == "" || strings.ContainsAny(desc, " \t\n") {
		return false
	}
	if m := describeRe.FindStringSubmatch(desc); m != nil {
		return strings.HasPrefix(head, m[1])
	}
	got, _, c := run("git", "-C", root, "rev-parse", "--verify", "-q", "refs/tags/"+desc+"^{commit}")
	return c == 0 && strings.TrimSpace(got) == head
}

// remoteTags maps each vX.Y.Z tag of `git ls-remote --tags` output to the commit it names (an annotated tag's peeled ^{} line wins).
func remoteTags(lsRemote string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(lsRemote, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		name, ok := strings.CutPrefix(f[1], "refs/tags/")
		if !ok {
			continue
		}
		name, peeled := strings.CutSuffix(name, "^{}")
		if !repo.SemverRe.MatchString(name) {
			continue
		}
		if _, seen := m[name]; peeled || !seen {
			m[name] = f[0]
		}
	}
	return m
}

// rootAndRepo finds the main checkout and the GitHub repository; a non-zero code has its line printed.
func rootAndRepo(out io.Writer) (root, repo string, code int) {
	common, _, c := run("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if c != 0 {
		fmt.Fprintln(out, "NOT A REPOSITORY")
		return "", "", 2
	}
	root = filepath.Dir(strings.TrimSpace(common))
	// gh's answers are read by the line they must hold; an answer without it is named, never read as an empty value
	repoArgs := []string{"repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"}
	o, _, c := run("gh", repoArgs...)
	if c == 0 {
		if repo = ghLine(o, slugRe); repo == "" {
			fmt.Fprintln(out, unusable(repoArgs, o))
		}
	}
	if repo == "" {
		fmt.Fprintln(out, "GH UNREACHABLE")
		return "", "", 3
	}
	return root, repo, 0
}

// originMain resolves origin/main to a full commit id; a non-zero code has its lines printed.
func originMain(root string, out io.Writer) (string, int) {
	head, gitErr, c := run("git", "-C", root, "rev-parse", "--verify", "origin/main^{commit}")
	if head = strings.TrimSpace(head); c != 0 || head == "" {
		fmt.Fprint(out, gitErr)
		fmt.Fprintln(out, "CANNOT RESOLVE ORIGIN/MAIN")
		return "", 2
	}
	return head, 0
}

// release tags origin/main and creates one GitHub release for everything merged since the highest v* tag.
// It installs nothing: the installed binary already carries the commit, and its describe name updates at the next install.
func release(args []string, out io.Writer) int {
	fail := func(msg string, c int) int { fmt.Fprintln(out, msg); return c }
	notes, version, notesSet := "", "", false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--notes-file" && i+1 < len(args) && args[i+1] != "" && !notesSet: // an empty path (an unset variable) is never "no notes"
			notes, notesSet = args[i+1], true
			i++
		case repo.SemverRe.MatchString(a) && version == "":
			version = a
		default:
			return fail(usage, 64)
		}
	}
	if notes != "" {
		if st, err := os.Stat(notes); err != nil || !st.Mode().IsRegular() {
			fmt.Fprintf(out, "release: notes file %s is not a readable file\n", notes)
			return fail(usage, 64)
		}
	}
	root, slug, c := rootAndRepo(out)
	if c != 0 {
		return c
	}
	// git's reason is shown: a local v* tag naming another commit than origin's ("would clobber existing tag") fails here.
	// No -q on any fetch: at negative verbosity git prints no ref status line, so a rejection would name no tag (output is shown only on failure).
	if _, e, c := run("git", "-C", root, "fetch", "--tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); c != 0 {
		fmt.Fprint(out, e)
		return fail("FETCH FAILED", 3)
	}
	head, c := originMain(root, out)
	if c != 0 {
		return c
	}
	shortOut, _, _ := run("git", "-C", root, "rev-parse", "--short", head)
	short := strings.TrimSpace(shortOut)
	if short == "" {
		short = head
	}
	// A failed lookup never reads as "no tag" or "new commits": it would release the same commit twice.
	git := func(a ...string) (string, bool) {
		o, e, c := run("git", append([]string{"-C", root}, a...)...)
		if c != 0 {
			fmt.Fprint(out, e)
		}
		return o, c == 0
	}
	// origin's tags, not the local ones: a local tag missing on origin (or deleted there) would skew every step below
	ls, ok := git("ls-remote", "--tags", "origin", "refs/tags/v*")
	if !ok {
		return fail("CANNOT LIST TAGS", 2)
	}
	tags := remoteTags(ls)
	var all, at []string
	for name, commit := range tags {
		all = append(all, name)
		if commit == head {
			at = append(at, name)
		}
	}
	if t := repo.HighestSemver(strings.Join(at, "\n")); t != "" {
		return fail(fmt.Sprintf("already released %s at %s", t, short), 0)
	}
	allTags := strings.Join(all, "\n")
	highest := repo.HighestSemver(allTags)
	if highest != "" {
		n, ok := git("rev-list", "--count", tags[highest]+".."+head)
		if !ok {
			return fail("CANNOT LIST TAGS", 2)
		}
		if strings.TrimSpace(n) == "0" { // a no-op like "already released": nothing failed
			fmt.Fprintf(out, "release: origin/main %s has no commit since %s\n", short, highest)
			return fail("NOTHING TO RELEASE", 0)
		}
	}
	tag := nextSemverTag(allTags)
	if version != "" {
		if hv, _ := repo.ParseSemver(highest); highest != "" {
			if v, _ := repo.ParseSemver(version); !v.Greater(hv) {
				return fail("VERSION NOT ABOVE "+highest, 2)
			}
		}
		tag = version
	}
	// a local tag of that name (not on origin, or it would not be above the highest) breaks the fetch after the release
	if o, _, c := run("git", "-C", root, "rev-parse", "--verify", "-q", "refs/tags/"+tag+"^{commit}"); c == 0 {
		fmt.Fprintf(out, "release: tag %s exists in the local repository (%s) but not on origin; delete it or name another version\n", tag, strings.TrimSpace(o))
		return fail("LOCAL TAG EXISTS", 2)
	}
	fmt.Fprintf(out, "release: creating %s at %s\n", tag, short)
	ra := []string{"release", "create", tag, "-R", slug, "--target", head, "--title", tag}
	if notes != "" {
		ra = append(ra, "--notes-file", notes)
	} else {
		ra = append(ra, "--generate-notes")
	}
	if o, e, c := run("gh", ra...); c != 0 {
		fmt.Fprint(out, o, e)
		return fail("RELEASE FAILED", 2)
	}
	fmt.Fprintf(out, "released %s at %s\n", tag, short)
	// the release exists whatever the fetch does: a failed fetch only leaves the local tag missing, so it is a note
	if _, e, c := run("git", "-C", root, "fetch", "--tags", "origin"); c != 0 {
		fmt.Fprint(out, e)
		fmt.Fprintf(out, "NOTE: %s is released on GitHub, but fetching its tag failed; run git fetch --tags origin\n", tag)
	}
	fmt.Fprintln(out, "DONE")
	return 0
}

// pullMain fast-forwards the main checkout to the shipped commit when that is safe; otherwise it prints the NOTE.
// It never fails the ship: the merge and the install are done. Nothing is stashed, reset, checked out or forced.
func pullMain(root, head, short string, out io.Writer) {
	if _, _, c := run("git", "-C", root, "merge-base", "--is-ancestor", head, "main"); c == 0 {
		return
	}
	note := func(detail string) {
		fmt.Fprintln(out, "NOTE: local main is behind origin/main; pull when the working tree is free")
		if d := strings.TrimSpace(detail); d != "" {
			fmt.Fprintln(out, d)
		}
	}
	branch, _, c := run("git", "-C", root, "symbolic-ref", "--short", "HEAD")
	if c != 0 || strings.TrimSpace(branch) != "main" {
		note("")
		return
	}
	if st, _, c := run("git", "-C", root, "status", "--porcelain", "--untracked-files=no"); c != 0 || strings.TrimSpace(st) != "" {
		note("")
		return
	}
	if _, _, c := run("git", "-C", root, "merge-base", "--is-ancestor", "main", head); c != 0 {
		note("")
		return
	}
	// not run(): the script's own cancel must not kill git mid-update (index.lock); the ship is done, so the merge finishes,
	// bounded by a timeout so a stuck hook cannot hold DONE back. A terminal Ctrl-C still reaches git through the process group.
	mctx, cancel := context.WithTimeout(context.Background(), mergeTimeout)
	defer cancel()
	if o, e, c := execRun(mctx, "git", "-C", root, "merge", "--ff-only", "-q", head); c != 0 {
		if mctx.Err() != nil {
			e += fmt.Sprintf("\nfast-forward killed after %s; check %s for a stale .git/index.lock", mergeTimeout, root)
		}
		note(o + e)
		return
	}
	fmt.Fprintf(out, "ship: main checkout fast-forwarded to %s\n", short)
}

// nextSemverTag returns the next patch SemVer tag from newline-separated tags, or v0.1.0 if none exist.
func nextSemverTag(lines string) string {
	best, ok := repo.ParseSemver(repo.HighestSemver(lines))
	if !ok {
		return "v0.1.0"
	}
	return fmt.Sprintf("v%d.%d.%d", best.Major, best.Minor, best.Patch+1)
}

type check struct{ Name, State, Bucket string }

// verdict reads the answer of `gh pr checks --json name,state,bucket` (exit codes 0, 1 and 8 all carry it).
// green, failed, cancelled, pending, none (no check reported yet), nopass (every check skipped) or unknown (unparsable, an unknown bucket).
func verdict(stdout, stderr string) (string, int) {
	var cs []check
	if !ghJSON(stdout, &cs) {
		if strings.Contains(stderr, "no checks reported") {
			return "none", 0
		}
		return "unknown", 0
	}
	if len(cs) == 0 {
		return "none", 0
	}
	n := map[string]int{}
	for _, c := range cs {
		n[c.Bucket]++
	}
	switch {
	case n["fail"] > 0:
		return "failed", 0
	case n["cancel"] > 0:
		return "cancelled", 0
	case n["pending"] > 0:
		return "pending", n["pending"]
	case n["pass"] > 0 && n["pass"]+n["skipping"] == len(cs):
		return "green", 0
	case n["skipping"] == len(cs):
		return "nopass", 0
	}
	return "unknown", 0
}

// noteLimit is how many completed runs back noteMainFailures looks.
const noteLimit = 10

// noteMainFailures prints one NOTE line for each workflow whose newest telling run on main failed. The macOS run and the
// one that keeps all tests of a package in one process are never waited for, so this is where their failure shows. A run no runner took, or a cancelled one, tells nothing and is passed over.
func noteMainFailures(slug string, out io.Writer) {
	for _, wf := range []string{"ci.yml", "ci-macos.yml", "ci-serial.yml"} {
		if note := mainFailure(slug, wf); note != "" {
			fmt.Fprintf(out, "ship: NOTE: %s\n", note)
		}
	}
}

// mainFailure is the text of workflow's NOTE, "" for none. A gh call that fails or cannot be read is a text too: it is
// not asked again and never changes the ship.
func mainFailure(slug, workflow string) string {
	args := []string{"run", "list", "-R", slug, "--workflow", workflow, "--branch", "main", "--event", "push", "--status", "completed",
		"--limit", strconv.Itoa(noteLimit), "--json", "databaseId,conclusion,url"}
	var runs []struct {
		DatabaseID int64
		Conclusion string
		URL        string
	}
	if why := ghAsk(args, &runs); why != "" {
		return why
	}
	for _, r := range runs {
		if r.Conclusion == "success" {
			return ""
		}
		var a struct {
			Total *int `json:"total_count"`
			Jobs  []struct{ Conclusion string }
		}
		args := []string{"api", fmt.Sprintf("repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", slug, r.DatabaseID)}
		if why := ghAsk(args, &a); why != "" {
			return why
		}
		if a.Total == nil || *a.Total != len(a.Jobs) {
			return fmt.Sprintf("the jobs of %s cannot be read in full", r.URL)
		}
		failed, green := false, len(a.Jobs) > 0
		for _, j := range a.Jobs {
			failed = failed || j.Conclusion == "failure" || j.Conclusion == "timed_out"
			green = green && (j.Conclusion == "success" || j.Conclusion == "skipped")
		}
		if len(a.Jobs) == 0 { // such as a workflow file GitHub cannot read
			failed = r.Conclusion == "failure" || r.Conclusion == "timed_out" || r.Conclusion == "startup_failure"
		}
		if failed {
			return fmt.Sprintf("%s failed on main: %s", workflow, r.URL)
		}
		if green {
			return ""
		}
	}
	return ""
}

// ghAsk runs gh once and decodes its JSON answer into v; the text names a failed or unusable call, "" is a read answer.
func ghAsk(args []string, v any) string {
	o, e, c := run("gh", args...)
	if c == 0 && ghJSON(o, v) {
		return ""
	}
	if c != 0 { // the reason is on stderr only
		o = withoutHint(e)
	}
	return strings.TrimPrefix(unusable(args, o), "ship: ")
}

// prView is what GitHub says about merging a pull request, and the head it says it for.
type prView struct{ Mergeable, MergeStateStatus, HeadRefOid string }

// mergeable reads the PR's prView; ok is false when gh fails or the answer is unreadable. raw is gh's stdout.
func mergeable(pr, repo string) (v prView, raw string, ok bool) {
	o, _, c := run("gh", viewArgs(pr, repo)...)
	if c != 0 || !ghJSON(o, &v) || v.Mergeable == "" {
		return prView{}, o, false
	}
	return v, o, true
}

// conflicting says that GitHub cannot merge the pull request; the exit code.
func conflicting(pr string, v prView, out io.Writer) int {
	fmt.Fprintf(out, "ship: pr:#%s is %s (merge state %s)\n", pr, v.Mergeable, v.MergeStateStatus)
	fmt.Fprintln(out, "PR CONFLICTS WITH BASE")
	return 3
}

// waitForMergeable asks GitHub, before the long tests, whether it can merge the pull request: git merges a branch with
// two merge bases that GitHub calls CONFLICTING (pr:#362, 2026-12-24: known only after 13 minutes of tests). UNKNOWN
// (still computing) is asked again a few times, then the ship goes on: waitForChecks reads the answer again after the
// tests. Right after a push an answer may still be about the head before: CONFLICTING counts only for head and when it is
// read twice; for another head it is no answer yet, as UNKNOWN. 0 goes on; another code has its lines printed.
func waitForMergeable(pr, repo, head string, out io.Writer) int {
	computing, unreadable, conflicts := 0, 0, 0
	for ctx.Err() == nil {
		v, raw, ok := mergeable(pr, repo)
		switch {
		case !ok:
			if unreadable++; unreadable >= maxFailures {
				fmt.Fprintln(out, unusable(viewArgs(pr, repo), raw))
				fmt.Fprintln(out, "GH UNREACHABLE")
				return 3
			}
			sleep(retryEvery)
			continue
		case v.Mergeable == "CONFLICTING" && v.HeadRefOid == head:
			if conflicts++; conflicts > 1 {
				return conflicting(pr, v, out)
			}
			unreadable = 0
			sleep(pollEvery)
			continue
		case v.Mergeable != "UNKNOWN" && v.Mergeable != "CONFLICTING":
			return 0
		}
		unreadable = 0
		if computing++; computing >= maxFailures {
			fmt.Fprintf(out, "ship: GitHub does not say yet whether pr:#%s can be merged; asking again after the tests\n", pr)
			return 0
		}
		sleep(pollEvery)
	}
	return 3 // interrupted
}

func viewArgs(pr, repo string) []string {
	return []string{"pr", "view", pr, "-R", repo, "--json", "mergeable,mergeStateStatus,headRefOid"}
}

func checksArgs(pr, repo string) []string {
	return []string{"pr", "checks", pr, "-R", repo, "--json", "name,state,bucket"}
}

var (
	slugRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	stateRe = regexp.MustCompile(`^(OPEN|CLOSED|MERGED)$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ghJSON decodes the JSON document of gh's stdout into v; false when there is none. gh 2.106 prints a multi-line
// "hint: ..." block on stderr beside its answer when it runs under an agent; only stdout is read, and even there only
// the document counts: it is the first line that begins with { or [ from which json.Decoder reads a whole JSON value
// (it may span lines and stops at its end), so text printed before or after it is never data.
func ghJSON(stdout string, v any) bool {
	start := 0
	for _, line := range strings.SplitAfter(stdout, "\n") {
		if strings.HasPrefix(line, "{") || strings.HasPrefix(line, "[") {
			var doc json.RawMessage
			if json.NewDecoder(strings.NewReader(stdout[start:])).Decode(&doc) == nil {
				return json.Unmarshal(doc, v) == nil
			} // not a document, such as a "[notice]" line: try the next candidate
		}
		start += len(line)
	}
	return false
}

// ghLine is the first line of gh's stdout that re matches, "" when none does.
func ghLine(stdout string, re *regexp.Regexp) string {
	for _, line := range strings.Split(stdout, "\n") {
		if line = strings.TrimSpace(line); re.MatchString(line) {
			return line
		}
	}
	return ""
}

// unusable names a gh call whose answer held nothing usable, with the first 200 bytes of that answer.
func unusable(args []string, stdout string) string {
	return fmt.Sprintf("ship: gh %s gave no usable answer: %q", strings.Join(args, " "), stdout[:min(len(stdout), 200)])
}

// waitForChecks polls until the checks are green (0) or returns the exit code of the failure; the whole wait has one
// deadline. As in waitForMergeable, CONFLICTING counts only for head and when it is read twice; for another head it
// counts as an unreadable answer, so green is not accepted and five in a row end the wait with GH UNREACHABLE (exit 3).
func waitForChecks(pr, repo, head string, out io.Writer) int {
	limit := 30 * time.Minute
	if s, err := strconv.Atoi(os.Getenv("SHIP_WAIT_SECONDS")); err == nil && s > 0 {
		limit = time.Duration(s) * time.Second
	}
	start := now()
	lastSay := start.Add(-sayEvery)
	unknown, conflicts := 0, 0
	for ctx.Err() == nil {
		// UNKNOWN (still computing) is no conflict; an unreadable mergeable answer counts like unreadable checks,
		// except that a real failure of the checks still shows
		view, viewOut, viewOK := mergeable(pr, repo)
		if viewOK && view.Mergeable == "CONFLICTING" {
			if view.HeadRefOid == head {
				if conflicts++; conflicts > 1 {
					return conflicting(pr, view, out)
				}
				unknown = 0
				if now().Sub(start) >= limit {
					fmt.Fprintln(out, "CHECKS TIMED OUT")
					return 3
				}
				sleep(pollEvery)
				continue
			}
			viewOK = false
		}
		if viewOK && view.Mergeable != "UNKNOWN" {
			conflicts = 0
		}
		o, e, _ := run("gh", checksArgs(pr, repo)...)
		checked, pending := verdict(o, e)
		v := checked
		if !viewOK && v != "failed" && v != "cancelled" && v != "nopass" {
			v = "unknown"
		}
		waiting := ""
		switch v {
		case "green":
			return 0
		case "failed":
			fmt.Fprintln(out, "CHECKS FAILED")
			return 2
		case "cancelled":
			fmt.Fprintln(out, "CHECKS CANCELLED")
			return 2
		case "nopass":
			fmt.Fprintln(out, "NO PASSING CHECK")
			return 3
		case "none":
			unknown = 0
			if now().Sub(start) >= noChecksLimit {
				fmt.Fprintln(out, "NO CHECKS REPORTED")
				return 3
			}
			waiting = "the first check to be reported"
		case "pending":
			unknown = 0
			waiting = fmt.Sprintf("%d check(s) to finish", pending)
		default:
			if unknown++; unknown >= maxFailures {
				if !viewOK {
					fmt.Fprintln(out, unusable(viewArgs(pr, repo), viewOut))
				}
				if checked == "unknown" {
					fmt.Fprintln(out, unusable(checksArgs(pr, repo), o))
				}
				fmt.Fprintln(out, "GH UNREACHABLE")
				return 3
			}
			waiting = "a readable answer from GitHub"
		}
		if now().Sub(start) >= limit {
			fmt.Fprintln(out, "CHECKS TIMED OUT")
			return 3
		}
		if now().Sub(lastSay) >= sayEvery {
			fmt.Fprintf(out, "ship: waiting for %s on pr:#%s (%s elapsed)\n", waiting, pr, now().Sub(start).Round(time.Second))
			lastSay = now()
		}
		if v == "unknown" {
			sleep(retryEvery)
		} else {
			sleep(pollEvery)
		}
	}
	return 3 // interrupted
}

// mainRun is one run in the answer of `gh run list --json headSha,status,conclusion,url`.
type mainRun struct{ HeadSha, Status, Conclusion, URL string }

// runVerdict reads the newest run (gh lists it first) of that answer: passed, failed, noresult (it ended without testing
// the commit: cancelled, skipped, ...), pending, none (no run yet) or unknown (unparsable, a run of another commit, an
// unknown status).
func runVerdict(stdout, head string) (string, mainRun) {
	var rs []mainRun
	if !ghJSON(stdout, &rs) {
		return "unknown", mainRun{}
	}
	if len(rs) == 0 {
		return "none", mainRun{}
	}
	r := rs[0]
	if r.HeadSha != head {
		return "unknown", r
	}
	switch r.Status {
	case "queued", "in_progress", "requested", "waiting", "pending":
		return "pending", r
	case "completed":
		switch r.Conclusion {
		case "success":
			return "passed", r
		case "failure", "timed_out":
			return "failed", r
		case "":
			return "unknown", r
		}
		return "noresult", r
	}
	return "unknown", r
}

// withoutHint drops gh's "hint: ..." block (its first line and the indented ones) from stderr: it would fill the bytes
// unusable shows and hide the error.
func withoutHint(stderr string) string {
	var keep []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "hint: ") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// untestedByPR says why the pull request's own CI run did not test exactly the files of head, its merge commit; "" when it
// passed on them. That run tests prHead merged with main as it was then, so equal trees are not enough (a commit made and
// reverted on main while the pull request was open leaves none): prHead must also have held the main it was merged into.
// Accepted limits: a main force-pushed while the pull request was open passes these checks with a run that tested the old
// main; and a run names no base, so one of the same head against another base (a pull request retargeted to main, or a
// second one) is taken for the run against main.
func untestedByPR(root, slug, head, prHead string, out io.Writer) string {
	if prHead == "" {
		return "the head of the pull request cannot be read"
	}
	o, _, c := run("git", "-C", root, "rev-parse", head+"^2^{commit}", head+"^{tree}", prHead+"^{tree}")
	f := strings.Fields(o)
	switch {
	case c != 0 || len(f) != 3:
		return "the trees of the merge and of " + prHead + " cannot be read"
	case f[0] != prHead:
		return "it is not a merge of " + prHead
	case f[1] != f[2]:
		return "its files differ from those of " + prHead
	}
	if _, _, c := run("git", "-C", root, "merge-base", "--is-ancestor", head+"^1", head+"^2"); c != 0 {
		return "git does not confirm that " + prHead + " already held main"
	}
	v, r, why := awaitRun(slug, prHead, []string{"--event", "pull_request"}, false, out)
	switch v {
	case "passed":
		fmt.Fprintf(out, "ship: CI passed on %s, the pull request's head with the same files as %s: %s\n", prHead, head, r.URL)
		return ""
	case "failed":
		return fmt.Sprintf("the CI run of %s ended %s (%s)", prHead, r.Conclusion, r.URL)
	}
	return why
}

// mainPassed waits for the ci.yml run (Linux) of exactly the commit head on the push to main; false when it failed or the
// ship was interrupted. The pull request is merged by now and this machine runs the full tests on the files to install, so
// a run without a result is said in one line and never ends the ship.
func mainPassed(slug, head string, out io.Writer) bool {
	v, r, why := awaitRun(slug, head, []string{"--branch", "main", "--event", "push"}, true, out)
	switch v {
	case "passed":
		fmt.Fprintf(out, "ship: CI passed on %s: %s\n", head, r.URL)
	case "failed":
		fmt.Fprintf(out, "ship: the CI run of %s on main ended %s: %s (merged, not installed)\n", head, r.Conclusion, r.URL)
		return false
	case "":
		return false // interrupted: ship() prints it and sets the exit code
	default:
		fmt.Fprintf(out, "ship: %s; going on without it\n", why)
	}
	return true
}

// awaitRun reads the ci.yml run of head that filter selects until it has a verdict: passed, failed, "" when interrupted,
// anything else means no result; why is empty only for passed and failed. An unreadable answer is asked again; wait says whether a run that is
// missing or not finished is waited for.
func awaitRun(slug, head string, filter []string, wait bool, out io.Writer) (v string, r mainRun, why string) {
	args := append([]string{"run", "list", "-R", slug, "--workflow", "ci.yml"}, filter...)
	args = append(args, "--commit", head, "--json", "headSha,status,conclusion,url")
	start := now()
	lastSay := start.Add(-sayEvery)
	unknown := 0
	for ctx.Err() == nil {
		o, e, c := run("gh", args...)
		v, r = runVerdict(o, head)
		if c != 0 { // the reason is on stderr only
			v, o = "unknown", withoutHint(e)
		}
		elapsed := now().Sub(start)
		waiting, pause := "", pollEvery
		switch v {
		case "passed", "failed":
			return v, r, ""
		case "noresult":
			return v, r, fmt.Sprintf("the CI run of %s ended %s (%s)", head, r.Conclusion, r.URL)
		case "none":
			unknown = 0
			if !wait {
				return v, r, "no CI run of " + head
			}
			if elapsed >= noChecksLimit {
				return v, r, fmt.Sprintf("no CI run of %s after %s", head, elapsed.Round(time.Second))
			}
			waiting = "the CI run of " + head + " to start"
		case "pending":
			unknown = 0
			if !wait {
				return v, r, fmt.Sprintf("the CI run of %s is not finished (%s)", head, r.URL)
			}
			waiting = "the CI run of " + head + " to finish"
		default:
			if unknown++; unknown >= maxFailures {
				return v, r, strings.TrimPrefix(unusable(args, o), "ship: ")
			}
			waiting, pause = "a readable answer from GitHub", retryEvery
		}
		if elapsed >= mainRunLimit {
			return v, r, fmt.Sprintf("the CI run of %s is still not finished after %s", head, elapsed.Round(time.Second))
		}
		if now().Sub(lastSay) >= sayEvery {
			fmt.Fprintf(out, "ship: waiting for %s (%s elapsed)\n", waiting, elapsed.Round(time.Second))
			lastSay = now()
		}
		sleep(pause)
	}
	return "", r, "interrupted"
}
