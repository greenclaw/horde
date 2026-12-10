package report

import "testing"

func TestBaseBranchRe(t *testing.T) {
	for brief, want := range map[string]string{
		"# Task T: x\nBase: main @ 5718284\n":                                  "main",
		"# Task T: tests on Base: a detached worktree\nBase: main @ 5718284\n": "main",
		"# Task T: x\nTicket: none     Base: origin/dev @ 5718284abc\n":        "origin/dev",
		"# Task T: x\nBase: main\n":                                            "",
		"# Task T: x\nBase: main @ zz\n":                                       "",
		"# Task T: x\nBase:  @ 5718284\n":                                      "",
	} {
		got := ""
		if m := BaseBranchRe.FindStringSubmatch(brief); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%q: %q, want %q", brief, got, want)
		}
	}
}
