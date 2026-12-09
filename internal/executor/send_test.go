package executor

import (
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
