package ship

// Ship command: pr-merge, for a repository whose pull requests ship without a script of its own: horde ship waits for
// the checks of the accepted head, merges the pull request at exactly that head and reads the state again; the clean-up
// is horde ship's own. It reads no branch protection, never uses --admin or --auto, deletes no branch and installs
// nothing. Exit codes: 0 merged at the accepted head, 2 a real refusal or failure, 3 nothing merged and unknown or not
// yet (GitHub unreadable, a timeout, no checks, a conflict with the base).

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// prMergeCommand is the second reserved Ship command value, beside mergeCommand.
const prMergeCommand = "pr-merge"

const (
	prPollEvery     = 15 * time.Second
	prRetryEvery    = 20 * time.Second // after an unreadable answer
	prMaxFailures   = 5                // unreadable answers in a row
	prSayEvery      = time.Minute
	prSettle        = 30 * time.Second // between the two readings that make green count: a second workflow registers late
	prNoChecksLimit = 5 * time.Minute
	prWaitLimit     = 60 * time.Minute
	prMergeTimeout  = 2 * time.Minute
	prRunsLimit     = 1000 // gh run list --limit; as many rows may hide more
)

var repoSlugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// uncommittedRefusal says why command (merge or pr-merge) cannot merge what sc accepted, "" when it can: the accepted
// work must be a commit.
func uncommittedRefusal(command string, sc report.StopCheck) string {
	why := ""
	switch {
	case sc.Head == "":
		why = "stop-check.json has no head"
	case sc.Dirty:
		why = "the executor's tree had uncommitted changes at the stop check"
	default:
		return ""
	}
	return why + ", so what Ship command " + command + " would merge is unknown; the executor must claim completion again"
}

// prMerge is one run for pull request pr, whose accepted head is head and whose target must be base.
type prMerge struct {
	main, base, head string
	pr               int
	host, slug       string // the repository the pr calls of gh go to
	out              io.Writer
}

// mergePR runs Ship command pr-merge and returns its exit code; its last line is DONE on success, else the reason.
func mergePR(main, base string, pr int, head string, out io.Writer) int {
	m := &prMerge{main: main, base: base, head: head, pr: pr, out: out}
	code, why := m.run()
	if code != 0 {
		m.say("%s", why)
		return code
	}
	fmt.Fprintln(out, "DONE")
	return 0
}

func (m *prMerge) say(format string, a ...any) { fmt.Fprintf(m.out, "pr-merge: "+format+"\n", a...) }

// run returns 0, or an exit code and its reason. The target and the merge queue are read before the wait, to refuse
// early, and again by wait right before its last reading of the checks, since both can change meanwhile.
func (m *prMerge) run() (code int, why string) {
	if err := m.ask(m.readRepo); err != nil {
		return unreadable(err)
	}
	merged, code, why := m.state()
	if code == 0 && !merged {
		code, why = m.target()
	}
	if code != 0 {
		return code, why
	}
	if !merged {
		method, code, why := m.method()
		if code == 0 {
			code, why = m.queue()
		}
		if code == 0 {
			merged, code, why = m.wait()
		}
		if code == 0 && !merged {
			return m.merge(method)
		}
		if code != 0 {
			return code, why
		}
	}
	if code, why := m.mergedTarget(); code != 0 {
		return code, why
	}
	m.say("pr:#%d is already merged at %s", m.pr, m.head)
	return 0, ""
}

const nothingMerged = "; nothing merged"

func unreadable(err error) (int, string) {
	return 3, "GitHub gave no usable answer: " + err.Error() + nothingMerged
}

// ask repeats read until it succeeds, prMaxFailures times at most.
func (m *prMerge) ask(read func() error) error {
	for n := 1; ; n++ {
		err := read()
		if err == nil || n >= prMaxFailures {
			return err
		}
		ShipSleep(prRetryEvery)
	}
}

// gh runs one gh call in the main checkout and decodes its JSON answer into v.
func (m *prMerge) gh(v any, args ...string) error {
	out, err := repo.DoneRunFor(shipCallTimeout, nil, m.main, "gh", args...)
	if err != nil {
		return ghFailed(err, args)
	}
	return ghJSON(out, v, args...)
}

// ghFailed names a failed gh call with what gh said, in one line and without its hint block.
func ghFailed(err error, args []string) error {
	said := ghStderr(err)
	if said == "" {
		said = err.Error()
	}
	return fmt.Errorf("gh %s: %s", strings.Join(args[:min(3, len(args))], " "), repo.FirstRunes(repo.CollapseSpace(said), 400))
}

// ghStderr is what a failed gh call wrote on stderr without its "hint: ..." block (that line and the indented ones).
func ghStderr(err error) string {
	ee := (*exec.ExitError)(nil)
	if !errors.As(err, &ee) {
		return ""
	}
	var keep []string
	for _, line := range strings.Split(string(ee.Stderr), "\n") {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "hint: ") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// readRepo finds the repository gh's pr calls use, for the calls that have to name it.
func (m *prMerge) readRepo() error {
	args := []string{"repo", "view", "--json", "nameWithOwner,url"}
	var v struct{ NameWithOwner, URL string }
	if err := m.gh(&v, args...); err != nil {
		return err
	}
	u, err := url.Parse(v.URL)
	if err != nil || u.Host == "" || !repoSlugRe.MatchString(v.NameWithOwner) {
		return fmt.Errorf("gh repo view: no repository in the answer (%q, %q)", v.NameWithOwner, v.URL)
	}
	m.host, m.slug = u.Host, v.NameWithOwner
	return nil
}

type prState struct{ State, HeadRefOid, Mergeable string }

func (m *prMerge) readState() (s prState, err error) {
	args := []string{"pr", "view", strconv.Itoa(m.pr), "--json", "state,headRefOid,mergeable"}
	if err = m.gh(&s, args...); err == nil && (!slices.Contains([]string{"OPEN", "CLOSED", "MERGED"}, s.State) || !sha40Re.MatchString(s.HeadRefOid)) {
		err = fmt.Errorf("gh pr view %d: no state or head in the answer (%q, %q)", m.pr, s.State, s.HeadRefOid)
	}
	return s, err
}

// judge says whether the pull request is merged at the accepted head, or why the run must stop.
func (m *prMerge) judge(s prState) (merged bool, code int, why string) {
	switch {
	case s.State == "MERGED" && s.HeadRefOid != m.head:
		return false, 2, fmt.Sprintf("pr:#%d is merged at head %s, not at the accepted %s", m.pr, s.HeadRefOid, m.head) + nothingMerged + " by this run"
	case s.State == "MERGED":
		return true, 0, ""
	case s.State == "CLOSED":
		return false, 2, fmt.Sprintf("pr:#%d is closed and not merged", m.pr) + nothingMerged
	case s.HeadRefOid != m.head:
		return false, 2, fmt.Sprintf("the head of pr:#%d on GitHub is %s, not the accepted %s", m.pr, s.HeadRefOid, m.head) + nothingMerged
	case s.Mergeable == "CONFLICTING":
		return false, 3, fmt.Sprintf("pr:#%d conflicts with its base", m.pr) + nothingMerged
	}
	return false, 0, ""
}

func (m *prMerge) state() (merged bool, code int, why string) {
	var s prState
	if err := m.ask(func() (err error) { s, err = m.readState(); return err }); err != nil {
		code, why = unreadable(err)
		return false, code, why
	}
	return m.judge(s)
}

// mergedTarget is target for a pull request that is already merged. Its own target may have been merged and deleted
// since (the effective base is then the default branch), so a merge commit that origin's base holds is as good.
func (m *prMerge) mergedTarget() (code int, why string) {
	code, why = m.target()
	if code != 2 {
		return code, why
	}
	why = strings.TrimSuffix(why, nothingMerged)
	var v struct{ MergeCommit struct{ Oid string } }
	err := m.ask(func() error {
		err := m.gh(&v, "pr", "view", strconv.Itoa(m.pr), "--json", "mergeCommit")
		if err == nil && !sha40Re.MatchString(v.MergeCommit.Oid) {
			err = fmt.Errorf("gh pr view %d: no merge commit in the answer", m.pr)
		}
		return err
	})
	if err == nil {
		_, err = repo.DoneRunFor(NetTimeout, nil, m.main, "git", "fetch", "origin", "+refs/heads/"+m.base+":refs/remotes/origin/"+m.base)
	}
	if err == nil {
		err = leftover{main: m.main}.ancestor(v.MergeCommit.Oid, "refs/remotes/origin/"+m.base)
	}
	if err != nil {
		return 2, fmt.Sprintf("%s; pr:#%d is merged, but its merge is not proven in %s (%s): run horde done <task dir>, which tries its own proofs", why, m.pr, m.base, repo.CollapseSpace(err.Error()))
	}
	return 0, ""
}

// target refuses a pull request into another branch than base, or one whose target is unreadable.
func (m *prMerge) target() (code int, why string) {
	err := m.ask(func() error {
		text, unknown := ShipPRTarget(m.main, m.pr, m.base)
		if unknown {
			return errors.New(repo.CollapseSpace(text))
		}
		why = text
		return nil
	})
	if err != nil {
		return unreadable(err)
	}
	if why != "" {
		return 2, why + nothingMerged
	}
	return 0, ""
}

// queue refuses a base branch with a merge queue: gh would only queue the pull request, which then lands after horde
// has stopped looking. gh pr view does not show it, so GraphQL is asked.
func (m *prMerge) queue() (code int, why string) {
	owner, name, _ := strings.Cut(m.slug, "/")
	args := []string{"api", "graphql", "--hostname", m.host, "-f", "query=query($owner:String!,$name:String!,$pr:Int!)" +
		"{repository(owner:$owner,name:$name){pullRequest(number:$pr){isMergeQueueEnabled}}}",
		"-f", "owner=" + owner, "-f", "name=" + name, "-F", "pr=" + strconv.Itoa(m.pr)}
	var enabled bool
	err := m.ask(func() error {
		var v struct {
			Data struct {
				Repository struct {
					PullRequest struct{ IsMergeQueueEnabled *bool }
				}
			}
		}
		if err := m.gh(&v, args...); err != nil {
			return fmt.Errorf("whether the base has a merge queue: %w", err)
		}
		on := v.Data.Repository.PullRequest.IsMergeQueueEnabled
		if on == nil {
			return errors.New("whether the base has a merge queue: the answer does not say")
		}
		enabled = *on
		return nil
	})
	if err != nil {
		return unreadable(err)
	}
	if enabled {
		return 2, fmt.Sprintf("the base branch %s has a merge queue, which Ship command pr-merge cannot follow: use a ship command of its own", m.base) + nothingMerged
	}
	return 0, ""
}

// method is the first merge method the repository allows: merge commit, squash, rebase.
func (m *prMerge) method() (method string, code int, why string) {
	var v struct {
		Merge  *bool `json:"allow_merge_commit"`
		Squash *bool `json:"allow_squash_merge"`
		Rebase *bool `json:"allow_rebase_merge"`
	}
	err := m.ask(func() error {
		if err := m.gh(&v, "api", "--hostname", m.host, "repos/"+m.slug); err != nil {
			return fmt.Errorf("the merge methods: %w", err)
		}
		if v.Merge == nil && v.Squash == nil && v.Rebase == nil {
			return fmt.Errorf("repos/%s names no merge method (they show only to an account that may push)", m.slug)
		}
		return nil
	})
	if err != nil {
		code, why = unreadable(err)
		return "", code, why
	}
	for _, c := range []struct {
		name    string
		allowed *bool
	}{{"merge", v.Merge}, {"squash", v.Squash}, {"rebase", v.Rebase}} {
		if c.allowed != nil && *c.allowed {
			return c.name, 0, ""
		}
	}
	return "", 2, m.slug + " allows no merge method" + nothingMerged
}

// wait polls until the checks of the accepted head are green on two readings prSettle apart, or the pull request is
// merged by someone else; the whole wait has one deadline. The target and the merge queue are read again before the
// second reading, whose retries may take minutes, so that the checks are the last thing read before the merge.
func (m *prMerge) wait() (merged bool, code int, why string) {
	start := ShipNow()
	lastSay := start.Add(-prSayEvery)
	failures := 0
	var settled string // the finished checks of the last reading, "" when it was another
	var settledAt time.Time
	for {
		at := ShipNow()
		s, err := m.readState()
		var c checksRead
		if err == nil {
			if merged, code, why := m.judge(s); merged || code != 0 {
				return merged, code, why
			}
			if settled != "" {
				code, why := m.target()
				if code == 0 {
					code, why = m.queue()
				}
				if code != 0 {
					return false, code, why
				}
			}
			c, err = m.readChecks()
		}
		elapsed := ShipNow().Sub(start)
		waiting, pause := "", prPollEvery
		if err != nil {
			if failures++; failures >= prMaxFailures {
				code, why := unreadable(err)
				return false, code, why
			}
			c = checksRead{}
			waiting, pause = "a readable answer from GitHub ("+err.Error()+")", prRetryEvery
		} else {
			failures = 0
		}
		switch {
		case len(c.failed) > 0:
			return false, 2, "checks failed: " + strings.Join(c.failed, ", ") + nothingMerged
		case len(c.cancelled) > 0:
			return false, 2, "checks cancelled: " + strings.Join(c.cancelled, ", ") + nothingMerged
		case err != nil:
		case c.none:
			if elapsed >= prNoChecksLimit {
				return false, 3, fmt.Sprintf("no check reported on %s after %s; a repository without any checks needs a ship command of its own", m.head, elapsed.Round(time.Second)) + nothingMerged
			}
			waiting = "the first check to be reported"
		case c.pending > 0 || c.set == "": // a run without a check yet is no result either
			if waiting = fmt.Sprintf("%d check(s) or workflow run(s) to finish", c.pending); c.pending == 0 {
				waiting = "a check of the finished workflow runs"
			}
		case c.set == settled && at.Sub(settledAt) >= prSettle:
			if !c.passed {
				return false, 3, "every check of " + m.head + " was skipped, none passed" + nothingMerged
			}
			return false, 0, ""
		default:
			if c.set != settled {
				settledAt = ShipNow()
			}
			waiting, pause = "a second reading of the finished checks", prSettle
		}
		settled = c.set
		if elapsed >= prWaitLimit {
			return false, 3, fmt.Sprintf("still waiting for %s after %s", waiting, elapsed.Round(time.Second)) + nothingMerged
		}
		if ShipNow().Sub(lastSay) >= prSayEvery {
			m.say("waiting for %s (%s elapsed)", waiting, elapsed.Round(time.Second))
			lastSay = ShipNow()
		}
		ShipSleep(min(pause, prWaitLimit-elapsed))
	}
}

// checksRead is one reading of the accepted head's workflow runs and of the pull request's checks.
type checksRead struct {
	failed, cancelled []string
	pending           int
	none              bool // no workflow run and no check
	passed            bool
	set               string // every run and check with its result, when all of them have finished; else ""
}

// readChecks reads the workflow runs, then the checks. A run can end without a check of its own (a workflow file that
// does not start), so the newest run of each workflow and event has to have succeeded too; an older run only has to be over.
func (m *prMerge) readChecks() (c checksRead, err error) {
	args := []string{"run", "list", "--commit", m.head, "--limit", strconv.Itoa(prRunsLimit), "--json", "databaseId,status,conclusion,event,workflowDatabaseId,workflowName"}
	var runs []struct {
		DatabaseID, WorkflowDatabaseID          int64
		Status, Conclusion, Event, WorkflowName string
	}
	if err := m.gh(&runs, args...); err != nil {
		return c, err
	}
	if len(runs) >= prRunsLimit {
		return c, fmt.Errorf("gh run list: %d runs of %s, there may be more", len(runs), m.head)
	}
	var set []string
	newest := map[string]int64{}
	key := func(workflow int64, event string) string { return fmt.Sprintf("%d %s", workflow, event) }
	for _, r := range runs {
		if r.DatabaseID == 0 || r.Status == "" || r.Status == "completed" && r.Conclusion == "" {
			return c, fmt.Errorf("gh run list: a run without an id, a status or a conclusion (%+v)", r)
		}
		k := key(r.WorkflowDatabaseID, r.Event)
		newest[k] = max(newest[k], r.DatabaseID)
	}
	for _, r := range runs {
		name := fmt.Sprintf("workflow %q (%s)", r.WorkflowName, r.Conclusion)
		set = append(set, fmt.Sprintf("run %d %s", r.DatabaseID, r.Conclusion))
		switch {
		case r.Status != "completed":
			c.pending++
		case r.DatabaseID != newest[key(r.WorkflowDatabaseID, r.Event)]:
		case r.Conclusion == "cancelled":
			c.cancelled = append(c.cancelled, name)
		case !slices.Contains([]string{"success", "skipped", "neutral"}, r.Conclusion):
			c.failed = append(c.failed, name)
		}
	}

	args = []string{"pr", "checks", strconv.Itoa(m.pr), "--json", "name,state,bucket,workflow"}
	out, callErr := repo.DoneRunFor(shipCallTimeout, nil, m.main, "gh", args...)
	exit := 0
	if ee := (*exec.ExitError)(nil); errors.As(callErr, &ee) {
		exit = ee.ExitCode()
	} else if callErr != nil {
		return c, ghFailed(callErr, args)
	}
	var checks []struct{ Name, State, Bucket, Workflow string }
	if err := ghJSON(out, &checks, args...); err != nil {
		if exit == 1 && strings.Contains(ghStderr(callErr), "no checks reported") {
			c.none = len(runs) == 0
			return c, nil
		}
		if callErr != nil {
			err = ghFailed(callErr, args)
		}
		return c, err
	}
	bad := false // a result that gh reports with exit 1 (failed) or 8 (pending)
	for _, k := range checks {
		name := fmt.Sprintf("%q", k.Name)
		set = append(set, fmt.Sprintf("check %q %q %s", k.Workflow, k.Name, k.Bucket))
		switch k.Bucket {
		case "pass":
			c.passed = true
		case "skipping":
		case "fail":
			c.failed, bad = append(c.failed, name), true
		case "cancel":
			c.cancelled, bad = append(c.cancelled, name), true
		case "pending":
			c.pending, bad = c.pending+1, true
		default:
			return c, fmt.Errorf("gh pr checks %d: check %s has the unknown bucket %q", m.pr, name, k.Bucket)
		}
	}
	if exit != 0 && (!bad || exit != 1 && exit != 8) {
		return c, fmt.Errorf("%w (exit %d, but no failed or pending check in its answer)", ghFailed(callErr, args), exit)
	}
	c.none = len(runs)+len(checks) == 0
	if c.pending == 0 && len(checks) > 0 {
		slices.Sort(set)
		c.set = strings.Join(set, "\n")
	}
	return c, nil
}

// mergeRefusedRe matches gh's own refusal and GitHub's answer to the merge itself: that merge did not happen. Any other
// failure (a lost connection, a 5xx) leaves the outcome unknown.
var mergeRefusedRe = regexp.MustCompile(`(?i)is not mergeable|\(mergePullRequest\)`)

// merge calls gh pr merge once and believes only the state read afterwards: a lost reply may hide a merge, and an
// accepted call may have only queued one.
func (m *prMerge) merge(method string) (code int, why string) {
	m.say("merging pr:#%d at the accepted head %s (%s)", m.pr, m.head, method)
	args := []string{"pr", "merge", strconv.Itoa(m.pr), "--" + method, "--match-head-commit", m.head}
	said, refused := "", false // gh's reason, first in every line about a failed call
	if _, err := repo.DoneRunFor(prMergeTimeout, nil, m.main, "gh", args...); err != nil {
		said = ghFailed(err, args).Error() + "; "
		refused = mergeRefusedRe.MatchString(ghStderr(err)) && !strings.Contains(ghStderr(err), "Something went wrong")
		if refused {
			said = "GitHub refused the merge: " + said
		} else {
			said = "the merge call failed: " + said
		}
	}
	var s prState
	var err error
	for n := 1; ; n++ {
		if s, err = m.readState(); err == nil && s.State == "MERGED" {
			break
		}
		if n >= prMaxFailures || refused && err == nil {
			if err != nil {
				return 2, fmt.Sprintf("%swhether pr:#%d is merged is unknown (%v); run horde ship again with its number: a merged one goes on with the clean-up", said, m.pr, err)
			}
			state := strings.ToLower(s.State)
			if s.HeadRefOid != m.head {
				state += " at head " + s.HeadRefOid + ", not the accepted " + m.head + ","
			}
			if refused {
				return 2, fmt.Sprintf("%spr:#%d is still %s", said, m.pr, state)
			}
			return 2, fmt.Sprintf("%spr:#%d is %s after the merge call and may be queued or land later: look at it on GitHub", said, m.pr, state)
		}
		if err != nil {
			ShipSleep(prRetryEvery)
		} else {
			ShipSleep(shipPollEvery)
		}
	}
	if s.HeadRefOid != m.head {
		return 2, fmt.Sprintf("pr:#%d is merged at head %s, not at the accepted %s", m.pr, s.HeadRefOid, m.head)
	}
	if said != "" {
		m.say("%sbut pr:#%d is merged: going on", said, m.pr)
	}
	return 0, ""
}
