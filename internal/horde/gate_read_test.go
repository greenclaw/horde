package horde

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

// toolCall is one call of a fake transcript: a Bash command or a Read path, whether it succeeded, its output (a patch
// of b.txt when empty) and the file claude saved a large output to.
type toolCall struct {
	name, arg  string
	ok         bool
	out, saved string
}

const fakePatch = "diff --git a/b.txt b/b.txt\n+b\n"

// transcript makes the next run of kind leave these calls in its transcript.
func (r *gateRig) transcript(kind string, calls ...toolCall) {
	var b strings.Builder
	for i, c := range calls {
		id := fmt.Sprintf("t%d", i)
		input := map[string]any{"command": c.arg}
		if c.name == "Read" {
			input = map[string]any{"file_path": c.arg}
		}
		b.WriteString(jsonLine(r.t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "id": id, "name": c.name, "input": input}}}}))
		out, result := c.out, map[string]any{}
		if out == "" {
			out = fakePatch
		}
		if c.saved != "" {
			result["persistedOutputPath"] = c.saved
		}
		b.WriteString(jsonLine(r.t, map[string]any{"type": "user", "toolUseResult": result, "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": !c.ok, "content": out}}}}))
	}
	testkit.Write(r.t, filepath.Join(r.fake, "transcript-"+kind), b.String())
}

func TestGateRefusedCallStillRecorded(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	r.answerJSON("reviewer", map[string]any{"result": gateReviewAnswer, "is_error": false, "subtype": "success",
		"permission_denials": []any{map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./..."}}}})
	r.transcript("reviewer", toolCall{"Bash", "go test ./...", false, "", ""}, toolCall{"Bash", "git -C " + r.worktree + " diff " + r.baseSHA[:7] + ".." + r.headSHA, true, "", ""})
	file := filepath.Join(r.taskDir, "review-reviewer.md")
	summary := "review reviewer: Verdict: fix first (1 important, 1 minor) (1 refused: Bash go test ./...) "
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (2 findings)" || !strings.Contains(out, summary+file) {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Read(t, file); got != gateReviewAnswer+"\n\nRefused calls:\n- Bash go test ./...\n" {
		t.Errorf("review-reviewer.md: %q", got)
	}
	for _, kind := range []string{"risk", "reviewer"} {
		if p := r.prompts(kind); !strings.Contains(p, "so run no tests, lints or builds") || !strings.Contains(p, "does not void your") || strings.Contains(p, "refused call voids") {
			t.Errorf("%s prompt: %s", kind, p)
		}
	}

	// a later run reads the recorded copy, its checksum included, and runs no agent
	r.claim(3 * time.Second)
	code, out, last = r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (the executor claimed again without a commit") || !strings.Contains(out, summary) || len(r.runs()) != 1 {
		t.Fatalf("second run: %d %s", code, out)
	}
}

func TestGateRunThatDidNotReadTheChangeFails(t *testing.T) {
	for name, tc := range map[string]struct {
		calls  func(r *gateRig) []toolCall
		record bool
	}{
		"diff --stat only": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff " + r.baseSHA + ".." + r.headSHA + " --stat", true, " b.txt | 1 +\n", ""}, {"Read", filepath.Join(r.taskDir, "brief.md"), true, "", ""}}
		}, false},
		"diff cut by a pipe": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff " + r.baseSHA + ".." + r.headSHA + " | head -1", true, "", ""}}
		}, false},
		"compact summary only": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff --compact-summary " + r.baseSHA + ".." + r.headSHA, true, " b.txt (new) | 1 +\n", ""}}
		}, false},
		"diff that printed nothing": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "cat a.go", false, "", ""}, {"Bash", "git diff " + r.baseSHA + ".." + r.headSHA + " -- no/such/path", true, "(no output)", ""}}
		}, false},
		"saved large diff, file never read": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff " + r.baseSHA + ".." + r.headSHA, true, "<persisted-output>\nPreview (first 2KB):\n" + fakePatch, "/c/tool-results/x.txt"}}
		}, false},
		"saved large diff, file read": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff " + r.baseSHA + ".." + r.headSHA, true, "<persisted-output>\nPreview (first 2KB):\n" + fakePatch, "/c/tool-results/x.txt"},
				{"Read", "/c/tool-results/x.txt", true, "1\tdiff --git a/b.txt b/b.txt\n2\t+b\n", ""}}
		}, true},
		"saved large log, patch after the preview, file read": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git log -p " + r.baseSHA + ".." + r.headSHA, true, "<persisted-output>\nPreview (first 2KB):\ncommit 1\n    a long message\n", "/c/tool-results/y.txt"},
				{"Read", "/c/tool-results/y.txt", true, "1\tcommit 1\n2\t    a long message\n900\tdiff --git a/b.txt b/b.txt\n", ""}}
		}, true},
		"saved large log without a patch, file read": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git log " + r.baseSHA + ".." + r.headSHA, true, "<persisted-output>\nPreview (first 2KB):\ncommit 1\n", "/c/tool-results/z.txt"},
				{"Read", "/c/tool-results/z.txt", true, "1\tcommit 1\n2\t    quotes diff --git a/x b/x\n", ""}}
		}, false},
		"log whose message quotes a patch header": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git log " + r.baseSHA + ".." + r.headSHA, true, "commit 1\n\n    it requires\n    diff --git a/x b/x\n", ""}}
		}, false},
		"read of a changed file": {func(r *gateRig) []toolCall {
			return []toolCall{{"Bash", "git diff --stat", false, "", ""}, {"Read", filepath.Join(r.worktree, "b.txt"), true, "", ""}}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateClean)
			r.setBrief("session", "lead (fresh reviewer)")
			r.answered()
			r.transcript("reviewer", tc.calls(r)...)
			code, out, last := r.gate()
			if tc.record {
				if code != 0 || last != "gate: clean, ready for the lead's ship" {
					t.Fatalf("%d %s", code, out)
				}
				return
			}
			if code != 2 || last != "gate: incomplete (review reviewer)" || !strings.Contains(out, "the run did not read the change") || len(r.reviews()) != 0 {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

func TestGateDeltaReviewReadsPrevToHead(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	if code, out, _ := r.gate(); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	prev := r.headSHA
	next := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	r.answerAs("reviewer", gateClean)
	r.transcript("reviewer", toolCall{"Bash", "git diff " + r.baseSHA + ".." + next, true, "", ""}) // the whole change, not the delta
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "did not read the change: no successful git diff, show or log of "+prev[:7]+".."+next[:7]) {
		t.Fatalf("%d %s", code, out)
	}
	r.transcript("reviewer", toolCall{"Bash", "git log -p " + prev[:7] + "..HEAD", true, "", ""})
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("%d %s", code, out)
	}
}

func TestReadsRange(t *testing.T) {
	from, head, tree := "aaaaaaa1111111", "bbbbbbb2222222", "/w/t"
	trees := []string{tree}
	for cmd, want := range map[string]bool{
		"git diff aaaaaaa..bbbbbbb":                true,
		"git diff aaaaaaa...HEAD -- a.go":          true,
		"git diff aaaaaaa bbbbbbb":                 true,
		"git diff aaaaaaa..bbbbbbb 2>&1":           true,
		`git diff "aaaaaaa..bbbbbbb"`:              true,
		"git diff aaaaaaa..":                       true,
		"git diff aaaaaaa..bbbbbbb 2>/dev/null":    false,
		"git diff aaaaaaa1111111":                  true,
		"git diff -U5 aaaaaaa HEAD -- a.go":        true,
		"git diff aaaaaaa ccccccc":                 false,
		"git diff HEAD":                            false,
		"git diff aaaaaaa bbbbbbb a.go":            false,
		"git -C /w/t diff aaaaaaa..bbbbbbb2222222": true,
		"git -C '/w/t' diff aaaaaaa..HEAD":         true,
		"git show bbbbbbb":                         true,
		"git log -p aaaaaaa..bbbbbbb":              true,
		"git log --patch aaaaaaa..HEAD":            true,
		"git diff aaaaaaa..bbbbbbb | head":         false,
		"git diff aaaaaaa..bbbbbbb; cat /dev/null": false,
		"git -C /other diff aaaaaaa..bbbbbbb":      false,
		"git diff ccccccc..bbbbbbb":                false,
		"git diff aaaaaaa..ccccccc":                false,
		"git diff aaa..bbb":                        false,
		"git diff":                                 false,
		"git blame bbbbbbb a.go":                   false,
	} {
		if got := readsRange(cmd, trees, from, head); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

func TestRefusedSectionParses(t *testing.T) {
	answer, err := withRefused(gateClean, []string{"Bash " + strings.Repeat("x", 200), "Read /a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := parseReview(answer); p.bad != "" {
		t.Errorf("unparsed: %s", p.bad)
	}
	if got := refusedNote(answer); got != " (2 refused: Bash "+strings.Repeat("x", 75)+")" {
		t.Errorf("%q", got)
	}
	if refusedNote(gateClean) != "" {
		t.Error("a note without a section")
	}
	own := gateClean + "\nRefused calls:\n- Bash a\n- Bash b\n- Bash c"
	for refused, want := range map[string]string{"Read /a": " (1 refused: Read /a)", "": ""} { // the answer's own section is not gate's
		var calls []string
		if refused != "" {
			calls = []string{refused}
		}
		if answer, _ := withRefused(own, calls, nil); refusedNote(answer) != want || parseReview(answer).bad != "" {
			t.Errorf("%q: %q", refused, answer)
		}
	}
}

func TestTranscriptFoundByIDAlone(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	p := filepath.Join(config, "projects", "a-hashed-name-123", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, p, "")
	if got, err := transcriptPath(t.TempDir(), "s-1"); err != nil || got != p {
		t.Errorf("%q %v", got, err)
	}
}

func TestGateReadOfChangedNonASCIIFile(t *testing.T) {
	r := newGateRig(t, gateClean)
	r.setBrief("session", "lead (fresh reviewer)")
	r.commitInWorktree("ü.txt", "u\n", "feat: u")
	r.claim(0)
	r.answered()
	r.transcript("reviewer", toolCall{"Read", filepath.Join(r.worktree, "ü.txt"), true, "", ""})
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGateToolRules(t *testing.T) {
	tree := t.TempDir()
	allow, deny := toolRules(tree)
	for _, want := range []string{"Bash(git -C " + tree + " diff:*)", "Bash(git -C " + tree + " ls-files:*)", "Bash(git diff:*)"} {
		if !slices.Contains(allow, want) {
			t.Errorf("allow lacks %q: %q", want, allow)
		}
	}
	if !slices.Contains(deny, "Bash(git -C*--output*)") {
		t.Errorf("deny: %q", deny)
	}
}
