package executor

import (
	"bytes"
	"encoding/json"
	"os"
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

func TestAgyLaunchResendGuard(t *testing.T) {
	t.Run("same session unproven refuses and types nothing", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, line := agyLaunchRig(t, func(string, string) string { return "" })
		code1, said1 := r.sendLaunch()
		if code1 != 1 || !strings.Contains(said1, "not proven: submitted") {
			t.Fatalf("first run: exit %d: %s", code1, said1)
		}
		if got := r.lastRow().Session; got != "sess-1" {
			t.Fatalf("first row session = %q, want sess-1", got)
		}
		code2, said2 := r.sendLaunch()
		typed := testkit.Read(t, filepath.Join(r.fake, "typed.log"))
		if count := strings.Count(typed, line); count != 1 {
			t.Fatalf("launch line typed %d times (want 1); exit %d:\n%s", count, code2, said2)
		}
		if code2 != 1 {
			t.Fatalf("second run: exit %d, want 1:\n%s", code2, said2)
		}
		for _, want := range []string{
			"an earlier send of the task line to this session is not proven",
			"agent-deck -p personal session output sess-1",
			"horde send --anyway " + r.taskDir + " launch.txt",
		} {
			if !strings.Contains(said2, want) {
				t.Errorf("second run missing %q:\n%s", want, said2)
			}
		}
	})

	t.Run("same session with --anyway types and proves", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-1") })
		if err := AppendSendRow(r.taskDir, SendRow{
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message",
			File: filepath.Join(r.taskDir, "launch.txt"), Session: "sess-1",
			Result: "not proven: submitted, but agy recorded no new user message",
		}); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		code := RunSend([]string{"--anyway", r.taskDir, "launch.txt"}, &out, &errOut)
		said := out.String() + errOut.String()
		if code != 0 || !r.sent() || !strings.Contains(said, "delivered: agy recorded it in conversation conv-1") {
			t.Fatalf("exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	for name, row := range map[string]SendRow{
		"another session": {
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message",
			Session: "sess-old", Result: "not proven: submitted",
		},
		"row without session id": {
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message",
			Result: "not proven: submitted",
		},
		"failed row same session": {
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message",
			Session: "sess-1", Result: "failed: the input box holds text",
		},
		"refused row same session": {
			At: time.Now().UTC().Format(time.RFC3339), Kind: "message",
			Session: "sess-1", Result: "refused: something",
		},
	} {
		t.Run(name+" types without --anyway", func(t *testing.T) {
			shortLaunchProof(t)
			r, _, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-1") })
			row.File = filepath.Join(r.taskDir, "launch.txt")
			if err := AppendSendRow(r.taskDir, row); err != nil {
				t.Fatal(err)
			}
			code, said := r.sendLaunch()
			if code != 0 || !r.sent() || !strings.Contains(said, "delivered: agy recorded it in conversation conv-1") {
				t.Fatalf("exit %d, typed %v:\n%s", code, r.sent(), said)
			}
		})
	}

	t.Run("unreadable line in sends.jsonl does not block", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, func(cli, tree string) string { return testkit.AgyRecord(cli, tree, "conv-1") })
		testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), "{not json\n")
		code, said := r.sendLaunch()
		if code != 0 || !r.sent() || !strings.Contains(said, "delivered: agy recorded it in conversation conv-1") {
			t.Fatalf("exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})

	t.Run("unreadable sends.jsonl refuses with reason", func(t *testing.T) {
		shortLaunchProof(t)
		r, _, _, _ := agyLaunchRig(t, func(string, string) string { return "" })
		if err := os.Mkdir(filepath.Join(r.taskDir, "sends.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, said := r.sendLaunch()
		if code != 1 || r.sent() || !strings.Contains(said, "sends.jsonl cannot be read") {
			t.Fatalf("exit %d, typed %v:\n%s", code, r.sent(), said)
		}
	})
}
