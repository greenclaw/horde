package report

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestBulletChecks(t *testing.T) {
	cases := []struct{ bullet, want string }{
		{"`go vet ./...` and `go test ./...` pass in /x", "command:go vet ./...|command:go test ./..."},
		{"Tests: `go test ./...`", "command:go test ./..."},
		{"`cd x && go test ./...` passes", "command:cd x|command:go test ./..."},
		{"`a`, `b` then `c` pass", "command:a|command:b|command:c"},
		{"`a` or `b` pass", "command:a"},
		{"`FOO=1 go test ./... 2>&1` passes", "command:FOO=1 go test ./... 2>&1"},
		{"Behaviour: a path `x/y.go` is written", "behaviour:a path `x/y.go` is written"},
		{"Behaviour: `hook-said.txt` holds the refusal.", "behaviour:`hook-said.txt` holds the refusal."},
		{"behavior: `go test ./...` passes", "behaviour:`go test ./...` passes"},
		{"Tests: `go test ./...`", "command:go test ./..."},
		{"Run the skill `ultra-dev` on it", "behaviour:Run the skill `ultra-dev` on it"},
		{"Lint: `go list ./... | wc -l` prints 1", "behaviour:`go list ./... | wc -l` prints 1"},
		{"`a; b` passes", "behaviour:`a; b` passes"},
		{"`a || b` passes", "behaviour:`a || b` passes"},
		{"`go list ./... | wc -l` and `go test ./...` pass", "behaviour:`go list ./... | wc -l` and `go test ./...` pass"},
		{"`a && b | c` passes", "behaviour:`a && b | c` passes"},
		{"Smoke: none", ""},
		{"none", ""},
		{"Smoke: `bin/horde init`", "command:bin/horde init"},
		{"the output has `go test` in it", "behaviour:the output has `go test` in it"},
	}
	for _, c := range cases {
		var got []string
		for _, it := range bulletChecks(c.bullet) {
			got = append(got, it.Kind+":"+it.Check)
		}
		if g := strings.Join(got, "|"); g != c.want {
			t.Errorf("%q: got %q, want %q", c.bullet, g, c.want)
		}
	}
}

// A "Smoke:" bullet is the executor's check only when it is not "none" and Live smoke does not name someone else.
func TestSmokeItemOnlyForItsExecutorOwner(t *testing.T) {
	const lead = "Live smoke:         lead after integration"
	cases := []struct {
		owner, bullet string
		item          bool
	}{
		{lead, "Smoke: none (the lead runs it)", false},
		{lead, "Smoke: `bin/horde init`", false},
		{lead, "smoke: upload a file", false},
		{"Live smoke: none", "Smoke: `bin/horde init`", false},
		{"Live smoke:", "Smoke: `bin/horde init`", false},
		{"Live smoke: executor (the Smoke line below)", "Smoke: `bin/horde init`", true},
		{"Live smoke: executor", "Smoke: nonexistent ids return 404", true},
		{"Live smoke: executor", "Smoke: none for the executor (lead runs it)", false},
		{"Live smoke: executor", "SMOKE: none, the lead runs it", false},
		{"Live smoke: executor", "Smoke: none.", false},
		{"", "Smoke: `bin/horde init`", true},
		{"", "Smoke: none (the lead runs it)", false},
		{lead, "Behaviour: smoke is visible", true},
	}
	for _, c := range cases {
		_, taskDir := testkit.TaskFixture(t)
		// Done when comes first: the filter must not depend on the section order.
		brief := "# Task T1: x\n## Done when\n- " + c.bullet + "\n## Stage owners\nImplement: executor\n" + c.owner + "\n"
		testkit.Write(t, filepath.Join(taskDir, "brief.md"), brief)
		b, err := ParseBrief(filepath.Join(taskDir, "brief.md"))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(b.doneWhen) == 1; got != c.item {
			t.Errorf("%q + %q: item %v, want %v (%v)", c.owner, c.bullet, got, c.item, b.doneWhen)
		}
	}
}

func TestResolveTaskMissingPathNamedAsGiven(t *testing.T) {
	_, err := ResolveTask("/nonexistent/x/TASK-9")
	if err == nil || err.Error() != "no task directory /nonexistent/x/TASK-9" {
		t.Fatalf("got %v", err)
	}
	_, err = ResolveTask("NOPE-123")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(".horde", "tasks", "NOPE-123")) {
		t.Fatalf("bare id: got %v", err)
	}
}

func TestPushBranches(t *testing.T) {
	for done, want := range map[string][]string{
		"- `git push -u origin task/X` exits 0":               {"task/X"},
		"- `git push --set-upstream origin 'feature/task/X'`": {"feature/task/X"},
		"- `go test ./...` and `git push -u origin \"a/b\"`":  {"a/b"},
		"- `git push -u origin <your task branch>` exits 0":   nil,
		"- `git push -u origin`":                              nil,
		"- Behaviour: `git push -u origin task/X` is refused": nil,
		"- `git push -u origin \"<your task branch>\"`":       nil,
		"- `git push -u origin \"$BRANCH\"`":                  nil,
		"- `git push -u origin $(git branch --show-current)`": nil,
		"- `(cd x && git push -u origin feature/task/X)`":     {"feature/task/X"},
		"- `git push -u origin HEAD`":                         nil,
		"- `go vet ./...`":                                    nil,
	} {
		p := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(p, []byte("# T\n\n## Done when\n"+done+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		b, err := ParseBrief(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.PushBranches(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: PushBranches() = %q, want %q", done, got, want)
		}
	}
}

func TestIsSkeleton(t *testing.T) {
	cases := []struct {
		name string
		r    map[string]any
		want bool
	}{
		{"empty object", map[string]any{}, true},
		{"empty status and summary", map[string]any{"status": "", "summary": ""}, true},
		{"empty status missing summary", map[string]any{"status": ""}, true},
		{"missing status empty summary", map[string]any{"summary": ""}, true},
		{"filled status", map[string]any{"status": "success", "summary": ""}, false},
		{"filled summary", map[string]any{"status": "", "summary": "done"}, false},
		{"both filled", map[string]any{"status": "success", "summary": "done"}, false},
		{"non-string status number", map[string]any{"status": float64(5)}, false},
		{"non-string status null", map[string]any{"status": nil}, false},
		{"non-string summary number", map[string]any{"status": "", "summary": float64(5)}, false},
		{"non-string summary null", map[string]any{"status": "", "summary": nil}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSkeleton(tc.r); got != tc.want {
				t.Errorf("IsSkeleton(%v) = %v, want %v", tc.r, got, tc.want)
			}
		})
	}
}
