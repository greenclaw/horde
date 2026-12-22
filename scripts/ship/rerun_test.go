package main

import (
	"fmt"
	"strings"
	"testing"
)

// passed lists the rerun job under its new id.
const passed = `[{"name":"test","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/actions/runs/5/job/100"}]`

func cancelledCheck(run, job int) string {
	return fmt.Sprintf(`{"name":"test","state":"CANCELLED","bucket":"cancel","link":"https://github.com/o/r/actions/runs/%d/job/%d"}`, run, job)
}

func lostJob(job int) string {
	return fmt.Sprintf(`{"id":%d,"conclusion":"cancelled","runner_name":"","steps":[]}`, job)
}

func ranJob(job int) string {
	return fmt.Sprintf(`{"id":%d,"conclusion":"cancelled","runner_name":"GitHub Actions 7","steps":[{"name":"Set up job"}]}`, job)
}

func jobsOf(jobs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(jobs, ","))
}

func (r *rig) jobs(answers ...string) { r.answers("jobs", "jn", answers) }

func list(checks ...string) string { return "[" + strings.Join(checks, ",") + "]" }

const rerunCall = "gh run rerun 5 -R o/r --failed"

func TestJobWithoutRunnerIsRerunThenGreen(t *testing.T) {
	r := newRig(t)
	r.checks(list(cancelledCheck(5, 1)), passed)
	r.jobs(jobsOf(lostJob(1)))
	out := r.do(0, "DONE")
	if r.count(rerunCall) != 1 || !strings.Contains(out, "no runner took job test of run 5: rerun 1 of 5") {
		t.Errorf("%s\n%v", out, r.calls())
	}
}

func TestRerunsStopAtFive(t *testing.T) {
	r := newRig(t)
	var checks, jobs []string
	for j := 1; j <= 6; j++ {
		checks = append(checks, list(cancelledCheck(5, j)))
		jobs = append(jobs, jobsOf(lostJob(j)))
	}
	r.checks(checks...)
	r.jobs(jobs...)
	out := r.do(2, "CHECKS CANCELLED")
	if r.count(rerunCall) != 5 || r.count("gh pr merge") != 0 || !strings.Contains(out, "after 5 reruns") {
		t.Errorf("%s\n%v", out, r.calls())
	}
}

func TestCancelledJobsThatAreNotRerun(t *testing.T) {
	actions := cancelledCheck(5, 1)
	for name, tc := range map[string]struct{ checks, jobs string }{
		"had a runner":       {list(actions), jobsOf(ranJob(1))},
		"both kinds":         {list(actions, cancelledCheck(5, 2)), jobsOf(lostJob(1), ranJob(2))},
		"not an Actions job": {list(actions, `{"name":"ext","state":"CANCELLED","bucket":"cancel","link":"https://ci.example/1"}`), jobsOf(lostJob(1))},
		"job not listed":     {list(actions), jobsOf(lostJob(9))},
		"unreadable answer":  {list(actions), "not json"},
		"no steps field":     {list(actions), `{"jobs":[{"id":1,"conclusion":"cancelled"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.checks(tc.checks)
			r.jobs(tc.jobs)
			r.do(2, "CHECKS CANCELLED")
			if r.count("gh run rerun") != 0 || r.count("gh pr merge") != 0 {
				t.Errorf("%v", r.calls())
			}
		})
	}
}

// GitHub may still show the job of the old attempt after a rerun: the same job id is no new cancellation.
func TestOldStateAfterRerunIsNotANewCancellation(t *testing.T) {
	r := newRig(t)
	old := list(cancelledCheck(5, 1))
	r.checks(old, old, passed)
	r.jobs(jobsOf(lostJob(1)))
	r.do(0, "DONE")
	if r.count(rerunCall) != 1 {
		t.Errorf("%v", r.calls())
	}
}

func TestRerunStartsTheWaitAnew(t *testing.T) {
	r := newRig(t)
	t.Setenv("SHIP_WAIT_SECONDS", "40")
	pending := `[{"name":"test","state":"QUEUED","bucket":"pending"}]`
	r.checks(pending, pending, list(cancelledCheck(5, 1)), pending, passed)
	r.jobs(jobsOf(lostJob(1)))
	r.do(0, "DONE")
}

// gh refuses to rerun a run that is still going, so the rerun waits for the other jobs of that run.
func TestRerunWaitsForTheRestOfTheRun(t *testing.T) {
	r := newRig(t)
	going := list(cancelledCheck(5, 1), `{"name":"mac","state":"IN_PROGRESS","bucket":"pending","link":"https://github.com/o/r/actions/runs/5/job/2"}`)
	r.checks(going, going, going, going, going, going, list(cancelledCheck(5, 1)), passed)
	r.jobs(jobsOf(lostJob(1)))
	r.do(0, "DONE")
	if r.count(rerunCall) != 1 || r.count("gh pr checks") != 8 {
		t.Errorf("%v", r.calls())
	}
}

func TestFailedRerunCommandCountsAndIsRetried(t *testing.T) {
	for name, tc := range map[string]struct {
		fails, code, calls int
		last               string
	}{
		"once":  {1, 0, 2, "DONE"},
		"every": {99, 2, 5, "CHECKS CANCELLED"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_RERUN_FAIL", fmt.Sprint(tc.fails))
			checks := []string{list(cancelledCheck(5, 1))}
			if tc.code == 0 {
				checks = append(checks, checks[0], passed)
			}
			r.checks(checks...)
			r.jobs(jobsOf(lostJob(1)))
			out := r.do(tc.code, tc.last)
			if r.count(rerunCall) != tc.calls || !strings.Contains(out, "HTTP 403") {
				t.Errorf("%s\n%v", out, r.calls())
			}
		})
	}
}

// The command can fail after GitHub took the rerun: the old job is then of an older attempt, not a new cancellation.
func TestRerunAcceptedDespiteAnErrorIsWaitedOut(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_RERUN_FAIL", "1")
	old := list(cancelledCheck(5, 1))
	r.checks(old, old, passed)
	r.jobs(jobsOf(lostJob(1)), jobsOf(`{"id":1,"run_attempt":1,"conclusion":"cancelled","runner_name":"","steps":[]}`, `{"id":100,"run_attempt":2,"conclusion":null,"steps":[]}`))
	r.do(0, "DONE")
	if r.count(rerunCall) != 1 {
		t.Errorf("%v", r.calls())
	}
}

// The other checks are green while GitHub lists neither the old job nor the new one: nothing is merged on that.
func TestUnlistedRerunJobIsNotGreen(t *testing.T) {
	for name, fails := range map[string]string{"accepted": "0", "accepted with an error": "1"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_RERUN_FAIL", fails)
			other := `{"name":"lint","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/actions/runs/6/job/7"}`
			r.checks(list(cancelledCheck(5, 1), other), list(other), list(other), passed)
			r.jobs(jobsOf(lostJob(1)))
			r.do(0, "DONE")
			if r.count("gh pr checks") != 4 {
				t.Errorf("%v", r.calls())
			}
		})
	}
}

func TestOldStateDoesNotHideAnUnreadableView(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE FAIL")
	r.checks(list(cancelledCheck(5, 1)))
	r.jobs(jobsOf(lostJob(1)))
	r.do(3, "GH UNREACHABLE")
}

func TestEveryJobWithoutRunnerIsNamed(t *testing.T) {
	r := newRig(t)
	mac := strings.Replace(cancelledCheck(5, 2), `"test"`, `"mac"`, 1)
	both := strings.Replace(passed, "]", `,{"name":"mac","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/actions/runs/5/job/101"}]`, 1)
	r.checks(list(cancelledCheck(5, 1), mac), both)
	r.jobs(jobsOf(lostJob(1), lostJob(2)))
	out := r.do(0, "DONE")
	if r.count(rerunCall) != 1 || !strings.Contains(out, "no runner took job test, mac of run 5: rerun 1 of 5") {
		t.Errorf("%s\n%v", out, r.calls())
	}
}

// An answer that cannot be used is named, so it does not read like a job that had a runner.
func TestUnusableJobsAnswerIsNamed(t *testing.T) {
	const call = "ship: gh api repos/o/r/actions/runs/5/jobs?filter=all&per_page=100 gave no usable answer: "
	for name, tc := range map[string]struct{ answer, want string }{
		"not json":    {"not json", "not json"},
		"no jobs":     {`{"message":"Not Found"}`, "Not Found"},
		"call failed": {"", "HTTP 403"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("GH_HINT", "") // the hint would fill the bytes the line shows
			r.checks(list(cancelledCheck(5, 1)))
			if tc.answer != "" {
				r.jobs(tc.answer)
			}
			out := r.do(2, "CHECKS CANCELLED")
			if !strings.Contains(out, call) || !strings.Contains(out, tc.want) {
				t.Errorf("%s", out)
			}
		})
	}
}
