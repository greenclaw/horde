package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func hookWrap(cmd string) string { return "(\n" + cmd + "\n)" }

func unwrapRow(tree, cmd string, exit int, ts time.Time) Entry {
	return Entry{TS: ts, OK: exit == 0, Exit: &exit, Cmd: cmd, Tree: tree}
}

// A check run behind the block-cd hook's wrapper is judged as the inner command.
func TestHookWrappedCommandIsJudgedAsInner(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	tree := TreeRoot(mainDir)
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	proofFor := func(cmd string, exit int) proof {
		return proofOf([]Entry{unwrapRow(tree, cmd, exit, now)}, "go test ./...", tree, 0, false, "")
	}
	inner := "cd sub && go test ./..."
	plain, wrapped := proofFor(inner, 0), proofFor(hookWrap(inner), 0)
	if plain.passedAt.IsZero() {
		t.Fatalf("plain form must pass: %+v", plain)
	}
	if wrapped.passedAt != plain.passedAt || wrapped.hidden != plain.hidden {
		t.Errorf("wrapped %+v, plain %+v", wrapped, plain)
	}
	if p := proofFor(hookWrap(inner), 1); !p.passedAt.IsZero() || !p.failed {
		t.Errorf("a wrapped failing run must fail: %+v", p)
	}
	for _, cmd := range []string{"(cd /x && go test ./...)", "(\n)", "(\n\n)"} {
		if p := proofFor(cmd, 0); !p.passedAt.IsZero() {
			t.Errorf("%q must not prove the check: %+v", cmd, p)
		}
	}
	if p := proofFor(hookWrap("cd /x && go test ./..."), 0); !p.passedAt.IsZero() {
		t.Errorf("the inner text goes through the tree rule: %+v", p)
	}
	// Two subshells joined by ||: the outer "(\n" and "\n)" are not one pair, so the row stays hidden (security F1).
	// A mid-line close too (fix round 2), and a stray opener that never closes.
	for _, cmd := range []string{"(\nexit 0\n) || (\ngo test ./...\n)", "(\nexit 0\n  ) || (\ngo test ./...\n)",
		"(\nexit 0) || (\ngo test ./...\n)", "(\ntrue) || (\ngo test ./...\n)", "(\n(true) || (\ngo test ./...\n)",
		// fix round 3: comments, heredocs and ANSI-C quotes are refused outright
		"(\n# (\ntrue\n) || (\n# )\ngo test ./...\n)",
		"(\ncat <<EOF\n(\nEOF\ntrue\n) || (\ncat <<EOF\n)\nEOF\ngo test ./...\n)",
		"(\nexit 0 $'\\'' ) || ( : # ' && go test ./...\n)",
		// fix round 4: quoting and parameter expansion tricks; any ")" inside is refused
		"(\n: \"$(echo '\"')\" ) || ( \\' ; go test ./...\n)",
		"(\nexit 0 ${x/(/}) || (\ngo test ./... ${y/)/}\n)",
		// fix round 4: a balanced $( ), a quoted or escaped ")" and a backtick are refused too
		"(\ncd sub && go test ./... $(echo x)\n)",
		"(\ncd sub && echo ')' && go test ./...\n)",
		"(\ncd sub && echo \\) && go test ./...\n)",
		"(\ncd sub && go test ./... `echo x`\n)"} {
		if got := hookUnwrap(cmd); got != cmd {
			t.Errorf("hookUnwrap(%q) = %q, want it unchanged", cmd, got)
		}
		if p := proofFor(cmd, 0); !p.passedAt.IsZero() {
			t.Errorf("%q must not prove the check: %+v", cmd, p)
		}
	}
	// A quoted directory with a space unwraps and passes as its plain form does.
	if err := os.MkdirAll(filepath.Join(tree, "sub dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"cd sub && go test ./...", "cd 'sub dir' && go test ./..."} {
		if got := hookUnwrap(hookWrap(in)); got != in {
			t.Errorf("hookUnwrap of wrapped %q = %q", in, got)
		}
		if p := proofFor(hookWrap(in), 0); p.passedAt.IsZero() {
			t.Errorf("wrapped %q must pass: %+v", in, p)
		}
	}
	// A one-line subshell an agent wrote is not the hook's form: left as it is, judged by the directory-wrapper rule.
	for _, cmd := range []string{"(cd sub && go test ./...)", "(cd sub && go test ./...\n)", "(\ncd sub && go test ./...)"} {
		if got := hookUnwrap(cmd); got != cmd {
			t.Errorf("hookUnwrap(%q) = %q, want it unchanged", cmd, got)
		}
	}
	if p := proofFor("(cd sub && go test ./...)", 0); p.passedAt.IsZero() {
		t.Errorf("a one-line in-tree subshell keeps passing as on Base: %+v", p)
	}
	// A wrapped near-miss names the inner command as the closest one, as the plain form does.
	near := "cd sub && go test -run X ./..."
	if pw, pp := proofFor(hookWrap(near), 0), proofFor(near, 0); pw.closest != pp.closest || pw.closest == "" || strings.HasPrefix(pw.closest, "(") {
		t.Errorf("closest: wrapped %q, plain %q", pw.closest, pp.closest)
	}
}

func unwrapReport(t *testing.T, taskDir string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"task_id": "T1", "status": "success", "summary": "done",
		"stages": []any{
			map[string]any{"name": "spec_vs_code_check", "status": "done", "evidence": "read"},
			map[string]any{"name": "implement", "status": "done"},
			map[string]any{"name": "checks", "status": "done"},
		},
		"done_when": []any{
			map[string]any{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
			map[string]any{"check": "the thing works", "kind": "behaviour", "result": "pass", "evidence": "saw it"},
			map[string]any{"check": "none", "kind": "behaviour", "result": "pass", "evidence": "no smoke"},
		},
		"changed_files": []any{"x.go"}, "decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "reading_list": []any{}, "lessons": []any{},
	})
	testkit.Write(t, filepath.Join(taskDir, "report.json"), string(b))
}

// The same pair through a plain report check over one ledger row, with freshness dated as for the inner form.
func TestHookWrappedCommandThroughReportCheck(t *testing.T) {
	inner := "cd sub && go test ./..."
	now := time.Now() // one clock for every run: the outputs print the pass time to the second
	check := func(cmd string, stale bool) (int, string) {
		mainDir, taskDir := testkit.CheckFixture(t)
		unwrapReport(t, taskDir)
		sub := filepath.Join(mainDir, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		changed := filepath.Join(mainDir, "x.go")
		testkit.Write(t, changed, "package x\n")
		ts := now
		mtime := ts.Add(-time.Hour)
		if stale {
			mtime = ts.Add(time.Hour)
		}
		if err := os.Chtimes(changed, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		row, _ := json.Marshal(unwrapRow(TreeRoot(mainDir), cmd, 0, ts))
		ledger := filepath.Join(t.TempDir(), "l.jsonl")
		testkit.Write(t, ledger, string(row)+"\n")
		var out strings.Builder
		code := RunReport([]string{"check", taskDir, "--ledger", ledger, "--fresh", mainDir}, nil, &out, &out)
		return code, strings.ReplaceAll(out.String(), mainDir, "<main>")
	}
	for _, stale := range []bool{false, true} {
		pc, po := check(inner, stale)
		wc, wo := check(hookWrap(inner), stale)
		if want := map[bool]int{false: 0, true: 1}[stale]; pc != want {
			t.Fatalf("stale=%v: plain form exit %d, want %d: %s", stale, pc, want, po)
		}
		if stale && !strings.Contains(po, "changed at") {
			t.Errorf("stale plain form: want the freshness refusal: %s", po)
		}
		if wc != pc || wo != po {
			t.Errorf("stale=%v: wrapped %d %q, plain %d %q", stale, wc, wo, pc, po)
		}
	}
	if code, out := check("(cd /x && go test ./...)", false); code != 1 || !strings.Contains(out, "never ran") || !strings.Contains(out, "whose directory is not proven to be this tree") {
		t.Errorf("one-line subshell outside the tree: %d %s", code, out)
	}
}
