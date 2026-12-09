package gate

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"horde/internal/testkit"
)

func TestGateVerdict(t *testing.T) {
	for answer, want := range map[string]string{
		"no findings\nVerdict: ship":               "Verdict: ship",
		"x:1, a\n**Verdict:** fix first":           "Verdict: fix first",
		"Verdict: fix first\nagain\nVerdict: ship": "Verdict: ship",
		"Verdict: maybe":                           "",
		"the Verdict: ship line goes last":         "",
	} {
		if got := gateVerdict(answer); got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
}

func TestParseReviewLiveShapes(t *testing.T) {
	for f, want := range map[string]int{"preamble": 0, "nodash": 4, "nodash-indented": 1} {
		text := testkit.Read(t, "testdata/live-"+f+".md")
		p := parseReview(text)
		if p.bad != "" || len(p.findings) != want || gateVerdict(text) != "Verdict: ship" {
			t.Errorf("%s: bad %q, %d findings, want %d", f, p.bad, len(p.findings), want)
		}
		if n := len(regexp.MustCompile(`(?m)^(- )?F[0-9]+ \|`).FindAllString(text, -1)); n != len(p.findings) {
			t.Errorf("%s: %d F lines, %d parsed", f, n, len(p.findings))
		}
	}
	if p := parseReview(testkit.Read(t, "testdata/live-nodash-indented.md")); len(p.findings) != 1 || !strings.Contains(p.findings[0], "\n  Input:") || !strings.Contains(p.findings[0], "\n  A command the hook wraps") || !strings.Contains(p.findings[0], "proofOf.") {
		t.Errorf("continuation lines lost: %q", p.findings)
	}
	for _, pre := range []string{"Status: ok\nF1 | x", "Note\n- F1 | bad", "**F1** | x", "* F1 | x", "1. F1 | x", "Finding 1: x", "Findings:\n- Found a race in x.go:12", "### F1 | important | a.go:3 | x", "[F1] x", "(F1) x", "| F1 | x |", "Status: ok\n- a list", "Not a status", "Status: partial.\n\nThe handler leaks a goroutine at x.go:12.", "Status: ok\n\nThe loop in b.go leaks the handle", "Status: found a race in a.go:12, the lock is not held", "**Verdict: fix first**", "> Verdict: fix first", "Verdict: fix first"} {
		if parseReview(pre+"\nNo findings.\nVerdict: ship").bad == "" {
			t.Errorf("preamble %q parsed", pre)
		}
	}
}

func TestParseReview(t *testing.T) {
	for _, f := range []string{"testdata/review-freeform-fix-first.md", "testdata/review-freeform-ship.md"} {
		if p := parseReview(testkit.Read(t, f)); p.bad == "" {
			t.Errorf("%s parsed: %+v", f, p)
		}
	}
	for answer, want := range map[string]string{ // findings or "bad: <line>"
		"No findings.\nVerdict: ship\nVerified: x":                                              "0",
		"\nNo findings.\n\nVerdict: ship\n":                                                     "0",
		"- F1 | important | a.go:1 | x\n\n- F2 | Minor | b.go | y\nVerdict: fix first":          "2",
		"- F1 | minor | a.go | x\n  more\n\tand more\nVerdict: ship\nVerified: x\nanything":     "1",
		"No findings.\nVerdict: fix first":                                                      "bad: Verdict: fix first",
		"- F1 | important | a.go:1 | x":                                                         "bad: no Verdict line",
		"Verdict: ship":                                                                         "bad: no findings part before Verdict: ship",
		"Findings\n- F1 | important | a.go:1 | x\nVerdict: fix first":                           "bad: Findings",
		"- F1 | a.go:1 | x\nVerdict: fix first":                                                 "bad: - F1 | a.go:1 | x",
		"- F1 | high | a.go:1 | x\nVerdict: fix first":                                          "bad: - F1 | high | a.go:1 | x",
		"- F1 | important | <file>:<line> | x\nVerdict: fix first":                              "bad: - F1 | important | <file>:<line> | x",
		"  indented first\nVerdict: ship":                                                       "bad:   indented first",
		"No findings.\n- F1 | minor | a.go | x\nVerdict: ship":                                  "bad: - F1 | minor | a.go | x",
		"- F1 | minor | a.go | x\nNo findings.\nVerdict: ship":                                  "bad: No findings.",
		"- F1 | minor | a.go | x\n**Verdict:** fix first":                                       "bad: **Verdict:** fix first",
		"- F1 | minor | a.go | x\nVerdict: fix first (F1 only)":                                 "bad: Verdict: fix first (F1 only)",
		"no findings\nVerdict: ship":                                                            "bad: no findings",
		"No findings.\nVerdict: ship\nVerified: x\n- F1 | important | a.go:1 | late":            "bad: after Verdict: ship: - F1 | important | a.go:1 | late",
		"No findings.\nVerdict: ship\nVerdict: fix first":                                       "bad: after Verdict: ship: Verdict: fix first",
		"No findings.\nVerdict: ship\nVerified: x\n**Verdict:** fix first":                      "bad: after Verdict: ship: **Verdict:** fix first",
		"- F1 | minor | a.go | x\nVerdict: fix first\nVerified: y\n- F2 | important | b.go | z": "bad: after Verdict: fix first: - F2 | important | b.go | z",
		"- F1 | minor | a.go | says Verdict: ship\nVerdict: fix first\nVerified: the verdict":   "1",
		"- F1 | minor | a.go | x\n - F2 | minor | b.go | y\nVerdict: fix first":                 "bad:  - F2 | minor | b.go | y",
	} {
		p := parseReview(answer)
		got := fmt.Sprint(len(p.findings))
		if p.bad != "" {
			got = "bad: " + p.bad
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
	p := parseReview("- F1 | important | a.go:1 | x\n  y\n- F2 | minor | b | z\nVerdict: fix first")
	if !slices.Equal(p.findings, []string{"- F1 | important | a.go:1 | x\n  y", "- F2 | minor | b | z"}) || p.counts() != "(1 important, 1 minor)" {
		t.Errorf("%q %s", p.findings, p.counts())
	}
}
