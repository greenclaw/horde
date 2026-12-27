package report

import (
	"os"
	"testing"
)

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

func TestParseBriefBaseHeaderOnly(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/brief.md"
	body := "# Task T1: test\nTicket: none     Lead session: lead\n\n## Run config\nMode: session\nMethodology: dev\n\n## Context\nPrevious: Base: main @ deadbeef\n\n## Stage owners\nImplement: executor\n\n## Done when\n- ok\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := ParseBrief(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Base != "" {
		t.Fatalf("ParseBrief read Base sha from body instead of header: got %q, want \"\"", info.Base)
	}
}
