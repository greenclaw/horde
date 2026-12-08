package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// setPackageReview rewrites the fixture brief's Package review line.
func setPackageReview(t *testing.T, taskDir, value string) {
	t.Helper()
	p := filepath.Join(taskDir, "brief.md")
	var out []string
	for _, l := range strings.Split(testkit.Read(t, p), "\n") {
		if strings.HasPrefix(l, "Package review:") {
			l = "Package review:     " + value
		}
		out = append(out, l)
	}
	testkit.Write(t, p, strings.Join(out, "\n"))
}

const (
	pkgDev   = "lead (dev-review-gate)"
	pkgSpecS = "lead (fresh reviewer + the matching specialist: silent-failure) <!-- note -->"
)

func reviewFile(t *testing.T, text string) string {
	p := filepath.Join(t.TempDir(), "r.md")
	testkit.Write(t, p, text)
	return p
}

func TestReviewRecordsCopyAndRow(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	code, out := horde(t, "review", taskDir, "reviewer", reviewFile(t, "no findings\n"))
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	rows, err := readReviewRows(taskDir)
	if err != nil || len(rows) != 1 || rows[0].Kind != "reviewer" || rows[0].Head != head || rows[0].SHA256 == "" {
		t.Fatalf("%v %+v", err, rows)
	}
	if got := testkit.Read(t, filepath.Join(taskDir, "reviews", rows[0].File)); got != "no findings\n" || !strings.HasSuffix(rows[0].File, "-reviewer.md") {
		t.Errorf("%q %s", got, rows[0].File)
	}
	if code, _ := horde(t, "review", taskDir, "reviewer", reviewFile(t, "again")); code != 0 { // same second: no clobber
		t.Error("second record refused")
	}
	if rows, _ := readReviewRows(taskDir); len(rows) != 2 || rows[0].File == rows[1].File {
		t.Errorf("%+v", rows)
	}
}

func TestReviewRefusals(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	good := reviewFile(t, "x")
	for name, args := range map[string][]string{
		"unknown kind": {"review", taskDir, "bogus", good},
		"missing file": {"review", taskDir, "reviewer", filepath.Join(taskDir, "nope.md")},
		"empty file":   {"review", taskDir, "reviewer", reviewFile(t, " \n")},
	} {
		if code, out := horde(t, args...); code != 1 || !strings.Contains(out, "review refused") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	if code, out := horde(t, "review", taskDir, "reviewer", good); code != 1 || !strings.Contains(out, "stop-check.json") {
		t.Errorf("no stop check: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "reviews.jsonl")); err == nil {
		t.Error("a refusal wrote a row")
	}
	if code, _ := horde(t, "review", taskDir, "reviewer"); code != 64 {
		t.Errorf("usage: %d", code)
	}
}

func TestShipNeedsRecordedReviews(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	setPackageReview(t, taskDir, pkgSpecS)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "nothing was run") || !strings.Contains(out, "no reviewer review") || !strings.Contains(out, "no silent-failure review") {
		t.Fatalf("%d %s", code, out)
	}
	horde(t, "review", taskDir, "reviewer", reviewFile(t, "a"))
	if code, out = horde(t, "ship", taskDir, "7"); code != 1 || strings.Contains(out, "no reviewer") || !strings.Contains(out, "no silent-failure") {
		t.Fatalf("%d %s", code, out)
	}
	horde(t, "review", taskDir, "silent-failure", reviewFile(t, "b"))
	if code, out = horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestShipNeedsReviewOnAcceptedHead(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	setPackageReview(t, taskDir, pkgDev)
	stopCheckWith(t, taskDir, `"head": "0000000000000000000000000000000000000000", "dirty": false`)
	horde(t, "review", taskDir, "dev-review-gate", reviewFile(t, "old"))
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": false`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "accepted head "+head) {
		t.Fatalf("%d %s", code, out)
	}
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": true`) // head rule skipped: any record suffices
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("dirty: %d %s", code, out)
	}
}

func TestShipRefusesBadPackageReviewLineAndMalformedRows(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	for _, v := range []string{"lead (something else)"} {
		setPackageReview(t, taskDir, v)
		if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "Package review:") || !strings.Contains(out, v) {
			t.Errorf("%q: %d %s", v, code, out)
		}
	}
	setPackageReview(t, taskDir, "lead (dev-review-gate) | lead (fresh reviewer + ...) | none   <!-- by class -->")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "pick one") {
		t.Errorf("template: %d %s", code, out)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.Replace(testkit.Read(t, filepath.Join(taskDir, "brief.md")), "Package review:", "Pkg:", 1))
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "no Package review line") {
		t.Errorf("absent: %d %s", code, out)
	}
	_, taskDir, _ = shipFixture(t, shipLabel+"echo DONE")
	setPackageReview(t, taskDir, pkgDev)
	testkit.Write(t, filepath.Join(taskDir, "reviews.jsonl"), "not json\n")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "reviews.jsonl line 1 is malformed") {
		t.Errorf("malformed: %d %s", code, out)
	}
}

func TestRequiredReviewKindsRealForms(t *testing.T) {
	cases := map[string]string{
		"lead (fresh reviewer)":        "reviewer",
		"none (docs only; no code)":    "",
		"none":                         "",
		"lead (acceptance by reading)": "",
		"lead (dev-review-gate)":       "dev-review-gate",
		"lead (fresh reviewer + the matching specialist: security)": "reviewer,security",
		pkgSpecS: "reviewer,silent-failure",
		"lead (acceptance by reading the corpus, seeds and a dry run)":           "",
		"lead (acceptance by reading; text only)":                                "",
		"lead (fresh reviewer + the matching specialist: security, performance)": "reviewer,security,performance",
		"lead (dev-review-gate + fresh reviewer)":                                "dev-review-gate,reviewer",
	}
	_, taskDir := testkit.TaskFixture(t)
	for v, want := range cases {
		setPackageReview(t, taskDir, v)
		got, err := requiredReviewKinds(taskDir)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
}

func TestShipRefusesTamperedReviewRecords(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	setPackageReview(t, taskDir, pkgDev)
	horde(t, "review", taskDir, "dev-review-gate", reviewFile(t, "ok"))
	rows, _ := readReviewRows(taskDir)
	cp := filepath.Join(taskDir, "reviews", rows[0].File)
	testkit.Write(t, cp, "edited")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "changed after") {
		t.Errorf("edited: %d %s", code, out)
	}
	os.Remove(cp)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "is missing") {
		t.Errorf("missing: %d %s", code, out)
	}
	testkit.Write(t, filepath.Join(taskDir, "reviews.jsonl"), `{"ts":"t","kind":"bogus","head":"h","file":"f.md","sha256":"s"}`+"\n")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "malformed") {
		t.Errorf("kind: %d %s", code, out)
	}
}

func TestDecisionNote(t *testing.T) {
	dir := t.TempDir()
	for file, wantErr := range map[string]bool{"fix-round-1.md": false, "fix-round-2.md": false, "notes.md": false, "fix-round-3.md": true, "fix-round-03.md": true, "/x/fix-round-12.md": true} {
		if err := decisionNote(dir, file); (err != nil) != wantErr {
			t.Errorf("%s: %v", file, err)
		}
	}
	if err := decisionNote(dir, "fix-round-3.md"); err == nil || !strings.Contains(err.Error(), "decision-round-3.md") {
		t.Errorf("%v", err)
	}
	testkit.Write(t, filepath.Join(dir, "decision-round-3.md"), " \n")
	if decisionNote(dir, "fix-round-3.md") == nil {
		t.Error("empty note accepted")
	}
	testkit.Write(t, filepath.Join(dir, "decision-round-3.md"), "mostly [brief]: rewrite\n")
	if err := decisionNote(dir, "fix-round-03.md"); err != nil {
		t.Error(err)
	}
}

func TestRequiredReviewKindsRefusals(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	for _, v := range []string{"lead", "lead (fresh reviewer) | none", "lead (fresh reviewer + the matching specialist: ui)", "lead (something else)"} {
		setPackageReview(t, taskDir, v)
		if got, err := requiredReviewKinds(taskDir); err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
}

func TestReviewWithHeadlessStopCheck(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	setPackageReview(t, taskDir, pkgDev)
	stopCheckWith(t, taskDir, "")
	if code, out := horde(t, "review", taskDir, "dev-review-gate", reviewFile(t, "x")); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("ship %d %s", code, out)
	}
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	if code, out := horde(t, "review", taskDir, "reviewer", reviewFile(t, "x")); code != 1 || strings.Contains(out, "<nil>") {
		t.Errorf("%d %s", code, out)
	}
}

func TestAppendLineAddsMissingNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r.jsonl")
	testkit.Write(t, p, "a")
	if err := appendLine(p, []byte("b\n")); err != nil || testkit.Read(t, p) != "a\nb\n" {
		t.Errorf("%v %q", err, testkit.Read(t, p))
	}
}

func TestDecisionNoteEdges(t *testing.T) {
	dir := t.TempDir()
	if decisionNote(dir, "fix-round-99999999999999999999.md") == nil {
		t.Error("overflow fails open")
	}
	if err := os.Mkdir(filepath.Join(dir, "decision-round-3.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := decisionNote(dir, "fix-round-3.md"); err == nil || !strings.Contains(err.Error(), "cannot read") {
		t.Errorf("%v", err)
	}
}

func TestReviewRecordsAreOwnerOnly(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	if code, out := horde(t, "review", taskDir, "reviewer", reviewFile(t, "x")); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	rows, err := readReviewRows(taskDir)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %+v", err, rows)
	}
	wantMode(t, filepath.Join(taskDir, "reviews.jsonl"), 0o600)
	wantMode(t, filepath.Join(taskDir, "reviews"), 0o700)
	wantMode(t, filepath.Join(taskDir, "reviews", rows[0].File), 0o600)
}
