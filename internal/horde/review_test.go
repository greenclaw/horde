package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

const pkgDev = "lead (dev-review-gate)"

func TestReviewRecordsCopyAndRow(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	code, out := horde(t, "review", taskDir, "reviewer", testkit.ReviewFile(t, "no findings\n"))
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	rows, err := gate.ReadReviewRows(taskDir)
	if err != nil || len(rows) != 1 || rows[0].Kind != "reviewer" || rows[0].Head != head || rows[0].SHA256 == "" {
		t.Fatalf("%v %+v", err, rows)
	}
	if got := testkit.Read(t, filepath.Join(taskDir, "reviews", rows[0].File)); got != "no findings\n" || !strings.HasSuffix(rows[0].File, "-reviewer.md") {
		t.Errorf("%q %s", got, rows[0].File)
	}
	if code, _ := horde(t, "review", taskDir, "reviewer", testkit.ReviewFile(t, "again")); code != 0 { // same second: no clobber
		t.Error("second record refused")
	}
	if rows, _ := gate.ReadReviewRows(taskDir); len(rows) != 2 || rows[0].File == rows[1].File {
		t.Errorf("%+v", rows)
	}
}

func TestReviewRefusals(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	good := testkit.ReviewFile(t, "x")
	for name, args := range map[string][]string{
		"unknown kind": {"review", taskDir, "bogus", good},
		"missing file": {"review", taskDir, "reviewer", filepath.Join(taskDir, "nope.md")},
		"empty file":   {"review", taskDir, "reviewer", testkit.ReviewFile(t, " \n")},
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
	testkit.SetPackageReview(t, taskDir, testkit.PkgSpecS)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "nothing was run") || !strings.Contains(out, "no reviewer review") || !strings.Contains(out, "no silent-failure review") {
		t.Fatalf("%d %s", code, out)
	}
	horde(t, "review", taskDir, "reviewer", testkit.ReviewFile(t, "a"))
	if code, out = horde(t, "ship", taskDir, "7"); code != 1 || strings.Contains(out, "no reviewer") || !strings.Contains(out, "no silent-failure") {
		t.Fatalf("%d %s", code, out)
	}
	horde(t, "review", taskDir, "silent-failure", testkit.ReviewFile(t, "b"))
	if code, out = horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestShipNeedsReviewOnAcceptedHead(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	testkit.SetPackageReview(t, taskDir, pkgDev)
	stopCheckWith(t, taskDir, `"head": "0000000000000000000000000000000000000000", "dirty": false`)
	horde(t, "review", taskDir, "dev-review-gate", testkit.ReviewFile(t, "old"))
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": false`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "accepted head "+head) {
		t.Fatalf("%d %s", code, out)
	}
	taskMode(t, taskDir, "subagent")
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": true`) // head rule skipped: any record suffices
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("dirty: %d %s", code, out)
	}
}

func TestShipRefusesBadPackageReviewLineAndMalformedRows(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	for _, v := range []string{"lead (something else)"} {
		testkit.SetPackageReview(t, taskDir, v)
		if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "Package review:") || !strings.Contains(out, v) {
			t.Errorf("%q: %d %s", v, code, out)
		}
	}
	testkit.SetPackageReview(t, taskDir, "lead (dev-review-gate) | lead (fresh reviewer + ...) | none   <!-- by class -->")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "pick one") {
		t.Errorf("template: %d %s", code, out)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.Replace(testkit.Read(t, filepath.Join(taskDir, "brief.md")), "Package review:", "Pkg:", 1))
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "no Package review line") {
		t.Errorf("absent: %d %s", code, out)
	}
	_, taskDir, _ = shipFixture(t, shipLabel+"echo DONE")
	testkit.SetPackageReview(t, taskDir, pkgDev)
	testkit.Write(t, filepath.Join(taskDir, "reviews.jsonl"), "not json\n")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "reviews.jsonl line 1 is malformed") {
		t.Errorf("malformed: %d %s", code, out)
	}
}

func TestShipRefusesTamperedReviewRecords(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	testkit.SetPackageReview(t, taskDir, pkgDev)
	horde(t, "review", taskDir, "dev-review-gate", testkit.ReviewFile(t, "ok"))
	rows, _ := gate.ReadReviewRows(taskDir)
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

func TestReviewWithHeadlessStopCheck(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	taskMode(t, taskDir, "subagent") // a session-mode task without a head is refused
	testkit.SetPackageReview(t, taskDir, pkgDev)
	stopCheckWith(t, taskDir, "")
	if code, out := horde(t, "review", taskDir, "dev-review-gate", testkit.ReviewFile(t, "x")); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("ship %d %s", code, out)
	}
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	if code, out := horde(t, "review", taskDir, "reviewer", testkit.ReviewFile(t, "x")); code != 1 || strings.Contains(out, "<nil>") {
		t.Errorf("%d %s", code, out)
	}
}

func TestReviewRecordsAreOwnerOnly(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	if code, out := horde(t, "review", taskDir, "reviewer", testkit.ReviewFile(t, "x")); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	rows, err := gate.ReadReviewRows(taskDir)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %+v", err, rows)
	}
	wantMode(t, filepath.Join(taskDir, "reviews.jsonl"), 0o600)
	wantMode(t, filepath.Join(taskDir, "reviews"), 0o700)
	wantMode(t, filepath.Join(taskDir, "reviews", rows[0].File), 0o600)
}
