package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

func TestRequiredReviewKindsRealForms(t *testing.T) {
	cases := map[string]string{
		"lead (fresh reviewer)":        "reviewer",
		"none (docs only; no code)":    "",
		"none":                         "",
		"lead (acceptance by reading)": "",
		"lead (dev-review-gate)":       "dev-review-gate",
		"lead (fresh reviewer + the matching specialist: security)": "reviewer,security",
		testkit.PkgSpecS: "reviewer,silent-failure",
		"lead (acceptance by reading the corpus, seeds and a dry run)":                         "",
		"lead (acceptance by reading; text only)":                                              "",
		"lead (fresh reviewer + the matching specialist: security, performance)":               "reviewer,security,performance",
		"lead (dev-review-gate + fresh reviewer)":                                              "dev-review-gate,reviewer",
		"lead (fresh reviewer; non-security and security-minded notes)":                        "reviewer",
		"lead (fresh reviewer + the matching specialist: security) (not performance-critical)": "reviewer,security",
	}
	_, taskDir := testkit.TaskFixture(t)
	for v, want := range cases {
		testkit.SetPackageReview(t, taskDir, v)
		got, err := requiredReviewKinds(taskDir)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
}

func TestRequiredReviewKindsRefusals(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	for _, v := range []string{"lead", "lead (fresh reviewer) | none", "lead (fresh reviewer + the matching specialist: ui)", "lead (something else)", "lead (fresh reviewer + security)", "lead (fresh reviewer + silent-failure)", "lead (dev-review-gate + performance)", "lead (fresh reviewer + Security)", "lead (fresh reviewer + SECURITY)", "lead (fresh reviewer + the matching specialist: performance) + security"} {
		testkit.SetPackageReview(t, taskDir, v)
		if got, err := requiredReviewKinds(taskDir); err == nil || !strings.Contains(err.Error(), v) || (strings.Contains(strings.ToLower(v), "security") || strings.Contains(v, "performance") || strings.Contains(v, "silent-failure")) && !strings.Contains(err.Error(), "the matching specialist: ") && !strings.Contains(err.Error(), "unknown specialist") && !strings.Contains(err.Error(), "no package review") {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
}

func TestReviewWarnsOffFormat(t *testing.T) {
	for name, c := range map[string]struct {
		kind, text string
		warn       bool
	}{
		"free text first": {"reviewer", "I read the diff.\nNo findings.\nVerdict: ship\n", true},
		"exact format":    {"reviewer", "No findings.\nVerdict: ship\n", false},
		"dev-review-gate": {"dev-review-gate", "I read the diff.\nNo findings.\nVerdict: ship\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "stop-check.json"), []byte(`{"head":"abc"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errb strings.Builder
			if code := RunReview([]string{dir, c.kind, testkit.ReviewFile(t, c.text)}, &out, &errb); code != 0 || !strings.Contains(out.String(), "review: recorded") {
				t.Fatalf("not recorded: %d %s %s", code, out.String(), errb.String())
			}
			if got := strings.Contains(errb.String(), "is off the review format"); got != c.warn {
				t.Fatalf("warn=%v want %v: %s", got, c.warn, errb.String())
			}
		})
	}
}
