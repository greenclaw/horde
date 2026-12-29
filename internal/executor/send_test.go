package executor

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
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

// A round whose every finding is an [owner] one needs no decision; one other finding, labelled or not, and it does.
func TestDecisionNoteOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	owner := "- [owner] shorten section 2\n"
	for text, wantErr := range map[string]bool{
		"# Owner feedback\n\n" + owner:                             false,
		owner + "- [owner] rename heading\n":                       false,
		owner + "\n* [owner] drop third paragraph\n1. [owner] x\n": false,
		"  [owner] bare label\n":                                   false,
		"- [owner] shorten section 2 and\n  move the table up\n":   false,
		"- [owner] shorten section 2 and\n\tmove the table up\n":   false,
		owner + "  - [review] F1 | minor | a.go | x\n":             true,
		owner + "  [review] F1 | minor | a.go | x\n":               true,
		owner + "  - nested unlabelled finding\n":                  true,
		owner + "- [review] F1 | minor | a.go | x\n":               true,
		owner + "- [fix] the lead's own\n":                         true,
		owner + "- [execution] missed spec\n":                      true,
		owner + "- [merge] origin/main moved\n":                    true,
		owner + "- an unlabelled finding\n":                        true,
		owner + "F1 | a.go | not a list item\n":                    true,
		"- unlabelled before\n" + owner:                            true,
		"# no findings at all\n":                                   true,
	} {
		file := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, file, text)
		if err := DecisionNote(dir, file); (err != nil) != wantErr {
			t.Errorf("%q: %v", text, err)
		}
	}
	if err := DecisionNote(dir, filepath.Join(dir, "fix-round-5.md")); err == nil {
		t.Error("a missing round is exempt")
	}
}

// Prior all-[owner] rounds do not count toward the round-3 rule; mixed, duplicate, zero or unreadable rounds do not
// silently exempt later reviewer rounds.
func TestDecisionNoteOwnerDoesNotCountTowardRoundThree(t *testing.T) {
	t.Run("one prior owner round shifts threshold to round 4", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "fix-round-1.md"), "# Owner\n\n- [owner] shorten intro and\n  move the table up\n")
		testkit.Write(t, filepath.Join(dir, "fix-round-2.md"), "- [review] F1 | minor | a.go | x\n")
		r3 := filepath.Join(dir, "fix-round-3.md")
		// Before fix-round-3.md exists (horde gate checks before writing it)
		if err := DecisionNote(dir, r3); err != nil {
			t.Fatalf("round 3 before write: %v", err)
		}
		testkit.Write(t, r3, "- [review] F2 | minor | a.go | y\n")
		if err := DecisionNote(dir, r3); err != nil {
			t.Fatalf("round 3 after write: %v", err)
		}
		r4 := filepath.Join(dir, "fix-round-4.md")
		testkit.Write(t, r4, "- [review] F3 | minor | a.go | z\n")
		if err := DecisionNote(dir, r4); err == nil || !strings.Contains(err.Error(), "decision-round-4.md") {
			t.Fatalf("round 4 without decision: %v", err)
		}
		testkit.Write(t, filepath.Join(dir, "decision-round-4.md"), "mostly [brief]: clarify\n")
		if err := DecisionNote(dir, r4); err != nil {
			t.Fatalf("round 4 with decision: %v", err)
		}
	})

	t.Run("two prior owner rounds shift threshold to round 5", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "fix-round-1.md"), "- [owner] one\n")
		testkit.Write(t, filepath.Join(dir, "fix-round-2.md"), "- [owner] two\n")
		for _, name := range []string{"fix-round-3.md", "fix-round-4.md"} {
			p := filepath.Join(dir, name)
			testkit.Write(t, p, "- [review] F1 | minor | a.go | x\n")
			if err := DecisionNote(dir, p); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		r5 := filepath.Join(dir, "fix-round-5.md")
		testkit.Write(t, r5, "- [review] F1 | minor | a.go | x\n")
		if err := DecisionNote(dir, r5); err == nil || !strings.Contains(err.Error(), "decision-round-5.md") {
			t.Fatalf("round 5: %v", err)
		}
	})

	t.Run("mixed prior round still counts", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "fix-round-1.md"), "- [owner] one\n- [review] F1 | minor | a.go | x\n")
		testkit.Write(t, filepath.Join(dir, "fix-round-2.md"), "- [review] F2 | minor | a.go | y\n")
		r3 := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, r3, "- [review] F3 | minor | a.go | z\n")
		if err := DecisionNote(dir, r3); err == nil || !strings.Contains(err.Error(), "decision-round-3.md") {
			t.Fatalf("round 3 after mixed round 1: %v", err)
		}
	})

	t.Run("duplicate zero-padded prior files", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "fix-round-01.md"), "- [owner] one\n")
		testkit.Write(t, filepath.Join(dir, "fix-round-1.md"), "- [review] F1 | minor | a.go | x\n")
		r3 := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, r3, "- [review] F2 | minor | a.go | y\n")
		if err := DecisionNote(dir, r3); err == nil || !strings.Contains(err.Error(), "decision-round-3.md") {
			t.Fatalf("mixed duplicate round 1 exempted round 3: %v", err)
		}

		dir2 := t.TempDir()
		testkit.Write(t, filepath.Join(dir2, "fix-round-01.md"), "- [owner] one\n")
		testkit.Write(t, filepath.Join(dir2, "fix-round-1.md"), "- [owner] also one\n")
		r4 := filepath.Join(dir2, "fix-round-4.md")
		testkit.Write(t, r4, "- [review] F2 | minor | a.go | y\n")
		if err := DecisionNote(dir2, r4); err == nil || !strings.Contains(err.Error(), "decision-round-4.md") {
			t.Fatalf("duplicate round 1 counted twice: %v", err)
		}
	})

	t.Run("round 0 does not reduce threshold", func(t *testing.T) {
		dir := t.TempDir()
		testkit.Write(t, filepath.Join(dir, "fix-round-0.md"), "- [owner] zero\n")
		r3 := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, r3, "- [review] F1 | minor | a.go | x\n")
		if err := DecisionNote(dir, r3); err == nil || !strings.Contains(err.Error(), "decision-round-3.md") {
			t.Fatalf("round 0 reduced threshold: %v", err)
		}
	})

	t.Run("unreadable prior round reports error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "fix-round-1.md"), 0o755); err != nil {
			t.Fatal(err)
		}
		r3 := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, r3, "- [review] F1 | minor | a.go | x\n")
		if err := DecisionNote(dir, r3); err == nil || !strings.Contains(err.Error(), "cannot read") {
			t.Fatalf("unreadable prior round: %v", err)
		}
	})

	t.Run("unreadable task dir reports error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores permissions")
		}
		dir := t.TempDir()
		r3 := filepath.Join(dir, "fix-round-3.md")
		testkit.Write(t, r3, "- [review] F1 | minor | a.go | x\n")
		if err := os.Chmod(dir, 0o111); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o755)
		if err := DecisionNote(dir, r3); err == nil || !strings.Contains(err.Error(), "cannot read") {
			t.Fatalf("unreadable dir: %v", err)
		}
	})
}

// End-to-end RunSend: an all-[owner] fix-round-3.md sends without decision-round-3.md and does not escalate sonnet;
// one [review] line among them is refused; a prior all-[owner] round does not count toward the round-3 rule.
func TestSendOwnerRounds(t *testing.T) {
	t.Run("all-owner round 3 sends without decision or opus switch", func(t *testing.T) {
		r := newMenuRigFor(t, "claude", "sonnet", "", "")
		r3 := filepath.Join(r.taskDir, "fix-round-3.md")
		testkit.Write(t, r3, "# Owner notes\n\n- [owner] tighten the intro\n- [owner] swap sections 2 and 3\n")
		if code, errOut := r.send(r.taskDir, "fix-round-3.md"); code != 0 || !r.sent() {
			t.Fatalf("exit %d, sent %v: %q", code, r.sent(), errOut)
		}
		if strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command") {
			t.Error("all-[owner] round escalated sonnet to opus")
		}
		if row := r.lastRow(); row.Result != "landed" {
			t.Errorf("row %+v", row)
		}
	})

	t.Run("mixed owner and review round 3 is refused without decision", func(t *testing.T) {
		r := newMenuRig(t, "", "")
		r3 := filepath.Join(r.taskDir, "fix-round-3.md")
		testkit.Write(t, r3, "- [owner] tighten the intro\n- [review] F1 | minor | a.go | x\n")
		code, errOut := r.send(r.taskDir, "fix-round-3.md")
		if code != 1 || !strings.Contains(errOut, "decision-round-3.md") || r.sent() {
			t.Fatalf("exit %d, sent %v: %q", code, r.sent(), errOut)
		}
		if row := r.lastRow(); !strings.HasPrefix(row.Result, "refused: ") {
			t.Errorf("row %+v", row)
		}
	})

	t.Run("prior all-owner round does not count toward round 3", func(t *testing.T) {
		r := newMenuRig(t, "", "")
		testkit.Write(t, filepath.Join(r.taskDir, "fix-round-1.md"), "- [owner] tighten the intro\n")
		testkit.Write(t, filepath.Join(r.taskDir, "fix-round-2.md"), "- [review] F1 | minor | a.go | x\n")
		testkit.Write(t, filepath.Join(r.taskDir, "fix-round-3.md"), "- [review] F2 | minor | a.go | y\n")
		if code, errOut := r.send(r.taskDir, "fix-round-3.md"); code != 0 || !r.sent() {
			t.Fatalf("round 3: exit %d, sent %v: %q", code, r.sent(), errOut)
		}
		testkit.Write(t, filepath.Join(r.taskDir, "fix-round-4.md"), "- [review] F3 | minor | a.go | z\n")
		if code, errOut := r.send(r.taskDir, "fix-round-4.md"); code != 1 || !strings.Contains(errOut, "decision-round-4.md") {
			t.Fatalf("round 4: exit %d: %q", code, errOut)
		}
	})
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
	if !strings.Contains(skill, "- [owner]") {
		t.Fatal("skills/delegate/SKILL.md no longer states the label format `- [owner]`")
	}
	if !escalates("fix-round-2.md", "- [execution] text\n", StatusProfileRow{Tool: "claude", Model: "sonnet"}) {
		t.Error("the label format the skill states does not trigger the escalation")
	}
	if !onlyLabelText("- [owner] text\n  continued\n", ownerLine) {
		t.Error("the [owner] label format the skill states is not accepted by OwnerOnly")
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

func TestAppendSendRowAddsMissingNewlineAndRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sends.jsonl")
	testkit.Write(t, path, `{"kind":"message","result":"landed"}`)

	row := SendRow{Kind: "message", Result: "landed"}
	if err := AppendSendRow(dir, row); err != nil {
		t.Fatalf("AppendSendRow: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(testkit.Read(t, path), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), testkit.Read(t, path))
	}
	for i, line := range lines {
		var got SendRow
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d invalid JSON %q: %v", i+1, line, err)
		}
	}

	// A symlinked sends.jsonl must still be refused.
	symDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.jsonl")
	testkit.Write(t, target, "")
	if err := os.Symlink(target, filepath.Join(symDir, "sends.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := AppendSendRow(symDir, row); err == nil {
		t.Fatalf("AppendSendRow followed symlinked sends.jsonl")
	}
}

func TestSendUnrecordedDeliveryExitsOne(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	r, _, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-1") })
	sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })

	code, said := r.sendLaunch()
	if code != 1 {
		t.Fatalf("expected exit 1 when delivered send could not be recorded, got %d:\n%s", code, said)
	}
	for _, want := range []string{"WAS delivered", "row is missing", "do not send it again"} {
		if !strings.Contains(said, want) {
			t.Errorf("missing %q in output:\n%s", want, said)
		}
	}
}

func TestSendUnrecordedUncertainWarnsDoNotResend(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	shortLaunchProof(t)
	r, _, _, _ := agyLaunchRig(t, func(string, string) string { return "" })
	sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
	if err := os.WriteFile(sendsPath, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sendsPath, 0o600) })

	code, said := r.sendLaunch()
	if code != 1 {
		t.Fatalf("expected exit 1, got %d:\n%s", code, said)
	}
	for _, want := range []string{"MAY have been delivered", "row is missing", "do not send it again"} {
		if !strings.Contains(said, want) {
			t.Errorf("missing %q in output:\n%s", want, said)
		}
	}
}

func TestSendPrintedCommandsQuoteSpacedPath(t *testing.T) {
	split := func(s string) []string {
		out, err := exec.Command("sh", "-c", `printf '%s\0' `+s).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", s, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	dir := filepath.Join(t.TempDir(), "my repo", ".horde", "tasks", "T1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "sends.jsonl"), testkit.JsonLine(t, SendRow{
		File: "launch.txt", Session: "s-1", Result: "uncertain",
	}))
	sess := deck.DeckSession{ID: "s-1", Title: "T1", Profile: "personal"}
	msg := agyUnprovenLaunchRefusal(dir, "launch.txt", sess)
	for _, tc := range []struct{ prefix, suffix string }{
		{"look at the session (horde status ", ")"},
		{"run horde send --anyway ", " launch.txt"},
	} {
		_, rest, ok := strings.Cut(msg, tc.prefix)
		if !ok {
			t.Fatalf("missing %q in %q", tc.prefix, msg)
		}
		arg, _, _ := strings.Cut(rest, tc.suffix)
		if got := split(arg); len(got) != 1 || got[0] != dir {
			t.Errorf("%s%s split to %q, want [%q]", tc.prefix, arg, got, dir)
		}
	}
	err := menuOpen(dir, sess, StatusProfileRow{Substate: "interactive-menu", Tool: "claude", WaitingSince: "now"})
	if err == nil {
		t.Fatal("menuOpen returned nil")
	}
	_, rest, ok := strings.Cut(err.Error(), "read it: horde menu ")
	if !ok {
		t.Fatalf("missing menu hint in %q", err.Error())
	}
	arg, _, _ := strings.Cut(rest, ";")
	if got := split(arg); len(got) != 1 || got[0] != dir {
		t.Errorf("horde menu %s split to %q, want [%q]", arg, got, dir)
	}
}
