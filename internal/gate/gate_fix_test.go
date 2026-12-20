package gate

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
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
		"Findings\n- F1 | important | a.go:1 | x\nVerdict: fix first":                           "1",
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

// Issue 96: text before the first F line is forwarded with it; prose before "No findings." is never clean.
func TestParseReviewProse(t *testing.T) {
	case1 := testkit.Read(t, "testdata/review-prose-case1.md")
	p := parseReview(case1)
	pre := "Reviewed the diff against the brief and the merge code. I found one minor issue and nothing blocking.\nNo findings beyond:\n- F1 | minor | internal/ship/ship_merge.go:117 | "
	if p.bad != "" || len(p.findings) != 1 || p.counts() != "(0 important, 1 minor)" || !strings.HasPrefix(p.findings[0], pre) ||
		!strings.Contains(p.findings[0], "\n  - Result: the owner's pending merge is discarded") || p.prose != "" {
		t.Fatalf("case1: %+v", p)
	}
	if p := parseReview("Findings\n- F1 | important | a.go:1 | x\nVerdict: fix first"); len(p.findings) != 1 || p.findings[0] != "Findings\n- F1 | important | a.go:1 | x" {
		t.Errorf("Findings heading: %q", p.findings)
	}
	if p := parseReview(testkit.Read(t, "testdata/review-prose-case2.md")); p.bad == "" || p.prose != "The change is a mechanical move, and I found nothing in it that opens a security problem." {
		t.Errorf("case2: %+v", p)
	}
	for _, pre := range []string{ // the plan critique's adversarial inputs (wf_0f4b2df3-a5b)
		"The new lock in store.go is never released when the write fails, so the next ship hangs.",
		"I read the diff.\n\nOne important issue: shipMerge drops the owner's merge.",
		"Status: ok\n\nThe loop in b.go leaks the handle",
		"Verdict: fix first",
	} {
		if p := parseReview(pre + "\nNo findings.\nVerdict: ship"); p.bad == "" || len(p.findings) != 0 {
			t.Errorf("%q read as clean: %+v", pre, p)
		}
	}
	for answer, rerun := range map[string]bool{ // a re-run only when the prose is the one line off the format
		"Verdict: fix first\nNo findings.\nVerdict: ship":               false,
		"prose\nNo findings.\n- F1 | minor | a.go | x\nVerdict: ship":   false,
		"prose\nNo findings.\nVerdict: fix first":                       false,
		"prose\nNo findings.\nVerdict: ship\nVerdict: fix first":        false,
		"Status: ok\nNo findings.\nVerdict: fix first":                  false,
		"No findings.\nVerdict: ship":                                   false,
		"prose\n\nmore prose\nNo findings.\nVerdict: ship\nVerified: x": true,
	} {
		if p := parseReview(answer); (p.prose != "") != rerun {
			t.Errorf("%q: prose %q, want a re-run %v", answer, p.prose, rerun)
		}
	}
	for _, answer := range []string{ // risk list: a none line or an off-format F line before a valid one stays unparsed
		"No findings\n- F1 | minor | a.go | x\nVerdict: fix first",
		" No findings.\n- F1 | minor | a.go | x\nVerdict: fix first",
		"no findings.\n- F1 | minor | a.go | x\nVerdict: fix first",
		"- F1 | high | a.go | x\n- F2 | minor | b.go | y\nVerdict: fix first",
		"  - F1 | important | a.go:1 | x\n- F2 | minor | b.go | y\nVerdict: fix first",
		"### F1 | important | a.go:1 | x\n- F2 | minor | b.go | y\nVerdict: fix first",
		"**F1** a.go:1 x\n- F2 | minor | b.go | y\nVerdict: fix first",
	} {
		if p := parseReview(answer); p.bad == "" {
			t.Errorf("%q parsed: %+v", answer, p)
		}
	}
	for _, answer := range []string{"No findings.\nprose\n- F1 | minor | a.go | x\nVerdict: ship", "Verdict: fix first\n- F1 | minor | a.go | x\nVerdict: fix first", "**Verdict:** ship\n- F1 | minor | a.go | x\nVerdict: fix first"} {
		if p := parseReview(answer); p.bad == "" {
			t.Errorf("%q parsed: %+v", answer, p)
		}
	}
}

// Fix round 1: a lead-in checklist ("- [x] a.go") forwarded with F1 is no finding of its own.
func TestRoundFindingsCountsLabelsOnly(t *testing.T) {
	p := parseReview("Checked:\n- [x] a.go\n- [x] b.go\n- F1 | minor | a.go:1 | x\nVerdict: ship")
	if p.bad != "" || len(p.findings) != 1 {
		t.Fatalf("%+v", p)
	}
	body := "\n## reviewer\n- [review] " + strings.TrimPrefix(p.findings[0], "- ") + "\n" // as decide writes it
	for text, want := range map[string]int{
		body: 1,
		"- [review] F1 kept\n- [fix] the lead's own finding\n- [brief] b\n- [execution] e\n": 4,
		"- [ ] todo\n- [x] done\n  - [review] quoted\n":                                      0,
	} {
		if got := roundFindings(text); got != want {
			t.Errorf("%q: %d findings, want %d", text, got, want)
		}
	}
}

// Fix round 1: free text between the last finding and the Verdict is no continuation line, so the answer stays
// unparsed and goes to the lead, never dropped.
func TestParseReviewTextAfterFindings(t *testing.T) {
	answer := "- F1 | minor | internal/gate/gate.go:424 | the re-send count counts every \"- [\" line\n  Input: a lead-in checklist\n\n" +
		"Risk-list answers I checked against the code:\n- 1: fixed in f958df9\n- 2: fixed in f958df9\n\nVerdict: ship\nVerified: x"
	if p := parseReview(answer); p.bad != "Risk-list answers I checked against the code:" || p.prose != "" {
		t.Errorf("%+v", p)
	}
}

// The "No findings." marker run into the status sentence takes the prose rules (REGEN-NONE, 2026-12-13).
func TestParseReviewMarkerOnTheSentenceLine(t *testing.T) {
	const live = "I read the diff and the tests, then writing the review."
	if p := parseReview(live + "No findings.\nVerdict: ship\n"); p.prose != live {
		t.Errorf("run-on marker: %+v, want the prose path", p)
	}
	if p := parseReview("Status: done. No findings.  \r\nVerdict: ship\n"); p.bad != "" || len(p.findings) != 0 {
		t.Errorf("Status paragraph: %+v, want clean", p)
	}
	for _, answer := range []string{
		"I saw No findings. in the old report.\nVerdict: ship",
		"Status: ok. No findings.\nVerdict: fix first",
		"Status: ok. No findings.\nVerdict: ship No findings.", // a Verdict line is never split
	} {
		if p := parseReview(answer); p.bad == "" || p.prose != "" {
			t.Errorf("%q: %+v, want unparsed", answer, p)
		}
	}
	// An answer with a marker line of its own is read as written: no second marker is made (risk list).
	if p := parseReview("Status: A. No findings.\nI read B.\nNo findings.\nVerdict: ship"); p.prose != "Status: A. No findings.\nI read B." {
		t.Errorf("run-on line in a Status paragraph: %+v, want the prose path", p)
	}
	if p := parseReview("Status ok. No findings.\nNo findings.\nVerdict: ship"); p.prose != "Status ok. No findings." {
		t.Errorf("run-on line before a marker line: %+v, want the prose path", p)
	}
	p := parseReview("- F1 | minor | a.go:1 | the test prints No findings.\n  and again No findings.\nVerdict: fix first")
	if p.bad != "" || len(p.findings) != 1 || !strings.HasSuffix(p.findings[0], "and again No findings.") {
		t.Errorf("F line: %+v", p)
	}
}
