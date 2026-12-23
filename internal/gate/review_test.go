package gate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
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

func TestReviewLineRefusal(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	// requiredReviewKinds itself stays unchanged so running tasks with "or" are not refused at gate/ship.
	const templateSpec = "lead (fresh reviewer + the matching specialist: security, performance or silent-failure)"
	testkit.SetPackageReview(t, taskDir, templateSpec)
	if got, err := requiredReviewKinds(taskDir); err != nil || strings.Join(got, ",") != "reviewer,security,performance,silent-failure" {
		t.Fatalf("requiredReviewKinds changed: %v %v", got, err)
	}

	refused := map[string][]string{
		"loose silent-failure": {
			"lead (fresh reviewer + silent-failure)",
			"names silent-failure outside a specialist list",
		},
		"template specialist list": {
			templateSpec,
			templateSpec,
			"still offers a choice",
			"comma",
			"and",
			"lead (fresh reviewer)",
		},
		"security or performance": {
			"lead (fresh reviewer + the matching specialist: security or performance)",
			"security or performance",
			"still offers a choice",
			"lead (fresh reviewer)",
		},
		"unknown specialist": {
			"lead (fresh reviewer + the matching specialist: ui)",
			"unknown specialist \"ui\"",
		},
		"template options": {
			"lead (fresh reviewer) | none",
			"still lists the template options",
		},
		"unclosed specialist list with or": {
			"lead (fresh reviewer + the matching specialist: security or performance",
			"still offers a choice",
			"lead (fresh reviewer)",
		},
		"none with pipe": {
			"none | lead (fresh reviewer)",
			"none | lead (fresh reviewer)",
			"still lists the template options",
		},
		"none or lead": {
			"none or lead (fresh reviewer)",
			"none or lead (fresh reviewer)",
			"still offers a choice",
		},
		"dev-review-gate or fresh reviewer": {
			"lead (dev-review-gate) or lead (fresh reviewer)",
			"still offers a choice",
		},
		"dev-review-gate or fresh reviewer same parens": {
			"lead (dev-review-gate or fresh reviewer)",
			"still offers a choice",
		},
		"fresh reviewer or none": {
			"lead (fresh reviewer) or none",
			"still offers a choice",
		},
		"second specialist list": {
			"lead (fresh reviewer + the matching specialist: security) (specialist: performance or silent-failure)",
			"more than one specialist: list",
		},
		"empty specialist list": {
			"lead (fresh reviewer + the matching specialist: )",
			"empty specialist list",
			"lead (fresh reviewer)",
		},
		"slash-separated specialists": {
			"lead (fresh reviewer + the matching specialist: security/performance/silent-failure)",
			"still offers a choice",
			"comma",
			"and",
			"lead (fresh reviewer)",
		},
		"acceptance or fresh reviewer": {
			"lead (acceptance by reading) or lead (fresh reviewer)",
			"still offers a choice",
		},
	}
	for name, tc := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			testkit.SetPackageReview(t, taskDir, tc[0])
			got := ReviewLineRefusal(taskDir)
			if got == "" {
				t.Fatalf("ReviewLineRefusal(%q) = \"\", want refusal", tc[0])
			}
			for _, want := range tc[1:] {
				if !strings.Contains(got, want) {
					t.Errorf("ReviewLineRefusal(%q) = %q, want substring %q", tc[0], got, want)
				}
			}
		})
	}

	// Missing Package review line.
	t.Run("refused/missing line", func(t *testing.T) {
		_, d := testkit.TaskFixture(t)
		p := filepath.Join(d, "brief.md")
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var keep []string
		for _, l := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(l, "Package review:") {
				keep = append(keep, l)
			}
		}
		if err := os.WriteFile(p, []byte(strings.Join(keep, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ReviewLineRefusal(d)
		if !strings.Contains(got, "has no Package review line") {
			t.Errorf("missing line: got %q", got)
		}
	})

	// Missing brief.md returns requiredReviewKinds's error.
	t.Run("refused/missing brief", func(t *testing.T) {
		d := t.TempDir()
		if got := ReviewLineRefusal(d); got == "" {
			t.Error("missing brief.md returned empty refusal")
		}
	})

	allowed := map[string]string{
		"none":                  "none",
		"none with reason":      "none - docs only",
		"fresh reviewer":        "lead (fresh reviewer)",
		"dev-review-gate":       "lead (dev-review-gate)",
		"one specialist":        "lead (fresh reviewer + the matching specialist: security)",
		"two comma":             "lead (fresh reviewer + the matching specialist: security, performance)",
		"two and":               "lead (fresh reviewer + the matching specialist: security and performance)",
		"or outside parens":     "lead (fresh reviewer + the matching specialist: security, performance) (perf or sec)",
		"or inside comment":     "lead (fresh reviewer + the matching specialist: security) <!-- performance or silent-failure -->",
		"none mentioning or":    "none - no specialist: security or performance",
		"none reason options":   "none - the dev-review-gate or fresh reviewer runs on the integration branch",
		"none reason paren or":  "none - (a) or lead runs it after merge",
		"acceptance by reading": "lead (acceptance by reading; text only)",
	}
	for name, v := range allowed {
		t.Run("allowed/"+name, func(t *testing.T) {
			testkit.SetPackageReview(t, taskDir, v)
			if got := ReviewLineRefusal(taskDir); got != "" {
				t.Errorf("ReviewLineRefusal(%q) = %q, want \"\"", v, got)
			}
		})
	}
}

func TestReviewWarnsOffFormat(t *testing.T) {
	prose := "I read the diff.\nNo findings.\nVerdict: ship\n"
	for name, c := range map[string]struct {
		kind  string
		texts []string // recorded in order on one head; the last one is judged
		want  string   // "" = no warning
	}{
		"prose, first record":  {"reviewer", []string{prose}, "run the reviewer once more"},
		"prose, second record": {"reviewer", []string{prose, prose}, "hand this task to the lead"},
		"other bad":            {"reviewer", []string{"No findings.\nVerdict: ship\nstray text\nVerdict: fix first\n"}, "hand this task to the lead"},
		"control bytes":        {"reviewer", []string{"\x1b[31mred\nNo findings.\nVerdict: ship\n"}, "run the reviewer once more"},
		"exact format":         {"reviewer", []string{"No findings.\nVerdict: ship\n"}, ""},
		"dev-review-gate":      {"dev-review-gate", []string{prose}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "stop-check.json"), []byte(`{"head":"abc"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errb strings.Builder
			for _, text := range c.texts {
				out.Reset()
				errb.Reset()
				if code := RunReview([]string{dir, c.kind, testkit.ReviewFile(t, text)}, &out, &errb); code != 0 || !strings.Contains(out.String(), "review: recorded") {
					t.Fatalf("not recorded: %d %s %s", code, out.String(), errb.String())
				}
			}
			e := errb.String()
			if c.want == "" {
				if e != "" {
					t.Fatalf("unexpected warning: %s", e)
				}
				return
			}
			if !strings.Contains(e, "is off the review format") || !strings.Contains(e, c.want) || strings.Contains(e, "\x1b") {
				t.Fatalf("want %q, no control bytes: %q", c.want, e)
			}
		})
	}
}
