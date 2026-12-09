package gate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"horde/internal/testkit"
)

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
	answer, err := withRefused(testkit.GateClean, []string{"Bash " + strings.Repeat("x", 200), "Read /a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := parseReview(answer); p.bad != "" {
		t.Errorf("unparsed: %s", p.bad)
	}
	if got := refusedNote(answer); got != " (2 refused: Bash "+strings.Repeat("x", 75)+")" {
		t.Errorf("%q", got)
	}
	if refusedNote(testkit.GateClean) != "" {
		t.Error("a note without a section")
	}
	own := testkit.GateClean + "\nRefused calls:\n- Bash a\n- Bash b\n- Bash c"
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
