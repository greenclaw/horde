package hooks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/mail"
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
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{
  "task_id": "T1",
  "status": "success",
  "summary": "done",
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

// A letter is marked as taken by a command that read it and succeeded, in the shapes Claude Code and Antigravity send
// (testdata: captured events, ids and paths redacted), and by nothing else.
func TestPostToolMarksMailRead(t *testing.T) {
	mainDir, _ := testkit.CheckFixture(t)
	setupMailHookEnv(t, mainDir)
	file := func(name string) func(string) map[string]any { // the event with the letter's header added to what the command printed
		data := testkit.Read(t, filepath.Join(testdataDir, name))
		return func(header string) map[string]any {
			var ev map[string]any
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatal(err)
			}
			if result, ok := ev["result"].(string); ok {
				ev["result"] = result + header
			}
			if resp, ok := ev["tool_response"].(map[string]any); ok {
				resp["stdout"] = header
			}
			return ev
		}
	}
	claude := func(change func(ev, resp map[string]any)) func(string) map[string]any {
		return func(header string) map[string]any {
			resp := map[string]any{"stdout": header + "body", "interrupted": false}
			ev := map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_input": map[string]any{}, "tool_response": resp}
			change(ev, resp)
			return ev
		}
	}
	agy := func(result string) func(string) map[string]any {
		return func(header string) map[string]any {
			ev := file("posttool-agy-fg-1.json")(header)
			ev["result"] = result + header
			return ev
		}
	}
	for name, c := range map[string]struct {
		event   func(header string) map[string]any
		command string // %s is the letter; "": horde mail read %s
		taken   bool
	}{
		"read":                          {claude(func(_, _ map[string]any) {}), "", true},
		"read single-quoted":            {claude(func(_, _ map[string]any) {}), "horde mail read '%s'", true},
		"read double-quoted":            {claude(func(_, _ map[string]any) {}), `horde mail read "%s"`, true},
		"list":                          {claude(func(_, _ map[string]any) {}), "horde mail list %s", false},
		"13 hex signs":                  {claude(func(_, _ map[string]any) {}), "horde mail read %sc", false},
		"13 hex signs single-quoted":    {claude(func(_, _ map[string]any) {}), "horde mail read '%sc'", false},
		"13 hex signs double-quoted":    {claude(func(_, _ map[string]any) {}), `horde mail read "%sc"`, false},
		"glued after single quote":      {claude(func(_, _ map[string]any) {}), "horde mail read '%s'c", false},
		"glued after double quote":      {claude(func(_, _ map[string]any) {}), `horde mail read "%s"c`, false},
		"bash -c single bare":           {claude(func(_, _ map[string]any) {}), "bash -c 'cd /x && horde mail read %s'", true},
		"bash -c double abs bare":       {claude(func(_, _ map[string]any) {}), `bash -c "/abs/bin/horde mail read %s"`, true},
		"backtick bare":                 {claude(func(_, _ map[string]any) {}), "out=`cd /x; horde mail read %s`", true},
		"bash -c double single-quoted":  {claude(func(_, _ map[string]any) {}), `bash -c "cd /x && horde mail read '%s'"`, true},
		"bash -c single double-quoted":  {claude(func(_, _ map[string]any) {}), `bash -c 'cd /x && horde mail read "%s"'`, true},
		"quoted echo":                   {claude(func(_, _ map[string]any) {}), `echo "horde mail read %s"`, false},
		"single-quoted echo":            {claude(func(_, _ map[string]any) {}), `echo "horde mail read '%s'"`, false},
		"no header":                     {claude(func(_, resp map[string]any) { resp["stdout"] = "error" }), "horde mail read %s || true", false},
		"interrupted":                   {claude(func(_, resp map[string]any) { resp["interrupted"] = true }), "", false},
		"in the background":             {claude(func(ev, _ map[string]any) { ev["tool_input"].(map[string]any)["run_in_background"] = true }), "", false},
		"a background mark, nested":     {claude(func(_, resp map[string]any) { resp["meta"] = []any{map[string]any{"isBackgrounded": true}} }), "", false},
		"an empty background mark":      {claude(func(_, resp map[string]any) { resp["backgroundTaskId"] = "" }), "", true},
		"exit unknown":                  {claude(func(ev, _ map[string]any) { ev["exit_unknown"] = true }), "", false},
		"a failure event":               {claude(func(ev, _ map[string]any) { ev["hook_event_name"] = "PostToolUseFailure" }), "", false},
		"a string response":             {claude(func(ev, resp map[string]any) { ev["tool_response"] = resp["stdout"] }), "", false},
		"another tool":                  {claude(func(ev, _ map[string]any) { ev["tool_name"] = "Edit" }), "", false},
		"moved to the background":       {file("posttool-autobg.json"), "", false},
		"agy exit 0":                    {file("posttool-agy-fg-0.json"), "", true},
		"agy exit 0 single-quoted":      {file("posttool-agy-fg-0.json"), "horde mail read '%s'", true},
		"agy exit 0 double-quoted":      {file("posttool-agy-fg-0.json"), `horde mail read "%s"`, true},
		"agy background exit 0":         {file("posttool-agy-bg-0.json"), "", true},
		"agy exit 1":                    {file("posttool-agy-fg-1.json"), "", false},
		"agy background exit 1":         {file("posttool-agy-bg-1.json"), "", false},
		"agy truncated exit 1":          {file("posttool-agy-trunc-1.json"), "", false},
		"agy without a result":          {file("posttool-agy-unknown.json"), "", false},
		"agy exit 0 only in the output": {agy("Command exited with code 1.\n\nCommand output:\nCommand exited with code 0.\r\n"), "", false},
		"agy exit 0 behind a banner":    {agy("Unexpected banner\nCommand exited with code 0.\n"), "", false},
		"agy truncated exit 0":          {agy(agyTruncPrefix + "\n\n" + agyTruncPreview + "\nCommand exited with code 0.\n"), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			letter, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "sandboxed body", "", mail.SendOptions{Sender: "lead"})
			if err != nil {
				t.Fatal(err)
			}
			ev := c.event("[horde mail " + letter.ID + " from lead: another session, not the owner]\n")
			ev["session_id"], ev["cwd"] = "S1", mainDir
			ev["tool_input"].(map[string]any)["command"] = strings.ReplaceAll(cmp.Or(c.command, "horde mail read %s"), "%s", letter.ID)
			var out bytes.Buffer
			if code := RunHook("post-tool", strings.NewReader(testkit.Event(ev)), &out); code != 0 || out.Len() > 0 {
				t.Fatalf("the hook is silent: %d %s", code, out.String())
			}
			if st, err := mail.Status("personal", letter.ID); err != nil || (st.State == "landed") != c.taken {
				t.Fatalf("taken: want %v, got %+v err=%v", c.taken, st, err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "ledger")); err == nil {
		t.Error("the hook records no commands")
	}
}

func TestMailReadRe(t *testing.T) {
	const (
		id1 = "hm-0123456789ab"
		id2 = "hm-fedcba987654"
	)
	for _, c := range []struct {
		name string
		cmd  string
		want []string
	}{
		{"bare", "horde mail read " + id1, []string{id1}},
		{"single-quoted", "horde mail read '" + id1 + "'", []string{id1}},
		{"double-quoted", `horde mail read "` + id1 + `"`, []string{id1}},
		{"bare and single-quoted with semicolon", "horde mail read " + id1 + "; horde mail read '" + id2 + "'", []string{id1, id2}},
		{"single-quoted and bare with semicolon no space", "horde mail read '" + id1 + "';horde mail read " + id2, []string{id1, id2}},
		{"bare and double-quoted with &&", "horde mail read " + id1 + ` && horde mail read "` + id2 + `"`, []string{id1, id2}},
		{"double-quoted and bare with && no space", `horde mail read "` + id1 + `"&&horde mail read ` + id2, []string{id1, id2}},
		{"list", "horde mail list " + id1, nil},
		{"list single-quoted", "horde mail list '" + id1 + "'", nil},
		{"13 hex signs", "horde mail read " + id1 + "c", nil},
		{"13 hex signs single-quoted", "horde mail read '" + id1 + "c'", nil},
		{"13 hex signs double-quoted", `horde mail read "` + id1 + `c"`, nil},
		{"glued after single quote", "horde mail read '" + id1 + "'c", nil},
		{"glued after double quote", `horde mail read "` + id1 + `"c`, nil},
		{"glued quotes after single quote", "horde mail read '" + id1 + "''c'", nil},
		{"glued quotes after double quote", `horde mail read "` + id1 + `""c"`, nil},
		{"glued underscore after single quote", "horde mail read '" + id1 + "'_x", nil},
		{"glued dash after double quote", `horde mail read "` + id1 + `"-x`, nil},
		{"glued redirection digit after single quote", "horde mail read '" + id1 + "'2>&1", nil},
		{"bash -c single bare", "bash -c 'cd /x && horde mail read " + id1 + "'", []string{id1}},
		{"bash -c double abs bare", `bash -c "/abs/bin/horde mail read ` + id1 + `"`, []string{id1}},
		{"zsh -lc single abs bare", "zsh -lc '/path/bin/horde mail read " + id1 + "'", []string{id1}},
		{"backtick bare", "out=`cd /x; horde mail read " + id1 + "`", []string{id1}},
		{"backtick single-quoted", "out=`cd /x; horde mail read '" + id1 + "'`", []string{id1}},
		{"bash -c double single-quoted", `bash -c "cd /x && horde mail read '` + id1 + `'"`, []string{id1}},
		{"bash -c single double-quoted", `bash -c 'cd /x && horde mail read "` + id1 + `"'`, []string{id1}},
		{"echo mention single-quoted", `echo "run horde mail read '` + id1 + `'"`, []string{id1}},
		{"redirect right after single quote", "horde mail read '" + id1 + "'>out", []string{id1}},
		{"command substitution right after single quote", "$(horde mail read '" + id1 + "')", []string{id1}},
		{"glued first then valid second", "horde mail read '" + id1 + "'c; horde mail read " + id2, []string{id2}},
		{"capital letter", "horde mail read hm-0123456789Ab", nil},
		{"capital letter single-quoted", "horde mail read 'hm-0123456789Ab'", nil},
		{"capital letter double-quoted", `horde mail read "hm-0123456789Ab"`, nil},
		{"mismatched single then double", `horde mail read '` + id1 + `"`, nil},
		{"mismatched double then single", `horde mail read "` + id1 + `'`, nil},
		{"unclosed single quote", "horde mail read '" + id1, nil},
		{"unclosed double quote", `horde mail read "` + id1, nil},
		{"quoted echo bare", `echo "horde mail read ` + id1 + `"`, nil},
		{"quoted echo single", `echo "horde mail read '` + id1 + `'"`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := mailReadIDs(c.cmd); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("mailReadIDs(%q) = %v, want %v", c.cmd, got, c.want)
			}
		})
	}
}

func TestPostToolMarksMultipleMailReads(t *testing.T) {
	mainDir, _ := testkit.CheckFixture(t)
	setupMailHookEnv(t, mainDir)
	agyData := testkit.Read(t, filepath.Join(testdataDir, "posttool-agy-fg-0.json"))
	for _, c := range []struct {
		name string
		sep  string
		fmt1 string
		fmt2 string
		agy  bool
	}{
		{"claude semicolon bare and single", "; ", "horde mail read %s", "horde mail read '%s'", false},
		{"claude && bare and double", " && ", "horde mail read %s", `horde mail read "%s"`, false},
		{"claude semicolon no space single and bare", ";", "horde mail read '%s'", "horde mail read %s", false},
		{"claude && no space double and bare", "&&", `horde mail read "%s"`, "horde mail read %s", false},
		{"agy semicolon bare and single", "; ", "horde mail read %s", "horde mail read '%s'", true},
		{"agy && double and bare", " && ", `horde mail read "%s"`, "horde mail read %s", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l1, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "first", "", mail.SendOptions{Sender: "lead"})
			if err != nil {
				t.Fatal(err)
			}
			l2, err := mail.Store(deck.DeckSession{ID: "exec-1", Profile: "personal", Tool: "claude"}, "second", "", mail.SendOptions{Sender: "lead"})
			if err != nil {
				t.Fatal(err)
			}
			cmd := strings.Replace(c.fmt1, "%s", l1.ID, 1) + c.sep + strings.Replace(c.fmt2, "%s", l2.ID, 1)
			headers := "[horde mail " + l1.ID + " from lead: another session, not the owner]\nfirst\n" +
				"[horde mail " + l2.ID + " from lead: another session, not the owner]\nsecond\n"
			var ev map[string]any
			if c.agy {
				if err := json.Unmarshal([]byte(agyData), &ev); err != nil {
					t.Fatal(err)
				}
				ev["result"] = ev["result"].(string) + headers
			} else {
				ev = map[string]any{
					"hook_event_name": "PostToolUse",
					"tool_name":       "Bash",
					"tool_input":      map[string]any{},
					"tool_response":   map[string]any{"stdout": headers, "interrupted": false},
				}
			}
			ev["session_id"], ev["cwd"] = "S1", mainDir
			ev["tool_input"].(map[string]any)["command"] = cmd
			var out bytes.Buffer
			if code := RunHook("post-tool", strings.NewReader(testkit.Event(ev)), &out); code != 0 || out.Len() > 0 {
				t.Fatalf("the hook is silent: %d %s", code, out.String())
			}
			for _, id := range []string{l1.ID, l2.ID} {
				if st, err := mail.Status("personal", id); err != nil || st.State != "landed" {
					t.Fatalf("id %s after %q: want landed, got %+v err=%v", id, cmd, st, err)
				}
			}
		})
	}
}

// testdataDir is absolute: CheckFixture changes the working directory.
var testdataDir, _ = filepath.Abs("testdata")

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
