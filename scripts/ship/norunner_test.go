package main

import (
	"strings"
	"testing"
)

const latestJobs = "gh api repos/o/r/actions/runs/11/jobs?filter=latest&per_page=100"

func doneJob(conclusion string) string {
	return `{"id":1,"name":"ubuntu","conclusion":"` + conclusion + `","runner_name":"GitHub Actions 7","steps":[{"name":"Set up job"}]}`
}

const unstarted = `{"id":2,"name":"macos","conclusion":"cancelled","runner_name":"","steps":[]}`

// The real case (run of 9092804): the run ended failure, ubuntu passed, no runner took macos. That is no result.
func TestFailedMainRunWithoutRunnerInstallsWithLocalTests(t *testing.T) {
	for name, jobs := range map[string]string{
		"passed":  jobsOf(doneJob("success"), unstarted),
		"skipped": jobsOf(`{"id":3,"name":"docs","conclusion":"skipped","runner_name":"","steps":[]}`, unstarted),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.runs(ciRun("completed", "failure"))
			r.jobs(jobs)
			out := r.do(0, "DONE")
			r.madeOnly("install")
			want := "ship: no runner took job macos of the CI run of 9f8e7d6000 on main (" + ciURL + "); installing with the local tests"
			if !strings.Contains(out, want) || r.count(latestJobs) != 1 || r.count("gh run rerun") != 0 {
				t.Errorf("%s\n%v", out, r.calls())
			}
		})
	}
}

func TestFailedMainRunThatRanSomethingElseStaysFailed(t *testing.T) {
	for name, tc := range map[string]struct{ jobs, say string }{
		"failed job beside an unstarted": {jobsOf(doneJob("failure"), unstarted), ""},
		"cancelled job with a runner":    {jobsOf(doneJob("success"), ranJob(2)), ""},
		"timed out beside an unstarted":  {jobsOf(doneJob("timed_out"), unstarted), ""},
		"nothing unstarted":              {jobsOf(doneJob("success")), ""},
		"partial list":                   {`{"total_count":3,"jobs":[` + unstarted + `]}`, "gave no usable answer"},
		"unreadable answer":              {"not json", "gave no usable answer"},
		"failed call":                    {"", "HTTP 403: rate limit"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.runs(ciRun("completed", "failure"))
			if tc.jobs != "" {
				r.jobs(tc.jobs)
			}
			out := r.do(2, "MAIN CHECKS FAILED")
			r.madeOnly("")
			calls := 1
			if tc.say != "" { // an unusable answer is asked again
				calls = maxFailures
			}
			if !strings.Contains(out, tc.say) || r.count("gh api") != calls || tc.say != "" && strings.Count(out, tc.say) != 1 {
				t.Errorf("%s\n%v", out, r.calls())
			}
		})
	}
}

// One transient failure of the jobs call must not leave a merged commit uninstalled.
func TestJobsOfAFailedMainRunAreAskedAgain(t *testing.T) {
	r := newRig(t)
	r.runs(ciRun("completed", "failure"))
	r.jobs("not json", jobsOf(doneJob("success"), unstarted))
	r.do(0, "DONE")
	r.madeOnly("install")
}

func TestUnstartedJobWithoutNameIsNoResult(t *testing.T) {
	r := newRig(t)
	r.runs(ciRun("completed", "failure"))
	r.jobs(jobsOf(doneJob("success"), `{"id":2,"conclusion":"cancelled","runner_name":"","steps":[]}`))
	r.do(0, "DONE")
	r.madeOnly("install")
}

func TestRunURLOfAFailedMainRun(t *testing.T) {
	for url, tc := range map[string]struct {
		code       int
		last, says string
	}{
		ciURL + "/attempts/2":                     {0, "DONE", "no runner took job macos"},
		"https://ghe.example/o/r/actions/runs/11": {2, "MAIN CHECKS FAILED", "cannot read the run id from https://ghe.example/o/r/actions/runs/11"},
	} {
		t.Run(tc.last, func(t *testing.T) {
			r := newRig(t)
			r.runs(strings.Replace(ciRun("completed", "failure"), ciURL, url, 1))
			r.jobs(jobsOf(doneJob("success"), unstarted))
			if out := r.do(tc.code, tc.last); !strings.Contains(out, tc.says) {
				t.Errorf("%s", out)
			}
		})
	}
}
