package executor

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// agyLaunchRig: an Antigravity executor before its launch line, an agent-deck that fails every session send, and agy's
// records under cli. enter is run at Enter.
func agyLaunchRig(t *testing.T, enter func(cli, tree string) string) (r *menuRig, cli, tree, line string) {
	t.Helper()
	r = newMenuRigFor(t, "antigravity", "", "", "")
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), strings.Replace(testkit.Read(t, filepath.Join(bin, "agent-deck")),
		`"session send") `, `"session send") echo broken >&2; exit 1 ;; "unused") `, 1))
	cli = filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cli, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.AgySummariesDB(t, cli, nil)
	var rows []struct{ Path string }
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &rows); err != nil {
		t.Fatal(err)
	}
	tree = rows[0].Path
	line = "Task MN-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), line+"\n")
	testkit.FakeAgyTmux(t, bin, r.fake, testkit.AgyPane("", "repo │ main │ Gemini Helium (High) │ 0%q"))
	testkit.Write(t, filepath.Join(r.fake, "enter.sh"), enter(cli, tree))
	return r, cli, tree, line
}

func (r *menuRig) sendLaunch() (int, string) {
	var out, errOut bytes.Buffer
	code := RunSend([]string{r.taskDir, "launch.txt"}, &out, &errOut)
	return code, out.String() + errOut.String()
}

func shortLaunchProof(t *testing.T) {
	limit, every := AgyLaunchProofLimit, agyLaunchProofEvery
	AgyLaunchProofLimit, agyLaunchProofEvery = 100*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { AgyLaunchProofLimit, agyLaunchProofEvery = limit, every })
}

// agySaid is a transcript line of a user message.
func agySaid(t *testing.T, step int, at time.Time, text string) string {
	return testkit.JsonLine(t, map[string]any{"step_index": step, "type": "USER_INPUT", "created_at": at.UTC().Format(time.RFC3339),
		"content": "<USER_REQUEST>\n" + text + "\n</USER_REQUEST>"}) + "\n"
}

func writeAgyTranscript(t *testing.T, cli, conv, text string) {
	t.Helper()
	dir := filepath.Join(cli, "brain", conv, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "transcript.jsonl"), text)
}

func TestAgyLaunchProvenByItsRecord(t *testing.T) {
	record := func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-1") }
	t.Run("new conversation", func(t *testing.T) {
		r, _, _, line := agyLaunchRig(t, record)
		code, said := r.sendLaunch()
		if code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-1") || !r.lastRow().Proven() {
			t.Fatalf("exit %d: %s", code, said)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "typed.log")); got != line+"\n" {
			t.Errorf("typed %q", got)
		}
	})
	t.Run("beside an unreadable old conversation", func(t *testing.T) {
		r, cli, tree, _ := agyLaunchRig(t, record)
		testkit.AgySummariesDBAdd(t, cli, "conv-bad", tree)
		if err := os.MkdirAll(filepath.Join(cli, "brain", "conv-bad", ".system_generated", "logs", "transcript_full.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		if code, said := r.sendLaunch(); code != 0 {
			t.Fatalf("exit %d: %s", code, said)
		}
	})
	t.Run("new message in a known conversation", func(t *testing.T) {
		r, cli, tree, line := agyLaunchRig(t, record)
		testkit.AgySummariesDBAdd(t, cli, "conv-1", tree)
		writeAgyTranscript(t, cli, "conv-1", agySaid(t, 0, time.Now().Add(-time.Hour), line))
		if code, said := r.sendLaunch(); code != 0 {
			t.Fatalf("exit %d: %s", code, said)
		}
	})
}

// Only a whole line counts as unreadable: agy may be writing the last one.
func TestAgyUserMsgs(t *testing.T) {
	cli := t.TempDir()
	good := agySaid(t, 3, time.Now(), "hello")
	for name, c := range map[string]struct {
		text string
		n    int
		bad  bool
	}{
		"half written last line": {good + good[:len(good)-5], 1, false},
		"only a half line":       {good[:len(good)-5], 0, false},
		"one broken line":        {strings.Replace(good, "3", `"3"`, 1) + good, 1, true},
		"no time":                {strings.Replace(good, "created_at", "at", 1), 0, true},
		"other rows":             {`{"type":"TOOL","content":"\"USER_INPUT\""}` + "\n", 0, false},
	} {
		writeAgyTranscript(t, cli, "c", c.text)
		if msgs, err := agyUserMsgs(cli, "c"); len(msgs) != c.n || (err != nil) != c.bad {
			t.Errorf("%s: %d messages, %v", name, len(msgs), err)
		}
	}
}

func TestAgyLaunchNotProven(t *testing.T) {
	nothing := func(cli, tree string) string { return "" }
	for name, prepare := range map[string]func(r *menuRig, cli, tree, line string){
		"lost line": func(*menuRig, string, string, string) {},
		"old conversation": func(r *menuRig, cli, tree, line string) {
			testkit.AgySummariesDBAdd(t, cli, "conv-old", tree)
			writeAgyTranscript(t, cli, "conv-old", agySaid(t, 0, time.Now(), line))
		},
		"old conversation listed late": func(r *menuRig, cli, tree, line string) {
			writeAgyTranscript(t, cli, "conv-old", agySaid(t, 0, time.Now().Add(-time.Hour), line))
			testkit.Write(t, filepath.Join(r.fake, "enter.sh"), "sqlite3 '"+cli+"/conversation_summaries.db' \"insert into conversation_summaries values ('conv-old','','[\\\"file://"+tree+"\\\"]',0)\"")
		},
		"another message": func(r *menuRig, cli, tree, line string) {
			testkit.Write(t, filepath.Join(r.fake, "enter.sh"), "text=other\n"+testkit.AgyRecord(cli, tree, "conv-1"))
		},
		"another tree": func(r *menuRig, cli, tree, line string) {
			testkit.Write(t, filepath.Join(r.fake, "enter.sh"), testkit.AgyRecord(cli, filepath.Dir(tree), "conv-1"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			shortLaunchProof(t)
			r, cli, tree, line := agyLaunchRig(t, nothing)
			prepare(r, cli, tree, line)
			code, said := r.sendLaunch()
			if code != 1 || !strings.Contains(said, "not proven: submitted, but agy recorded no new user message") || r.lastRow().Proven() {
				t.Fatalf("exit %d: %s", code, said)
			}
		})
	}
	// what horde could not read is named, not told as something agy did not do
	for name, c := range map[string]struct {
		prepare func(r *menuRig, cli, tree string)
		want    string
	}{
		"no index at all": {func(r *menuRig, cli, tree string) {
			for _, s := range []string{"", "-wal"} {
				_ = os.Remove(filepath.Join(cli, "conversation_summaries.db"+s))
			}
		}, "conversation_summaries.db"},
		"changed transcript format": {func(r *menuRig, cli, tree string) {
			testkit.AgySummariesDBAdd(t, cli, "conv-1", tree)
			writeAgyTranscript(t, cli, "conv-1", `{"step_index":"0","type":"USER_INPUT","created_at":1,"content":"x"}`+"\n")
		}, "conv-1: 1 of 1 user messages cannot be read (format changed?)"},
	} {
		t.Run(name, func(t *testing.T) {
			shortLaunchProof(t)
			r, cli, tree, _ := agyLaunchRig(t, nothing)
			c.prepare(r, cli, tree)
			code, said := r.sendLaunch()
			if code != 1 || !strings.Contains(said, "not proven: submitted, but agy's records cannot all be read") || !strings.Contains(said, c.want) ||
				strings.Contains(said, "recorded no new") || r.lastRow().Proven() {
				t.Fatalf("exit %d: %s", code, said)
			}
		})
	}
	t.Run("no temp directory: nothing typed", func(t *testing.T) {
		r, _, _, _ := agyLaunchRig(t, nothing)
		t.Setenv("TMPDIR", filepath.Join(r.fake, "gone"))
		if code, said := r.sendLaunch(); code != 1 || !strings.Contains(said, "agy's conversations cannot be read") || r.sent() {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})
	t.Run("unreadable records: nothing typed", func(t *testing.T) {
		r, cli, _, _ := agyLaunchRig(t, nothing)
		testkit.Write(t, filepath.Join(cli, "conversation_summaries.db"), "no database")
		_ = os.Remove(filepath.Join(cli, "conversation_summaries.db-wal"))
		code, said := r.sendLaunch()
		if code != 1 || !strings.Contains(said, "agy's conversations cannot be read") || r.sent() {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})
	t.Run("draft in the box", func(t *testing.T) {
		r, _, _, _ := agyLaunchRig(t, nothing)
		testkit.Write(t, filepath.Join(r.fake, "pane.txt"), testkit.AgyPane("a draft", "a │ b │ c"))
		code, said := r.sendLaunch()
		if code != 1 || !strings.Contains(said, "failed: the input box holds text") || r.sent() {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})
}

func TestAgyLaunchResendAfterUnprovenFindsRecord(t *testing.T) {
	t.Run("after unreadable index on first run", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, _, line := agyLaunchRig(t, func(cli, tree string) string {
			return testkit.AgyRecord(cli, tree, "conv-1") + "\nchmod 000 '" + filepath.Join(cli, "conversation_summaries.db") + "'\n"
		})
		db := filepath.Join(cli, "conversation_summaries.db")
		t.Cleanup(func() { _ = os.Chmod(db, 0o644) })
		code, said := r.sendLaunch()
		if code != 1 || !strings.Contains(said, "not proven: submitted, but agy's records cannot all be read") {
			t.Fatalf("first run: exit %d: %s", code, said)
		}
		if err := os.Chmod(db, 0o644); err != nil {
			t.Fatal(err)
		}
		code2, said2 := r.sendLaunch()
		typed := testkit.Read(t, filepath.Join(r.fake, "typed.log"))
		if count := strings.Count(typed, line); count != 1 {
			t.Fatalf("launch line typed %d times after retry (exit %d: %s)", count, code2, said2)
		}
		if code2 != 0 || !strings.Contains(said2, "delivered: agy already recorded it in conversation conv-1") || !r.lastRow().Proven() {
			t.Fatalf("second run: exit %d: %s", code2, said2)
		}
	})

	t.Run("after uncertain row beside unreadable conversation", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, line := agyLaunchRig(t, func(string, string) string { return "" })
		launchPath := filepath.Join(r.taskDir, "launch.txt")
		if err := AppendSendRow(r.taskDir, SendRow{
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: launchPath,
			Result: "not proven: uncertain: typed, no Enter, but agy recorded no new user message within 1m0s",
		}); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-bad", tree)
		if err := os.MkdirAll(filepath.Join(cli, "brain", "conv-bad", ".system_generated", "logs", "transcript_full.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-1", tree)
		writeAgyTranscript(t, cli, "conv-1", agySaid(t, 0, time.Now(), line))
		code, said := r.sendLaunch()
		if r.sent() {
			t.Fatalf("launch line typed again after uncertain row (exit %d: %s)", code, said)
		}
		if code != 0 || !strings.Contains(said, "delivered: agy already recorded it in conversation conv-1") || !r.lastRow().Proven() {
			t.Fatalf("exit %d: %s", code, said)
		}
	})

	t.Run("after launch.txt touched forward", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, line := agyLaunchRig(t, func(string, string) string { return "" })
		launchPath := filepath.Join(r.taskDir, "launch.txt")
		attemptAt := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
		if err := AppendSendRow(r.taskDir, SendRow{
			At: attemptAt.UTC().Format(time.RFC3339), Kind: "message", File: launchPath,
			Result: "not proven: submitted, but agy's records cannot all be read",
		}); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(launchPath, later, later); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-1", tree)
		writeAgyTranscript(t, cli, "conv-1", agySaid(t, 0, attemptAt, line))
		code, said := r.sendLaunch()
		if r.sent() {
			t.Fatalf("launch line typed again after launch.txt was touched (exit %d: %s)", code, said)
		}
		if code != 0 || !strings.Contains(said, "delivered: agy already recorded it in conversation conv-1") || !r.lastRow().Proven() {
			t.Fatalf("exit %d: %s", code, said)
		}
	})
}

func TestAgyLaunchResendUnreadableRecordsRefuses(t *testing.T) {
	nothing := func(string, string) string { return "" }
	seedUnproven := func(t *testing.T, taskDir string) {
		t.Helper()
		if err := AppendSendRow(taskDir, SendRow{
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: filepath.Join(taskDir, "launch.txt"),
			Result: "not proven: submitted, but agy's records cannot all be read",
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("unreadable sends.jsonl", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, nothing)
		sendsPath := filepath.Join(r.taskDir, "sends.jsonl")
		if err := os.Mkdir(sendsPath, 0o755); err != nil {
			t.Fatal(err)
		}
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "sends.jsonl") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("corrupt sends.jsonl", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, nothing)
		testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), "{not json\n")
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "sends.jsonl") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("unreadable conversation transcript after unproven attempt", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, _ := agyLaunchRig(t, nothing)
		seedUnproven(t, r.taskDir)
		testkit.AgySummariesDBAdd(t, cli, "conv-bad", tree)
		if err := os.MkdirAll(filepath.Join(cli, "brain", "conv-bad", ".system_generated", "logs", "transcript_full.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "agy's records cannot all be read") || !strings.Contains(said, "conv-bad") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("missing conversation index after unproven attempt", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, _, _ := agyLaunchRig(t, nothing)
		seedUnproven(t, r.taskDir)
		for _, s := range []string{"", "-wal"} {
			_ = os.Remove(filepath.Join(cli, "conversation_summaries.db"+s))
		}
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "conversation_summaries.db") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("unreadable workspace_uris row in index", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, _ := agyLaunchRig(t, nothing)
		seedUnproven(t, r.taskDir)
		testkit.AgySummariesDBAdd(t, cli, "conv-ok", tree)
		writeAgyTranscript(t, cli, "conv-ok", agySaid(t, 0, time.Now(), "unrelated"))
		db := filepath.Join(cli, "conversation_summaries.db")
		if out, err := exec.Command("sqlite3", db, "insert into conversation_summaries values ('conv-bad','','not-json',0)").CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v: %s", err, out)
		}
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "conversation_summaries.db") || !strings.Contains(said, "conv-bad") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("empty workspace_uris row in index does not block retry", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-new") })
		seedUnproven(t, r.taskDir)
		db := filepath.Join(cli, "conversation_summaries.db")
		if out, err := exec.Command("sqlite3", db, "insert into conversation_summaries values ('conv-no-ws','no workspace','',0)").CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v: %s", err, out)
		}
		code, said := r.sendLaunch()
		if !r.sent() || code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-new") {
			t.Fatalf("expected retry to ignore empty workspace_uris and type; exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	t.Run("unparsable last USER_INPUT line", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, _ := agyLaunchRig(t, nothing)
		seedUnproven(t, r.taskDir)
		testkit.AgySummariesDBAdd(t, cli, "conv-1", tree)
		writeAgyTranscript(t, cli, "conv-1", `{"step_index":"bad","type":"USER_INPUT","created_at":1,"content":"x"}`)
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "conv-1") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})

	t.Run("listed conversation without transcript file", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, _ := agyLaunchRig(t, nothing)
		seedUnproven(t, r.taskDir)
		testkit.AgySummariesDBAdd(t, cli, "conv-empty", tree)
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "conv-empty") {
			t.Fatalf("exit %d, typed %v: %s", code, r.sent(), said)
		}
	})
}

func TestAgyLaunchRelaunchIgnoresOldSession(t *testing.T) {
	now := time.Now().Truncate(time.Second)

	t.Run("legacy unproven row older than launch.json ts", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, line := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-new") })
		oldAt := now.Add(-2 * time.Minute)
		testkit.Write(t, filepath.Join(r.taskDir, "launch.json"), testkit.JsonLine(t, map[string]string{
			"harness": "agy", "session": "sess-1", "ts": now.UTC().Format(time.RFC3339),
		})+"\n")
		if err := AppendSendRow(r.taskDir, SendRow{
			At: oldAt.UTC().Format(time.RFC3339), Kind: "message", File: filepath.Join(r.taskDir, "launch.txt"),
			Result: "not proven: submitted, but agy's records cannot all be read",
		}); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-old", tree)
		writeAgyTranscript(t, cli, "conv-old", agySaid(t, 0, oldAt, line))

		code, said := r.sendLaunch()
		if !r.sent() || code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-new") {
			t.Fatalf("expected launch to type into new session and prove conv-new; exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	t.Run("same-second relaunch distinguished by row session", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, line := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-new") })
		testkit.Write(t, filepath.Join(r.taskDir, "launch.json"), testkit.JsonLine(t, map[string]string{
			"harness": "agy", "session": "sess-1", "ts": now.UTC().Format(time.RFC3339),
		})+"\n")
		if err := AppendSendRow(r.taskDir, SendRow{
			At: now.UTC().Format(time.RFC3339), Kind: "message", File: filepath.Join(r.taskDir, "launch.txt"),
			Result: "not proven: submitted, but agy's records cannot all be read", Session: "sess-old",
		}); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-old", tree)
		writeAgyTranscript(t, cli, "conv-old", agySaid(t, 0, now, line))

		code, said := r.sendLaunch()
		if !r.sent() || code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-new") {
			t.Fatalf("expected relaunch to ignore sess-old row and type into sess-1; exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	t.Run("old launch.txt mtime does not match earlier session", func(t *testing.T) {
		shortLaunchProof(t)
		r, cli, tree, line := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-new") })
		oldAt := now.Add(-10 * time.Minute)
		launchPath := filepath.Join(r.taskDir, "launch.txt")
		if err := os.Chtimes(launchPath, oldAt, oldAt); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(r.taskDir, "launch.json"), testkit.JsonLine(t, map[string]string{
			"harness": "agy", "session": "sess-1", "ts": now.UTC().Format(time.RFC3339),
		})+"\n")
		if err := AppendSendRow(r.taskDir, SendRow{
			At: now.UTC().Format(time.RFC3339), Kind: "message", File: launchPath,
			Result: "not proven: submitted, but agy recorded no new user message", Session: "sess-1",
		}); err != nil {
			t.Fatal(err)
		}
		testkit.AgySummariesDBAdd(t, cli, "conv-old", tree)
		writeAgyTranscript(t, cli, "conv-old", agySaid(t, 0, oldAt, line))

		code, said := r.sendLaunch()
		if !r.sent() || code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-new") {
			t.Fatalf("expected old launch.txt mtime not to match conv-old; exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	t.Run("first send ignores unreadable launch.json", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-new") })
		if err := os.Mkdir(filepath.Join(r.taskDir, "launch.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, said := r.sendLaunch()
		if !r.sent() || code != 0 || !strings.Contains(said, "delivered: agy recorded it in conversation conv-new") {
			t.Fatalf("expected first send to ignore unreadable launch.json; exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})
}
