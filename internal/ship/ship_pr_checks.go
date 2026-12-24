package ship

// One reading of the accepted head's checks for Ship command pr-merge (ship_pr_merge.go).

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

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
