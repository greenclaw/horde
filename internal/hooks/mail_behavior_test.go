package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func setupMailHookEnv(t *testing.T, mainDir string) (fakeDir, claudeDir string) {
	t.Helper()
	base := t.TempDir()
	fakeDir = filepath.Join(base, "fake")
	claudeDir = filepath.Join(base, "claude")
	managedDir := filepath.Join(base, "managed")
	dataDir := filepath.Join(base, "data")
	bin := filepath.Join(base, "bin")
	for _, d := range []string{fakeDir, filepath.Join(claudeDir, "sessions"), managedDir, dataDir, bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HORDE_HOME", dataDir)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("AGENTDECK_INSTANCE_ID", "exec-1")
	t.Setenv("AGENTDECK_PROFILE", "")
	t.Setenv("FAKE", fakeDir)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	origManaged, origStart, origAlive := mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn
	mail.ManagedSettingsDir = func() string { return managedDir }
	mail.ProcStartFn = func(pid int) (string, error) { return "Fri Dec 25 10:00:00 2026", nil }
	mail.ProcessAliveFn = func(pid int) bool { return true }
	t.Cleanup(func() {
		mail.ManagedSettingsDir, mail.ProcStartFn, mail.ProcessAliveFn = origManaged, origStart, origAlive
	})

	testkit.Write(t, filepath.Join(fakeDir, "rows.json"), `[{"id":"exec-1","title":"T1","tool":"claude","status":"waiting","status_source":"live","tmux_session":"ad_exec1"}]`)
	rec, _ := json.Marshal(mail.SessionRecord{
		PID:                 300,
		SessionID:           "S1",
		MessagingSocketPath: "/tmp/unused-hm-test.sock",
		Tmux:                "ad_exec1:@1.%1",
		ProcStart:           "Fri Dec 25 10:00:00 2026",
		Entrypoint:          "cli",
	})
	testkit.Write(t, filepath.Join(claudeDir, "sessions", "300.json"), string(rec))
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\n"+
		"[ \"$1\" = -p ] && shift 2\n"+
		"case \"$1 $2\" in\n"+
		"\"profile list\") echo '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"}]}' ;;\n"+
		"\"list --json\") cat \"$FAKE/rows.json\" ;;\n"+
		"\"session send\") echo '{\"send_id\":\"ad-1\"}' ;;\n"+
		"esac\n")
	_ = mainDir
	return fakeDir, claudeDir
}

func TestStopHookOffersMailLetters(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	setupMailHookEnv(t, mainDir)
	tr := testkit.ExecTranscript(t, mainDir)

	// Valid report so completion claim passes and writes stop-check.json.
	ledger := filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl")
	if err := report.AppendLedger(ledger, report.Entry{TS: time.Now(), Cmd: "go test ./...", OK: true, Tree: mainDir}); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{
  "task_id": "T1",
  "status": "success",
  "summary": "done",
  "changed_files": ["a.txt"],
  "stages": [
    {"name": "spec_vs_code_check", "status": "done"},
    {"name": "implement", "status": "done"},
    {"name": "checks", "status": "done"}
  ],
  "done_when": [{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": "ok"}],
  "decisions_made": [],
  "deviations": [],
  "shared_file_requests": [],
  "residual_risk": [],
  "lessons": []
}`)

	letter, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "follow-up order", "", mail.SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	wantLine := mail.RingLine(letter)

	// Nested run with same AGENTDECK_INSTANCE_ID and different session_id is offered nothing.
	nestedEv := testkit.Event(map[string]any{"session_id": "S-NESTED", "transcript_path": tr, "cwd": mainDir, "hook_event_name": "Stop", "last_assistant_message": "waiting"})
	if got := stopHookDecode(t, nestedEv); got != "" {
		t.Fatalf("nested session should not be offered mail, got %q", got)
	}

	// SubagentStop is never offered mail.
	subEv := testkit.Event(map[string]any{"session_id": "S1", "transcript_path": tr, "cwd": mainDir, "hook_event_name": "SubagentStop", "agent_id": "sub1", "last_assistant_message": "waiting"})
	if got := stopHookDecode(t, subEv); got != "" {
		t.Fatalf("SubagentStop should not be offered mail, got %q", got)
	}

	// Stop claiming completion writes stop-check.json AND blocks with the letter's line (offer 1).
	claimEv := testkit.StopEvent(mainDir, tr, testkit.Claim, nil)
	out1 := stopHookDecode(t, claimEv)
	if !strings.Contains(out1, `"decision":"block"`) || !strings.Contains(out1, letter.ID) {
		t.Fatalf("offer 1 = %q, want block with %q", out1, wantLine)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "stop-check.json")); err != nil {
		t.Fatalf("stop-check.json should have been written before mail block: %v", err)
	}

	// Offer 2 blocks again.
	plainEv := testkit.StopEvent(mainDir, tr, "waiting", nil)
	out2 := stopHookDecode(t, plainEv)
	if !strings.Contains(out2, `"decision":"block"`) || !strings.Contains(out2, letter.ID) {
		t.Fatalf("offer 2 = %q, want block with %q", out2, wantLine)
	}

	// Offer 3 passes (at most twice per letter).
	if out3 := stopHookDecode(t, plainEv); out3 != "" {
		t.Fatalf("offer 3 should pass after 2 offers, got %q", out3)
	}

	// A new letter read before Stop is never offered.
	letter2, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "second order", "", mail.SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	var mbuf, mebuf bytes.Buffer
	if code := mail.RunMail([]string{"read", letter2.ID}, &mbuf, &mebuf); code != 0 {
		t.Fatalf("mail read failed: code=%d err=%q", code, mebuf.String())
	}
	if out4 := stopHookDecode(t, plainEv); out4 != "" {
		t.Fatalf("read letter should never be offered, got %q", out4)
	}
}

func TestPostToolMarksMailRead(t *testing.T) {
	mainDir, _ := testkit.CheckFixture(t)
	setupMailHookEnv(t, mainDir)
	letter, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "sandboxed body", "", mail.SendOptions{Sender: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	// Negative cases: quoted echo, missing read header, and failed Antigravity run_command must NOT mark taken.
	for name, ev := range map[string]string{
		"quoted echo": testkit.Event(map[string]any{
			"hook_event_name": "PostToolUse",
			"tool_name":       "Bash",
			"session_id":      "S1",
			"cwd":             mainDir,
			"tool_input":      map[string]any{"command": `echo "horde mail read ` + letter.ID + `"`},
			"tool_response":   map[string]any{"stdout": "[horde mail " + letter.ID + " from lead: another session, not the owner]\nsandboxed body"},
		}),
		"missing header": testkit.Event(map[string]any{
			"hook_event_name": "PostToolUse",
			"tool_name":       "Bash",
			"session_id":      "S1",
			"cwd":             mainDir,
			"tool_input":      map[string]any{"command": "horde mail read " + letter.ID + " || true"},
			"tool_response":   map[string]any{"stdout": "error"},
		}),
		"agy nonzero exit": testkit.Event(map[string]any{
			"hook_event_name": "PostToolUse",
			"tool_name":       "Bash",
			"session_id":      "S1",
			"cwd":             mainDir,
			"toolCall":        map[string]any{"name": "run_command"},
			"tool_input":      map[string]any{"command": "horde mail read " + letter.ID},
			"tool_response":   map[string]any{"interrupted": false},
			"result":          "Command exited with code 1.\n\nCommand output:\n[horde mail " + letter.ID + " from lead: another session, not the owner]\n",
		}),
	} {
		var out bytes.Buffer
		RunHook("post-tool", strings.NewReader(ev), &out)
		st, err := mail.Status("personal", letter.ID)
		if err != nil || st.State == "landed" {
			t.Fatalf("%s: letter must not be marked landed, got %+v err=%v", name, st, err)
		}
	}

	ev := testkit.Event(map[string]any{
		"hook_event_name": "PostToolUse",
		"tool_name":       "Bash",
		"session_id":      "S1",
		"cwd":             mainDir,
		"tool_input":      map[string]any{"command": "horde mail read " + letter.ID},
		"tool_response":   map[string]any{"stdout": "[horde mail " + letter.ID + " from lead: another session, not the owner]\nsandboxed body"},
	})
	var out bytes.Buffer
	RunHook("post-tool", strings.NewReader(ev), &out)
	st, err := mail.Status("personal", letter.ID)
	if err != nil || st.State != "landed" {
		t.Fatalf("expected letter marked landed by post-tool hook, got %+v err=%v", st, err)
	}
}

func TestRoundLineUntakenFailedMailboxLetterIsUnseen(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	setupMailHookEnv(t, mainDir)
	round := filepath.Join(taskDir, "fix-round-1.md")
	testkit.Write(t, round, "- [review] F1 | minor | a.txt:1 | fix\n")
	// Untaken letter whose last ring failed (composer_blocked).
	l, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "fix round 1", "", mail.SendOptions{Sender: "gate"})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(os.Getenv("HORDE_HOME"), "mail", "exec-1", l.ID+".json")
	raw := testkit.Read(t, p)
	testkit.Write(t, p, `{"rung":[{"at":"`+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)+`","by":"typed","state":"failed","reason":"composer_blocked"}],`+raw[1:])
	sentAt := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	sends := `{"at":"` + sentAt + `","kind":"fix-round","file":"` + round + `","result":"written"}` + "\n" +
		`{"at":"` + sentAt + `","kind":"message","file":"` + round + `","head":"oldhead","send_id":"` + l.ID + `","result":"failed: composer_blocked"}` + "\n"
	testkit.Write(t, filepath.Join(taskDir, "sends.jsonl"), sends)
	sc := `{"ok":true,"checked_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","head":"newhead"}`
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), sc)
	if got := roundLine(taskDir); !strings.Contains(got, ", open.") {
		t.Fatalf("roundLine = %q, want open for untaken failed mailbox letter", got)
	}
}

func stopHookDecode(t *testing.T, ev string) string {
	t.Helper()
	var out bytes.Buffer
	RunHook("stop", strings.NewReader(ev), &out)
	return strings.TrimSpace(out.String())
}
