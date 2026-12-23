package ship

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// keptRig builds a repo with a real commit so linked worktrees and branches can be created.
type keptRig struct {
	t    *testing.T
	main string
	day  time.Time
}

func newKeptRig(t *testing.T) *keptRig {
	t.Helper()
	main, wt := testkit.Repo(t)
	// Remove the default fixture worktree so each test controls every worktree and branch explicitly.
	testkit.Git(t, main, "worktree", "remove", wt)
	testkit.Git(t, main, "branch", "-q", "-D", "wt")
	return &keptRig{t: t, main: main, day: time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
}

func (r *keptRig) taskDir(id string) string {
	return filepath.Join(r.main, ".horde", "tasks", id)
}

func (r *keptRig) writeTask(id string, files map[string]string) string {
	r.t.Helper()
	dir := r.taskDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		testkit.Write(r.t, p, body)
		if err := os.Chtimes(p, r.day, r.day); err != nil {
			r.t.Fatal(err)
		}
	}
	return dir
}

func (r *keptRig) addWorktree(name, branch string) string {
	r.t.Helper()
	wt := filepath.Join(r.main, ".worktrees", name)
	if branch == "" {
		testkit.Git(r.t, r.main, "worktree", "add", "-q", "--detach", wt)
	} else {
		testkit.Git(r.t, r.main, "worktree", "add", "-q", "-b", branch, wt)
	}
	return wt
}

func (r *keptRig) stopCheckJSON(tree string) string {
	r.t.Helper()
	head := testkit.Git(r.t, r.main, "rev-parse", "HEAD")
	b, err := json.Marshal(map[string]any{"ok": true, "tree": tree, "head": head})
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *keptRig) runTasks(args ...string) (int, string, string) {
	r.t.Helper()
	var out, errb bytes.Buffer
	code := RunTasks(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestTasksShippedCleanupPendingLifecycle(t *testing.T) {
	r := newKeptRig(t)
	wt := r.addWorktree("T-KEPT", "feature/task/T-KEPT")
	td := r.writeTask("T-KEPT", map[string]string{
		"brief.md":        "# Task T-KEPT\nTicket: #18     Lead session: lead-a     Base: main @ abc\n\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":42}`,
		"stop-check.json": r.stopCheckJSON(wt),
	})

	wantPending := "T-KEPT  shipped  2026-12-10  pr:#42, cleanup pending: horde done " + td + "\n"

	// 1. Both worktree and branch exist: listed by default, by --all, by --lead, and from inside the worktree.
	for name, args := range map[string][]string{
		"default":       {r.main},
		"all":           {"--all", r.main},
		"matching lead": {"--lead", "lead-a", r.main},
		"from worktree": {wt},
	} {
		code, out, errOut := r.runTasks(args...)
		if code != 0 || errOut != "" || out != wantPending {
			t.Errorf("%s: code=%d err=%q out=%q want=%q", name, code, errOut, out, wantPending)
		}
	}
	// Non-matching --lead hides it.
	if code, out, errOut := r.runTasks("--lead", "other-lead", r.main); code != 0 || errOut != "" || out != "" {
		t.Errorf("other lead: code=%d err=%q out=%q", code, errOut, out)
	}
	// TaskState itself stays finished=true so launch/adopt still treat the task as ended.
	if state, detail, file, finished := TaskState(td); state != "shipped" || detail != "pr:#42" || file != "ship.json" || !finished {
		t.Errorf("TaskState = (%q, %q, %q, %v), want shipped/pr:#42/ship.json/true", state, detail, file, finished)
	}

	// 2. Remove worktree only, branch still exists: still listed as cleanup pending.
	testkit.Git(t, r.main, "worktree", "remove", wt)
	if code, out, errOut := r.runTasks(r.main); code != 0 || errOut != "" || out != wantPending {
		t.Errorf("branch only: code=%d err=%q out=%q want=%q", code, errOut, out, wantPending)
	}

	// 3. Delete branch too: disappears from default listing, and --all drops the cleanup suffix.
	testkit.Git(t, r.main, "branch", "-q", "-D", "feature/task/T-KEPT")
	if code, out, errOut := r.runTasks(r.main); code != 0 || errOut != "" || out != "" {
		t.Errorf("cleaned default: code=%d err=%q out=%q want empty", code, errOut, out)
	}
	wantDone := "T-KEPT  shipped  2026-12-10  pr:#42\n"
	if code, out, errOut := r.runTasks("--all", r.main); code != 0 || errOut != "" || out != wantDone {
		t.Errorf("cleaned --all: code=%d err=%q out=%q want=%q", code, errOut, out, wantDone)
	}
}

func TestTasksShippedCleanupPendingVariants(t *testing.T) {
	r := newKeptRig(t)

	// Branch-only task/<ID> after worktree removal (stop-check.json records the removed worktree path, so horde done can delete the branch).
	testkit.Git(t, r.main, "branch", "task/A-BRANCH")
	tdBranch := r.writeTask("A-BRANCH", map[string]string{
		"brief.md":        "# Task A-BRANCH\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":7}`,
		"stop-check.json": r.stopCheckJSON(filepath.Join(r.main, ".worktrees", "A-BRANCH-removed")),
	})

	// Worktree on task/<ID> without stop-check.json (horde done finds it via WorktreeByTask).
	wtNoStop := r.addWorktree("nostop", "task/A-NOSTOP")
	tdNoStop := r.writeTask("A-NOSTOP", map[string]string{
		"brief.md":  "# Task A-NOSTOP\nMode: session\n",
		"ship.json": `{"ok":true,"pr":6}`,
	})
	_ = wtNoStop

	// Worktree on a custom branch (detected via stop-check.json tree, not branch name).
	wtCustom := r.addWorktree("custom", "my-custom-branch")
	tdCustom := r.writeTask("B-CUSTOM", map[string]string{
		"brief.md":        "# Task B-CUSTOM\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":8}`,
		"stop-check.json": r.stopCheckJSON(wtCustom),
	})

	// Detached-HEAD worktree with an invalid head in stop-check.json (ErrStopHead still exposes Tree).
	wtDetached := r.addWorktree("detached", "")
	tdDetached := r.writeTask("C-DETACHED", map[string]string{
		"brief.md":        "# Task C-DETACHED\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":9}`,
		"stop-check.json": `{"ok":true,"tree":` + mustJSONString(t, wtDetached) + `,"head":"not-a-sha"}`,
	})

	// Proof-based ship.json (PR == 0, Proof == "main") with worktree still present.
	wtProof := r.addWorktree("proof", "task/D-PROOF")
	tdProof := r.writeTask("D-PROOF", map[string]string{
		"brief.md":        "# Task D-PROOF\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":0,"proof":"main"}`,
		"stop-check.json": r.stopCheckJSON(wtProof),
	})

	// Branch-only task/<ID> without stop-check.json: horde done ends it once the worktree is gone from disk.
	testkit.Git(t, r.main, "branch", "task/E-NOSTOP")
	tdBranchOnly := r.writeTask("E-NOSTOP", map[string]string{
		"brief.md":  "# Task E-NOSTOP\nMode: session\n",
		"ship.json": `{"ok":true,"pr":14}`,
	})

	want := "" +
		"A-BRANCH  shipped  2026-12-10  pr:#7, cleanup pending: horde done " + tdBranch + "\n" +
		"A-NOSTOP  shipped  2026-12-10  pr:#6, cleanup pending: horde done " + tdNoStop + "\n" +
		"B-CUSTOM  shipped  2026-12-10  pr:#8, cleanup pending: horde done " + tdCustom + "\n" +
		"C-DETACHED  shipped  2026-12-10  pr:#9, cleanup pending: horde done " + tdDetached + "\n" +
		"D-PROOF  shipped  2026-12-10  main, cleanup pending: horde done " + tdProof + "\n" +
		"E-NOSTOP  shipped  2026-12-10  pr:#14, cleanup pending: horde done " + tdBranchOnly + "\n"

	code, out, errOut := r.runTasks(r.main)
	if code != 0 || errOut != "" || out != want {
		t.Fatalf("variants:\ncode=%d err=%q\ngot:\n%s\nwant:\n%s", code, errOut, out, want)
	}

	// Removing the custom worktree clears B-CUSTOM even though my-custom-branch still exists.
	testkit.Git(t, r.main, "worktree", "remove", wtCustom)
	code, out, errOut = r.runTasks(r.main)
	if code != 0 || errOut != "" || strings.Contains(out, "B-CUSTOM") {
		t.Errorf("after removing custom worktree: code=%d err=%q out=%q", code, errOut, out)
	}
}

func TestTasksShippedCleanupNotPendingCases(t *testing.T) {
	r := newKeptRig(t)

	// Subagent task with stop-check pointing to main (and even a stray task branch): horde done does nothing for subagents.
	testkit.Git(t, r.main, "branch", "task/A-SUB")
	r.writeTask("A-SUB", map[string]string{
		"brief.md":        "# Task A-SUB\nMode: subagent\n",
		"ship.json":       `{"ok":true,"pr":10}`,
		"stop-check.json": r.stopCheckJSON(r.main),
	})

	// Session task whose stop-check points to main checkout, even with a branch matching the task's name:
	// horde done refuses the main checkout, so it must not be flagged pending.
	testkit.Git(t, r.main, "branch", "task/B-MAIN")
	r.writeTask("B-MAIN", map[string]string{
		"brief.md":        "# Task B-MAIN\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":11}`,
		"stop-check.json": r.stopCheckJSON(r.main),
	})

	// Session task without stop-check.json whose task branch is checked out in main: horde done refuses main.
	testkit.Git(t, r.main, "checkout", "-q", "-b", "task/B-MAIN-BRANCH")
	r.writeTask("B-MAIN-BRANCH", map[string]string{
		"brief.md":  "# Task B-MAIN-BRANCH\nMode: session\n",
		"ship.json": `{"ok":true,"pr":13}`,
	})

	// Closed task with a branch still present (horde close intentionally keeps branches).
	testkit.Git(t, r.main, "branch", "feature/task/C-CLOSED")
	r.writeTask("C-CLOSED", map[string]string{
		"brief.md":    "# Task C-CLOSED\nMode: session\n",
		"closed.json": `{"reason":"superseded"}`,
	})

	// A stop check that names no tree: horde done refuses it, so its branch is not listed.
	testkit.Git(t, r.main, "branch", "task/D-NOTREE")
	r.writeTask("D-NOTREE", map[string]string{
		"brief.md":        "# Task D-NOTREE\nMode: session\n",
		"ship.json":       `{"ok":true,"pr":14}`,
		"stop-check.json": `{"ok":true}`,
	})

	// Prefix collision: task T-1 is cleaned up while branches task/T-10 and task/T-1/extra exist.
	testkit.Git(t, r.main, "branch", "task/T-10")
	testkit.Git(t, r.main, "branch", "task/T-1/extra")
	r.writeTask("T-1", map[string]string{
		"brief.md":  "# Task T-1\nMode: session\n",
		"ship.json": `{"ok":true,"pr":12}`,
	})

	if code, out, errOut := r.runTasks(r.main); code != 0 || errOut != "" || out != "" {
		t.Errorf("default should be empty: code=%d err=%q out=%q", code, errOut, out)
	}
	wantAll := "" +
		"A-SUB  shipped  2026-12-10  pr:#10\n" +
		"B-MAIN  shipped  2026-12-10  pr:#11\n" +
		"B-MAIN-BRANCH  shipped  2026-12-10  pr:#13\n" +
		"C-CLOSED  closed  2026-12-10  superseded\n" +
		"D-NOTREE  shipped  2026-12-10  pr:#14\n" +
		"T-1  shipped  2026-12-10  pr:#12\n"
	if code, out, errOut := r.runTasks("--all", r.main); code != 0 || errOut != "" || out != wantAll {
		t.Errorf("--all:\ncode=%d err=%q\ngot:\n%s\nwant:\n%s", code, errOut, out, wantAll)
	}
}

func TestTasksShippedCleanupErrorsAreNotSilent(t *testing.T) {
	t.Run("unreadable brief.md warns on stderr and does not assume session mode", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores chmod 000")
		}
		r := newKeptRig(t)
		testkit.Git(t, r.main, "branch", "task/A-UNREAD")
		td := r.writeTask("A-UNREAD", map[string]string{
			"brief.md":  "# Task A-UNREAD\nMode: subagent\n",
			"ship.json": `{"ok":true,"pr":16}`,
		})
		briefPath := filepath.Join(td, "brief.md")
		if err := os.Chmod(briefPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(briefPath, 0o644) })
		code, out, errOut := r.runTasks(r.main)
		if code != 0 {
			t.Fatalf("code=%d err=%q", code, errOut)
		}
		if !strings.Contains(errOut, "A-UNREAD") || !strings.Contains(errOut, "brief.md") {
			t.Errorf("expected warning for unreadable brief.md, got stderr=%q", errOut)
		}
		if out != "" {
			t.Errorf("unreadable brief.md should not assume Mode: session, got out=%q", out)
		}
	})

	t.Run("corrupt stop-check warns on stderr", func(t *testing.T) {
		r := newKeptRig(t)
		r.writeTask("A-CORRUPT", map[string]string{
			"brief.md":        "# Task A-CORRUPT\nMode: session\n",
			"ship.json":       `{"ok":true,"pr":15}`,
			"stop-check.json": `{not json`,
		})
		r.writeTask("B-OPEN", map[string]string{
			"brief.md": "# Task B-OPEN\nMode: session\n",
		})
		code, out, errOut := r.runTasks(r.main)
		if code != 0 {
			t.Fatalf("code=%d err=%q", code, errOut)
		}
		if !strings.Contains(errOut, "A-CORRUPT") || !strings.Contains(errOut, "stop-check.json") {
			t.Errorf("expected warning for corrupt stop-check.json, got stderr=%q", errOut)
		}
		if !strings.Contains(out, "B-OPEN  open") {
			t.Errorf("expected other tasks to still be listed, got out=%q", out)
		}
	})

	for _, failSubcmd := range []string{"worktree", "for-each-ref"} {
		t.Run("git "+failSubcmd+" failure exits 1 with no partial stdout", func(t *testing.T) {
			r := newKeptRig(t)
			r.writeTask("A-OPEN", map[string]string{
				"brief.md": "# Task A-OPEN\nMode: session\n",
			})
			r.writeTask("B-SHIP", map[string]string{
				"brief.md":  "# Task B-SHIP\nMode: session\n",
				"ship.json": `{"ok":true,"pr":20}`,
			})

			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			fakeBin := t.TempDir()
			script := "#!/bin/sh\n" +
				"for a in \"$@\"; do\n" +
				"  if [ \"$a\" = \"" + failSubcmd + "\" ]; then\n" +
				"    echo 'simulated git failure' >&2\n" +
				"    exit 1\n" +
				"  fi\n" +
				"done\n" +
				"exec " + realGit + " \"$@\"\n"
			fakeGit := filepath.Join(fakeBin, "git")
			testkit.Write(t, fakeGit, script)
			if err := os.Chmod(fakeGit, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

			code, out, errOut := r.runTasks(r.main)
			if code != 1 {
				t.Fatalf("code=%d want 1; out=%q err=%q", code, out, errOut)
			}
			if out != "" {
				t.Errorf("expected empty stdout on git failure, got %q", out)
			}
			if !strings.Contains(errOut, "simulated git failure") {
				t.Errorf("expected git error on stderr, got %q", errOut)
			}
		})
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnded(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	later := base.Add(time.Minute)
	earlier := base.Add(-time.Minute)
	setTime := func(t *testing.T, path string, ts time.Time) {
		t.Helper()
		if err := os.Chtimes(path, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name       string
		files      map[string]string
		times      map[string]time.Time
		unreadable string
		want       bool
	}{
		{
			name:  "closed",
			files: map[string]string{"closed.json": `{"reason":"superseded"}`, "ship.json": `{"ok":false}`, "sends.jsonl": "{}\n"},
			times: map[string]time.Time{"ship.json": base, "sends.jsonl": later},
			want:  true,
		},
		{
			name:  "no file",
			files: map[string]string{"brief.md": "# T\n"},
			want:  false,
		},
		{
			name:  "ok",
			files: map[string]string{"ship.json": `{"ok":true,"pr":1}`},
			want:  true,
		},
		{
			name:  "ok with later stop check",
			files: map[string]string{"ship.json": `{"ok":true,"pr":1}`, "stop-check.json": `{"ok":true}`},
			times: map[string]time.Time{"ship.json": base, "stop-check.json": later},
			want:  true,
		},
		{
			name:  "failed untouched",
			files: map[string]string{"ship.json": `{"ok":false,"last_line":"fail"}`, "stop-check.json": `{"ok":true}`},
			times: map[string]time.Time{"ship.json": base, "stop-check.json": earlier},
			want:  true,
		},
		{
			name:  "failed same mtime",
			files: map[string]string{"ship.json": `{"ok":false}`, "sends.jsonl": "{}\n"},
			times: map[string]time.Time{"ship.json": base, "sends.jsonl": base},
			want:  true,
		},
		{
			name:  "failed with later send",
			files: map[string]string{"ship.json": `{"ok":false}`, "sends.jsonl": "{}\n"},
			times: map[string]time.Time{"ship.json": base, "sends.jsonl": later},
			want:  false,
		},
		{
			name:  "failed with later claim",
			files: map[string]string{"ship.json": `{"ok":false}`, "stop-check.json": `{"ok":true}`},
			times: map[string]time.Time{"ship.json": base, "stop-check.json": later},
			want:  false,
		},
		{
			name:  "invalid json",
			files: map[string]string{"ship.json": `{not json`, "sends.jsonl": "{}\n"},
			times: map[string]time.Time{"ship.json": base, "sends.jsonl": later},
			want:  true,
		},
		{
			name:       "unreadable",
			files:      map[string]string{"ship.json": `{"ok":false}`, "sends.jsonl": "{}\n"},
			times:      map[string]time.Time{"ship.json": base, "sends.jsonl": later},
			unreadable: "ship.json",
			want:       true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unreadable != "" && os.Geteuid() == 0 {
				t.Skip("root ignores chmod 000")
			}
			dir := t.TempDir()
			for name, body := range tc.files {
				testkit.Write(t, filepath.Join(dir, name), body)
			}
			for name, ts := range tc.times {
				setTime(t, filepath.Join(dir, name), ts)
			}
			if tc.unreadable != "" {
				p := filepath.Join(dir, tc.unreadable)
				if err := os.Chmod(p, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
			}
			if got := Ended(dir); got != tc.want {
				t.Fatalf("Ended() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTasksReportStates(t *testing.T) {
	r := newKeptRig(t)
	reportDay := r.day.Add(24 * time.Hour)
	dateStr := reportDay.Format("2006-01-02")

	// Fresh skeleton created by horde report new.
	tdSkel := r.writeTask("A-SKEL", map[string]string{
		"brief.md": "# Task A-SKEL\nMode: session\n\n## Stage owners\nImplement: executor\n\n## Done when\n- `true`\n",
	})
	var repOut, repErr bytes.Buffer
	if code := report.RunReport([]string{"new", tdSkel}, nil, &repOut, &repErr); code != 0 {
		t.Fatalf("report new failed: code=%d err=%q", code, repErr.String())
	}
	skelPath := filepath.Join(tdSkel, "report.json")
	if err := os.Chtimes(skelPath, reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	// Blocked report.
	tdBlocked := r.writeTask("B-BLOCKED", map[string]string{
		"brief.md":    "# Task B-BLOCKED\nMode: session\n",
		"report.json": `{"status":"blocked","summary":"waiting on input"}`,
	})
	if err := os.Chtimes(filepath.Join(tdBlocked, "report.json"), reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	// Failed report.
	tdFailed := r.writeTask("C-FAILED", map[string]string{
		"brief.md":    "# Task C-FAILED\nMode: session\n",
		"report.json": `{"status":"failed","summary":"tests broke"}`,
	})
	if err := os.Chtimes(filepath.Join(tdFailed, "report.json"), reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	// Unreadable (invalid JSON) report.
	tdBad := r.writeTask("D-BAD", map[string]string{
		"brief.md":    "# Task D-BAD\nMode: session\n",
		"report.json": `{not json`,
	})
	if err := os.Chtimes(filepath.Join(tdBad, "report.json"), reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	// Non-string status is a schema error, not a skeleton.
	tdNonStr := r.writeTask("E-NONSTR", map[string]string{
		"brief.md":    "# Task E-NONSTR\nMode: session\n",
		"report.json": `{"status":5}`,
	})
	if err := os.Chtimes(filepath.Join(tdNonStr, "report.json"), reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	if state, detail, file, finished := TaskState(tdSkel); state != "open" || detail != "report.json not filled in yet" || file != "report.json" || finished {
		t.Errorf("skeleton TaskState = (%q, %q, %q, %v), want open / report.json not filled in yet / report.json / false", state, detail, file, finished)
	}

	wantBefore := "" +
		"A-SKEL  open  " + dateStr + "  report.json not filled in yet\n" +
		"B-BLOCKED  blocked  " + dateStr + "  waiting on input\n" +
		"C-FAILED  failed  " + dateStr + "  tests broke\n" +
		"D-BAD  reported  " + dateStr + "  report.json unreadable\n" +
		"E-NONSTR  reported  " + dateStr + "  \n"
	code, out, errOut := r.runTasks(r.main)
	if code != 0 || errOut != "" || out != wantBefore {
		t.Errorf("before fill:\ncode=%d err=%q\ngot:\n%s\nwant:\n%s", code, errOut, out, wantBefore)
	}

	// Fill in the exact same skeleton report.json -> becomes reported.
	var doc map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, skelPath)), &doc); err != nil {
		t.Fatal(err)
	}
	doc["status"] = "success"
	doc["summary"] = "done"
	filled, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, skelPath, string(filled)+"\n")
	if err := os.Chtimes(skelPath, reportDay, reportDay); err != nil {
		t.Fatal(err)
	}

	if state, detail, file, finished := TaskState(tdSkel); state != "reported" || detail != "" || file != "report.json" || finished {
		t.Errorf("filled TaskState = (%q, %q, %q, %v), want reported / '' / report.json / false", state, detail, file, finished)
	}
	wantAfter := "" +
		"A-SKEL  reported  " + dateStr + "  \n" +
		"B-BLOCKED  blocked  " + dateStr + "  waiting on input\n" +
		"C-FAILED  failed  " + dateStr + "  tests broke\n" +
		"D-BAD  reported  " + dateStr + "  report.json unreadable\n" +
		"E-NONSTR  reported  " + dateStr + "  \n"
	code, out, errOut = r.runTasks(r.main)
	if code != 0 || errOut != "" || out != wantAfter {
		t.Errorf("after fill:\ncode=%d err=%q\ngot:\n%s\nwant:\n%s", code, errOut, out, wantAfter)
	}
}

// A session's directory is compared with its links resolved also when its parent directory is gone.
func TestTaskSessionWithAGoneParentBehindALink(t *testing.T) {
	dir := t.TempDir()
	main, link := filepath.Join(dir, "main"), filepath.Join(dir, "link")
	if err := errors.Join(os.Mkdir(main, 0o755), os.Symlink(main, link)); err != nil {
		t.Fatal(err)
	}
	if !TaskSession(main, "", "T1", "T1", filepath.Join(link, ".worktrees", "t1")) {
		t.Error("the task's session is not found")
	}
}
