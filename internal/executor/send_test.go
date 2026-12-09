package executor

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

func TestDecisionNote(t *testing.T) {
	dir := t.TempDir()
	for file, wantErr := range map[string]bool{"fix-round-1.md": false, "fix-round-2.md": false, "notes.md": false, "fix-round-3.md": true, "fix-round-03.md": true, "/x/fix-round-12.md": true} {
		if err := DecisionNote(dir, file); (err != nil) != wantErr {
			t.Errorf("%s: %v", file, err)
		}
	}
	if err := DecisionNote(dir, "fix-round-3.md"); err == nil || !strings.Contains(err.Error(), "decision-round-3.md") {
		t.Errorf("%v", err)
	}
	testkit.Write(t, filepath.Join(dir, "decision-round-3.md"), " \n")
	if DecisionNote(dir, "fix-round-3.md") == nil {
		t.Error("empty note accepted")
	}
	testkit.Write(t, filepath.Join(dir, "decision-round-3.md"), "mostly [brief]: rewrite\n")
	if err := DecisionNote(dir, "fix-round-03.md"); err != nil {
		t.Error(err)
	}
}

// A round whose every finding is a [merge] one needs no decision; one other finding, labelled or not, and it does.
func TestDecisionNoteMergeOnly(t *testing.T) {
	dir := t.TempDir()
	merge := "- [merge] origin/main moved and conflicts with your head abc in: a.go. Merge origin/main, claim again.\n"
	for text, wantErr := range map[string]bool{
		"# Merge round\n\n" + merge:                  false,
		merge + "- [review] F1 | minor | a.go | x\n": true,
		merge + "- [fix] the lead's own\n":           true,
		merge + "- an unlabelled finding\n":          true,
		merge + "F1 | a.go | not a list item\n":      true,
		"# no findings at all\n":                     true,
	} {
		file := filepath.Join(dir, "fix-round-4.md")
		testkit.Write(t, file, text)
		if err := DecisionNote(dir, file); (err != nil) != wantErr {
			t.Errorf("%q: %v", text, err)
		}
	}
	if err := DecisionNote(dir, filepath.Join(dir, "fix-round-5.md")); err == nil { // no file: the rule as before
		t.Error("a missing round is exempt")
	}
}

func TestDecisionNoteEdges(t *testing.T) {
	dir := t.TempDir()
	if DecisionNote(dir, "fix-round-99999999999999999999.md") == nil {
		t.Error("overflow fails open")
	}
	if err := os.Mkdir(filepath.Join(dir, "decision-round-3.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := DecisionNote(dir, "fix-round-3.md"); err == nil || !strings.Contains(err.Error(), "cannot read") {
		t.Errorf("%v", err)
	}
}

func TestEscalationTrigger(t *testing.T) {
	sonnet := StatusProfileRow{Tool: "claude", Model: "claude-sonnet-5-5"}
	for text, want := range map[string]bool{
		"- [execution] x":       true,
		"* [execution] x":       true,
		"3. [execution] x":      true,
		"  [execution] x":       true,
		"[execution] x":         true,
		"-[execution] x":        false,
		"- [fix] [execution] x": false,
		"see [execution] x":     false,
		"- [review] F1 | x":     true, // a round horde gate wrote
		"- [fix] [review] x":    false,
	} {
		if got := escalates("fix-round-2.md", "a\n"+text+"\nb", sonnet); got != want {
			t.Errorf("%q: got %v", text, got)
		}
	}
	for file, want := range map[string]bool{"fix-round-2.md": true, "fix-round-10.md": true, "fix-round-1.md": false, "fix-round-x.md": false, "my-fix-round-2.md": false, "fix-round-2.md.bak": false} {
		if got := escalates(file, "- [execution] x", sonnet); got != want {
			t.Errorf("%s: got %v", file, got)
		}
	}
}

// The delegate skill tells the lead to label findings "- [execution] text"; the trigger must read exactly that.
func TestSkillLabelMatchesTrigger(t *testing.T) {
	skill := testkit.Read(t, "../../skills/delegate/SKILL.md")
	if !strings.Contains(skill, "- [execution]") {
		t.Fatal("skills/delegate/SKILL.md no longer states the label format `- [execution]`")
	}
	if !escalates("fix-round-2.md", "- [execution] text\n", StatusProfileRow{Tool: "claude", Model: "sonnet"}) {
		t.Error("the label format the skill states does not trigger the escalation")
	}
}

// sends.jsonl is read back by later runs: field order and omitempty are pinned.
func TestSendRowBytes(t *testing.T) {
	dir := t.TempDir()
	for _, row := range []SendRow{
		{At: "a", Kind: "model", Head: "h", Result: "switched", Model: "opus", Reason: "r"},
		{At: "a", Kind: "message", File: "f", Head: "h", StatusAt: "s", Result: "landed", SendID: "i"},
	} {
		if err := AppendSendRow(dir, row); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	want := `{"at":"a","kind":"model","file":"","head":"h","status_at":"","result":"switched","send_id":"","model":"opus","reason":"r"}
{"at":"a","kind":"message","file":"f","head":"h","status_at":"s","result":"landed","send_id":"i"}
`
	if err != nil || string(got) != want {
		t.Fatalf("%v:\n%s", err, got)
	}
}

// sentFile runs RunSend (it refuses: no executor session) and returns the file the sends.jsonl row names.
func sentFile(t *testing.T, dir, name string) string {
	t.Helper()
	var out, errb bytes.Buffer
	RunSend([]string{dir, name}, &out, &errb)
	b, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if err != nil {
		t.Fatalf("no sends.jsonl: %v (stderr %s)", err, errb.String())
	}
	var row SendRow
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &row); err != nil {
		t.Fatal(err)
	}
	return row.File
}

func TestSendBareNameFromTaskDir(t *testing.T) {
	real := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }
	task, other := t.TempDir(), t.TempDir()
	t.Chdir(other)
	os.WriteFile(filepath.Join(task, "fix-round-1.md"), []byte("- [review] x\n"), 0o644)
	// the task dir wins over a same-named file in the cwd
	os.WriteFile(filepath.Join(other, "fix-round-1.md"), []byte("cwd\n"), 0o644)
	if got := sentFile(t, task, "fix-round-1.md"); real(got) != real(filepath.Join(task, "fix-round-1.md")) {
		t.Errorf("bare name sent %s, want the task-dir file", got)
	}
}

func TestSendBareNameFallsBackToCwd(t *testing.T) {
	task, other := t.TempDir(), t.TempDir()
	t.Chdir(other)
	os.WriteFile(filepath.Join(other, "note.md"), []byte("hi\n"), 0o644)
	real := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }
	if got := sentFile(t, task, "note.md"); real(got) != real(filepath.Join(other, "note.md")) {
		t.Errorf("sent %s, want the cwd file", got)
	}
}

func TestSendPathWithDirUnchanged(t *testing.T) {
	task, other := t.TempDir(), t.TempDir()
	t.Chdir(other)
	os.WriteFile(filepath.Join(task, "fix-round-1.md"), []byte("task\n"), 0o644)
	os.MkdirAll(filepath.Join(other, "sub"), 0o755)
	os.WriteFile(filepath.Join(other, "sub", "fix-round-1.md"), []byte("sub\n"), 0o644)
	real := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }
	if got := sentFile(t, task, "sub/fix-round-1.md"); real(got) != real(filepath.Join(other, "sub", "fix-round-1.md")) {
		t.Errorf("sent %s, want sub/fix-round-1.md from the cwd", got)
	}
}

func TestSendBareNameLookupErrorDoesNotFallBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	task, other := t.TempDir(), t.TempDir()
	t.Chdir(other)
	os.WriteFile(filepath.Join(task, "fix-round-2.md"), []byte("task\n"), 0o644)
	os.WriteFile(filepath.Join(other, "fix-round-2.md"), []byte("stale\n"), 0o644)
	os.Chmod(task, 0)
	defer os.Chmod(task, 0o755)
	var out, errb bytes.Buffer
	if RunSend([]string{task, "fix-round-2.md"}, &out, &errb) == 0 || !strings.Contains(errb.String(), "permission denied") {
		t.Errorf("want a refusal naming the task-dir file, got stderr %q", errb.String())
	}
}
