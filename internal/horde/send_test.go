package horde

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/hooks"
	"github.com/greenclaw/horde/internal/testkit"
)

// sendRig is the status rig with an agent-deck that also takes sends: it keeps the text in sent.txt, answers
// "session send" with send.json (exit code in send.exit) and "session send-status" with delivery.json.
type sendRig struct {
	*statusRig
	msg string
}

func newSendRig(t *testing.T, tool string) *sendRig {
	t.Helper()
	r := &sendRig{statusRig: newStatusRig(t, "SD-1", "feature/task/SD-1")}
	testkit.Executable(t, filepath.Join(r.bin, "agent-deck"), `#!/bin/sh
printf '%s%s\n' "${AGENTDECK_PROFILE:+ENV=$AGENTDECK_PROFILE }" "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`; else cat "$FAKE/profile.json"; fi ;;
"session output") echo ready ;;
"session send") `+testkit.FakeMailMark(`[ "$(cat "$FAKE/send.exit")" = 0 ] && grep -q '"landed"' "$FAKE/delivery.json" 2>/dev/null && { ! grep -q '"delivery"' "$FAKE/send.json" 2>/dev/null || grep -q '"delivery":"delivered' "$FAKE/send.json" 2>/dev/null; } && [ -s "$FAKE/send.json" ] && grep -q '{' "$FAKE/send.json" 2>/dev/null`)+`printf '%s' "$_hm_in" >> "$FAKE/sent.txt"; cat "$FAKE/send.json"; exit "$(cat "$FAKE/send.exit")" ;;
"session send-status") cat "$FAKE/delivery.json" ;;
"session command") printf '%s\n' "$*" >> "$FAKE/model.log"; [ -f "$FAKE/command.err" ] && cat "$FAKE/command.err" >&2; [ -x "$FAKE/on-command" ] && "$FAKE/on-command"; cat "$FAKE/command.json"; exit "$(cat "$FAKE/command.exit")" ;;
"session set") exit "$(cat "$FAKE/set.exit")" ;;
"session set-transition-notify") [ ! -e "$FAKE/notify.fail" ] || { echo 'notify broke' >&2; exit 1; } ;;
*) exit 2 ;;
esac
`)
	r.session(tool, "waiting", "live")
	r.answer(0, `{"send_id":"q-1","state":"queued"}`)
	r.delivery(`{"state":"landed"}`)
	testkit.Write(t, filepath.Join(r.fake, "command.json"), `{"ok":true,"kind":"model","after":"Opus 5.5"}`)
	testkit.Write(t, filepath.Join(r.fake, "command.exit"), "0")
	testkit.Write(t, filepath.Join(r.fake, "set.exit"), "0")
	r.msg = filepath.Join(t.TempDir(), "fix-round-1.md")
	testkit.Write(t, r.msg, "drop round 3; $(touch nope) \"quoted\"\n")
	every, limit := executor.SendPollEvery, executor.SendPollLimit
	executor.SendPollEvery, executor.SendPollLimit = time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { executor.SendPollEvery, executor.SendPollLimit = every, limit })
	return r
}

func (r *sendRig) session(tool, status, source string) {
	r.t.Helper()
	put := func(name string, row map[string]string) {
		b, err := json.Marshal([]map[string]string{row})
		if err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, filepath.Join(r.fake, name), string(b))
	}
	put("all.json", map[string]string{"id": "sess-1", "title": "SD-1", "path": r.worktree, "profile": "personal"})
	put("profile.json", map[string]string{"id": "sess-1", "tool": tool, "status": status, "status_source": source, "tmux_session": "tm-1", "model": "sonnet"})
}

func (r *sendRig) answer(exit int, reply string) {
	testkit.Write(r.t, filepath.Join(r.fake, "send.json"), reply)
	testkit.Write(r.t, filepath.Join(r.fake, "send.exit"), strconv.Itoa(exit))
}

func (r *sendRig) delivery(reply string) {
	testkit.Write(r.t, filepath.Join(r.fake, "delivery.json"), reply)
}

// looked writes status.json as a `horde status` run age ago would have, at the branch head of that moment.
func (r *sendRig) looked(age time.Duration) string {
	r.t.Helper()
	at := time.Now().Add(-age).UTC().Format(time.RFC3339)
	b, err := json.Marshal(executor.TaskStatusRecord{At: at, Head: r.headSHA, ExecutorState: "waiting", Branch: "feature/task/SD-1"})
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.taskDir, "status.json"), string(b))
	return at
}

func (r *sendRig) send(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(append([]string{"send"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// sends are the "session send" calls the fake agent-deck saw.
func (r *sendRig) sends() []string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	var calls []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "session send ") {
			calls = append(calls, line)
		}
	}
	return calls
}

func (r *sendRig) rows() []executor.SendRow {
	r.t.Helper()
	var rows []executor.SendRow
	for _, line := range strings.Split(strings.TrimSpace(testkit.Read(r.t, filepath.Join(r.taskDir, "sends.jsonl"))), "\n") {
		var row executor.SendRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			r.t.Fatalf("row %q: %v", line, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func (r *sendRig) onlyRow() executor.SendRow {
	r.t.Helper()
	rows := r.rows()
	if len(rows) != 1 {
		r.t.Fatalf("got %d sends.jsonl rows, want 1: %+v", len(rows), rows)
	}
	return rows[0]
}

func TestSendRefused(t *testing.T) {
	cases := map[string]struct {
		arrange func(r *sendRig)
		cause   string
	}{
		"session stopped": {func(r *sendRig) {
			r.looked(0)
			r.session("claude", "stopped", "live")
		}, "is not live"},
		"session errored": {func(r *sendRig) {
			r.looked(0)
			r.session("claude", "error", "live")
		}, "is not live"},
		"cached status, tmux gone": {func(r *sendRig) {
			r.looked(0)
			r.session("claude", "running", "cached")
			r.t.Setenv("FAKE_TMUX_ALIVE", "0")
		}, "is not live"},
		"no session": {func(r *sendRig) {
			r.looked(0)
			testkit.Write(r.t, filepath.Join(r.fake, "all.json"), "[]")
		}, "executor's session cannot be found"},
		"session not listed in its profile": {func(r *sendRig) {
			r.looked(0)
			testkit.Write(r.t, filepath.Join(r.fake, "profile.json"), "[]")
		}, "executor's session cannot be found"},
		"agent-deck fails": {func(r *sendRig) {
			r.looked(0)
			testkit.Executable(r.t, filepath.Join(r.bin, "agent-deck"), "#!/bin/sh\nprintf '%s\\n' 'boom' 'second line' >&2; exit 1\n")
		}, "boom second line"},
		"no worktree for the task": {func(r *sendRig) {
			r.looked(0)
			testkit.Git(r.t, r.mainDir, "worktree", "remove", r.worktree)
		}, "executor's session cannot be found"},
		"head unknown": {func(r *sendRig) {
			r.looked(0)
			testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"tree":%q}`, filepath.Join(r.t.TempDir(), "gone")))
		}, "the branch head is unknown"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			c.arrange(r) // every case looks first
			before := testkit.Read(t, filepath.Join(r.taskDir, "status.json"))
			code, out, errOut := r.send(r.taskDir, r.msg)
			// Neither a failed collection nor a dead session moves the baseline.
			if after := testkit.Read(t, filepath.Join(r.taskDir, "status.json")); after != before {
				t.Errorf("status.json changed by a refusal:\n%s", after)
			}
			if code != 1 {
				t.Fatalf("exit %d, want 1: %s%s", code, out, errOut)
			}
			line := strings.TrimSuffix(errOut, "\n")
			for _, want := range []string{"send refused", c.cause} {
				if !strings.Contains(line, want) {
					t.Errorf("refusal %q lacks %q", line, want)
				}
			}
			if strings.Contains(line, "\n") {
				t.Errorf("refusal is not one line: %q", errOut)
			}
			if calls := r.sends(); len(calls) != 0 {
				t.Errorf("a refused send reached agent-deck: %v", calls)
			}
			row := r.onlyRow()
			if row.Kind != "message" || row.File != r.msg || row.At == "" || row.SendID != "" ||
				!strings.HasPrefix(row.Result, "refused: ") || !strings.Contains(row.Result, c.cause) {
				t.Errorf("row %+v", row)
			}
		})
	}
}

// A message file that cannot be sent is its own cause: looking at the executor again would not help.
func TestSendBadFile(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	empty := filepath.Join(t.TempDir(), "empty.md")
	testkit.Write(t, empty, " \n")
	for file, cause := range map[string]string{empty: "is empty", r.msg + ".gone": "no such file"} {
		code, _, errOut := r.send(r.taskDir, file)
		if code != 1 || !strings.Contains(errOut, cause) || strings.Contains(errOut, "horde status") {
			t.Errorf("%s: exit %d: %q", file, code, errOut)
		}
		rows := r.rows()
		if last := rows[len(rows)-1]; last.File != file || !strings.HasPrefix(last.Result, "refused: ") || !strings.Contains(last.Result, cause) {
			t.Errorf("row %+v", last)
		}
	}
	if calls := r.sends(); len(calls) != 0 || len(r.rows()) != 2 {
		t.Errorf("calls %v, rows %+v", calls, r.rows())
	}
}

func TestSendFreshStatus(t *testing.T) {
	r := newSendRig(t, "claude")
	r.commitInWorktree("a.txt", "one\n", "first")
	var out0, err0 bytes.Buffer
	if code := run([]string{"status", r.taskDir}, &out0, &err0); code != 0 { // the real writer of status.json
		t.Fatalf("status exit %d: %s", code, err0.String())
	}
	code, out, errOut := r.send(r.taskDir, r.msg)
	if code != 0 || !strings.Contains(out, "send: landed") || !strings.Contains(out, "hm-") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if want := []string{"-p personal session send --queue --json --message-file - sess-1"}; !slices.Equal(r.sends(), want) {
		t.Errorf("calls %v, want %v", r.sends(), want)
	}
	if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
		t.Errorf("sent %q", got)
	}
	if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != testkit.Read(t, r.msg) {
		t.Errorf("mail text %q", got)
	}
	row := r.onlyRow()
	if row.Kind != "message" || row.File != r.msg || row.Head != r.headSHA || row.StatusAt == "" || row.Result != "landed" || !strings.HasPrefix(row.SendID, "hm-") {
		t.Errorf("row %+v", row)
	}
	// A second send adds a row and keeps the first.
	if code, out, errOut := r.send(r.taskDir, r.msg); code != 0 {
		t.Fatalf("second send exit %d: %q %q", code, out, errOut)
	}
	if rows := r.rows(); len(rows) != 2 || rows[0] != row {
		t.Errorf("rows %+v", rows)
	}
}

// summaryRe is the whole status summary, field by field; it fits a rig with at most one commit and a clean tree.
var summaryRe = regexp.MustCompile(`^send: status of SD-1:\nsession: .*\nstate: .*\noutput: .*\ncommits: .*\ndirty: .*\nreport: .*\nfix-rounds: .*\ncontext: .*\n`)

// afterSummary is everything stdout holds after the summary, which must come first.
func afterSummary(t *testing.T, out string) string {
	t.Helper()
	head := summaryRe.FindString(out)
	if head == "" {
		t.Fatalf("stdout does not start with the status summary: %q", out)
	}
	return out[len(head):]
}

func (r *sendRig) statusHead() string {
	r.t.Helper()
	var rec executor.TaskStatusRecord
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.taskDir, "status.json"))), &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec.Head
}

// reported writes stop-check.json as an accepted claim at the branch head of this moment.
func (r *sendRig) reported() {
	r.t.Helper()
	testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"ok":true,"tree":%q,"head":%q}`, r.worktree, r.headSHA))
}

func TestSendLooksByItself(t *testing.T) {
	cases := map[string]func(r *sendRig){
		"nothing seen yet":       func(r *sendRig) {},
		"unreadable status.json": func(r *sendRig) { testkit.Write(r.t, filepath.Join(r.taskDir, "status.json"), "{") },
		"unknown head seen": func(r *sendRig) {
			testkit.Write(r.t, filepath.Join(r.taskDir, "status.json"), `{"head":"unknown"}`)
		},
		"old status, same head": func(r *sendRig) { r.looked(10 * time.Minute) },
		"report newer than the last look": func(r *sendRig) {
			r.looked(10 * time.Minute)
			r.commitInWorktree("round.txt", "a\n", "round")
			r.reported()
		},
		"looked after the report": func(r *sendRig) {
			r.reported()
			r.commitInWorktree("round.txt", "a\n", "round")
			r.looked(0)
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			arrange(r)
			code, out, errOut := r.send(r.taskDir, r.msg)
			if code != 0 {
				t.Fatalf("exit %d: %q %q", code, out, errOut)
			}
			if rest := afterSummary(t, out); !strings.HasPrefix(rest, "send: landed (session sess-1, send_id hm-") {
				t.Errorf("after the summary: %q", rest)
			}
			if got := r.statusHead(); got != r.headSHA {
				t.Errorf("status.json head %s, want %s", got, r.headSHA)
			}
			row := r.onlyRow()
			at, err := time.Parse(time.RFC3339, row.StatusAt)
			if row.Head != r.headSHA || err != nil || time.Since(at) > time.Minute {
				t.Errorf("row %+v", row)
			}
		})
	}
}

func TestSendRefusesAnUnseenCommit(t *testing.T) {
	for name, see := range map[string]func(r *sendRig){
		"look and report": func(r *sendRig) { r.looked(0); r.reported() },
		"look only":       func(r *sendRig) { r.looked(0) },
		"report only":     func(r *sendRig) { r.reported() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			see(r)
			seen := r.headSHA
			r.commitInWorktree("round3.txt", "done\n", "round 3")
			code, out, errOut := r.send(r.taskDir, r.msg)
			want := fmt.Sprintf("horde: send refused: the executor committed since its last report and your last look (%.7s -> %.7s); the status above is fresh, read it and send again, or --anyway\n", seen, r.headSHA)
			if code != 1 || errOut != want || !strings.HasPrefix(out, "send: status of SD-1:\n") || len(r.sends()) != 0 {
				t.Fatalf("exit %d: %q %q %v", code, out, errOut, r.sends())
			}
			if row := r.onlyRow(); row.Head != r.headSHA || row.StatusAt == "" || !strings.HasPrefix(row.Result, "refused: ") {
				t.Errorf("row %+v", row)
			}
			if got := r.statusHead(); got != r.headSHA {
				t.Errorf("status.json head %s, want %s", got, r.headSHA)
			}
			if code, out, errOut := r.send(r.taskDir, r.msg); code != 0 {
				t.Fatalf("second send: exit %d: %q %q", code, out, errOut)
			}
		})
	}
}

// Only a fix round waits for the lead to read a moved head: a note goes in the same call, and so does a round sent with
// --anyway (t:#310).
func TestSendOverAnUnseenCommit(t *testing.T) {
	for name, anyway := range map[string]bool{"a note": false, "a fix round with --anyway": true} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			r.looked(0)
			seen := r.headSHA
			r.commitInWorktree("round3.txt", "done\n", "round 3")
			args := []string{r.taskDir, r.msg}
			if anyway {
				args = append([]string{"--anyway"}, args...)
			} else {
				args[1] = filepath.Join(t.TempDir(), "note.md")
				testkit.Write(t, args[1], "one more thing\n")
			}
			code, out, errOut := r.send(args...)
			note := fmt.Sprintf("send: note: the executor committed since your last look (%.7s -> %.7s)\n", seen, r.headSHA)
			if code != 0 || errOut != "" || !strings.HasPrefix(out, "send: status of SD-1:\n") || !strings.Contains(out, note) || len(r.sends()) != 1 {
				t.Fatalf("exit %d: %q %q %v", code, out, errOut, r.sends())
			}
			if row := r.onlyRow(); row.Kind != "message" || row.Result != "landed" || row.Head != r.headSHA || row.StatusAt == "" {
				t.Errorf("row %+v", row)
			}
			if got := r.statusHead(); got != r.headSHA {
				t.Errorf("status.json head %s, want %s", got, r.headSHA)
			}
		})
	}
}

// A note over a moved head is still refused for a session that is not live, and the baseline stays.
func TestSendNoteOverAnUnseenCommitToADeadSession(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	seen := r.headSHA
	r.commitInWorktree("round3.txt", "done\n", "round 3")
	r.session("claude", "error", "live")
	note := filepath.Join(t.TempDir(), "note.md")
	testkit.Write(t, note, "one more thing\n")
	code, out, errOut := r.send(r.taskDir, note)
	if code != 1 || !strings.Contains(errOut, "is not live") || len(r.sends()) != 0 || r.statusHead() != seen || strings.Contains(out, "send: note:") {
		t.Fatalf("exit %d: %q %q %v", code, out, errOut, r.sends())
	}
}

// agent-deck's cached or stale status is not the answer, tmux is: a live session behind one is sent to.
func TestSendLiveBehindAnOldStatus(t *testing.T) {
	for _, source := range []string{"cached", "stale"} {
		r := newSendRig(t, "claude")
		r.session("claude", "stopped", source)
		if code, out, errOut := r.send(r.taskDir, r.msg); code != 0 || len(r.sends()) != 1 {
			t.Errorf("%s: exit %d: %q %q", source, code, out, errOut)
		}
	}
}

func TestSendDeadSessionWritesNoStatus(t *testing.T) {
	r := newSendRig(t, "claude")
	r.session("claude", "stopped", "live")
	code, _, errOut := r.send(r.taskDir, r.msg)
	if _, err := os.Stat(filepath.Join(r.taskDir, "status.json")); code != 1 || !os.IsNotExist(err) {
		t.Fatalf("exit %d, status.json %v: %q", code, err, errOut)
	}
	if row := r.onlyRow(); row.Head != r.headSHA || row.StatusAt == "" {
		t.Errorf("row %+v", row)
	}
}

// The executor tree need not be a listed worktree: the head after a switch must come from where the first one did.
func TestSendSwitchComparesOneHeadSource(t *testing.T) {
	r := newSendRig(t, "claude")
	clone := filepath.Join(t.TempDir(), "clone")
	testkit.Git(t, r.mainDir, "clone", "-q", "-b", "feature/task/SD-1", r.mainDir, clone)
	testkit.Git(t, clone, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "ahead")
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"tree":%q}`, clone))
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"SD-1","path":%q,"profile":"personal"}]`, clone))
	if code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound)); code != 0 {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
}

// The summary must say why the commits are unknown when the brief cannot be read.
func TestSendNamesAnUnreadableBrief(t *testing.T) {
	r := newSendRig(t, "claude")
	if err := os.Remove(filepath.Join(r.taskDir, "brief.md")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := r.send(r.taskDir, r.msg)
	if code != 0 || !strings.Contains(afterSummary(t, out), "send: landed") ||
		!strings.Contains(out, "\ncommits: unknown: open ") || !strings.Contains(out, "brief.md: no such file") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
}

func TestStatusSaysWhenItCannotWrite(t *testing.T) {
	r := newSendRig(t, "claude")
	if err := os.Mkdir(filepath.Join(r.taskDir, "status.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := run([]string{"status", r.taskDir}, &out, &errOut)
	if code != 0 || !strings.HasPrefix(errOut.String(), "horde: status.json not written: ") {
		t.Fatalf("exit %d: %q", code, errOut.String())
	}
}

func TestSendDeliveryNotProven(t *testing.T) {
	cases := map[string]struct{ delivery, want string }{
		"failed":            {`{"state":"failed","reason":"target not running"}`, "failed: target not running"},
		"uncertain":         {`{"state":"uncertain","reason":"no result"}`, "uncertain: no result"},
		"typed, settled":    {`{"state":"typed","settled":true,"reason":"not seen"}`, "submitted: not seen"},
		"submitted settled": {`{"state":"submitted","settled":true}`, "submitted"},
		"still queued":      {`{"state":"queued"}`, "still submitted"},
		"no state":          {`{}`, "no state"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			r.looked(0)
			r.delivery(c.delivery)
			code, out, errOut := r.send(r.taskDir, r.msg)
			if code != 1 || afterSummary(t, out) != "" || !strings.Contains(errOut, c.want) {
				t.Fatalf("exit %d, want 1 and %q on stderr only: %q %q", code, c.want, out, errOut)
			}
			if n := len(r.sends()); n != 1 {
				t.Errorf("sent %d times", n)
			}
			if row := r.onlyRow(); !strings.HasPrefix(row.SendID, "hm-") || !strings.Contains(row.Result, c.want) {
				t.Errorf("row %+v", row)
			}
		})
	}
}

func TestSendWaitsForTheFinalState(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	// queued on the first two questions, then landed
	testkit.Executable(t, filepath.Join(r.bin, "agent-deck"), strings.Replace(testkit.Read(t, filepath.Join(r.bin, "agent-deck")),
		`"session send-status") cat "$FAKE/delivery.json" ;;`,
		`"session send-status") echo x >> "$FAKE/asked"; if [ "$(wc -l < "$FAKE/asked")" -lt 3 ]; then echo '{"state":"typed"}'; else cat "$FAKE/delivery.json"; fi ;;`, 1))
	executor.SendPollLimit = time.Minute
	if code, out, errOut := r.send(r.taskDir, r.msg); code != 0 || !strings.Contains(out, "send: landed") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
}

func TestSendRejectedAtOnce(t *testing.T) {
	t.Run("exit 1", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		r.answer(1, `{"success":false,"error":"target not running"}`)
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 1 || afterSummary(t, out) != "" || !strings.Contains(errOut, "target not running") {
			t.Fatalf("exit %d: %q %q", code, out, errOut)
		}
		if row := r.onlyRow(); !strings.Contains(row.Result, "target not running") {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("no send_id on launch.txt", func(t *testing.T) {
		r := newSendRig(t, "claude")
		tr := filepath.Join(r.fake, "transcript.jsonl")
		testkit.Write(t, tr, "")
		r.setTranscriptPath(tr)
		r.looked(0)
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), testkit.Read(t, r.msg))
		r.answer(0, `{}`)
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 1 || afterSummary(t, out) != "" || !strings.Contains(errOut, "no send_id") {
			t.Fatalf("exit %d: %q %q", code, out, errOut)
		}
		if row := r.onlyRow(); !strings.Contains(row.Result, "no send_id") {
			t.Errorf("row %+v", row)
		}
	})
}

func TestSendPause(t *testing.T) {
	for name, arrange := range map[string]func(r *sendRig){
		"no status": func(r *sendRig) {},
		"stale status and a newer commit": func(r *sendRig) {
			r.looked(time.Hour)
			r.commitInWorktree("x.txt", "x\n", "x")
		},
		// agent-deck, not horde, says whether a pause can reach the session.
		"session not live": func(r *sendRig) { r.session("claude", "stopped", "live") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			arrange(r)
			before, _ := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
			code, out, errOut := r.send("--pause", r.taskDir)
			if code != 0 {
				t.Fatalf("exit %d: %q %q", code, out, errOut)
			}
			after, _ := os.ReadFile(filepath.Join(r.taskDir, "status.json"))
			if !bytes.Equal(before, after) || strings.Contains(out, "status of") || strings.Contains(r.deckLog(), "session output") {
				t.Errorf("a pause collected a status: %q", out)
			}
			want := "Pause: finish the command you are running, then stop and report your state (last commit, what is done, what is left). Do not start new work until the lead answers."
			if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
				t.Errorf("sent %q", got)
			}
			if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != want {
				t.Errorf("mail text %q", got)
			}
			if n := len(r.sends()); n != 1 {
				t.Errorf("sent %d times", n)
			}
			if row := r.onlyRow(); row.Kind != "pause" || row.File != "" || row.Head != r.headSHA || row.Result != "landed" || !strings.HasPrefix(row.SendID, "hm-") {
				t.Errorf("row %+v", row)
			}
		})
	}
}

// A pause needs the session, not the head: an unreadable one does not hold it back.
func TestSendPauseWithUnknownHead(t *testing.T) {
	r := newSendRig(t, "claude")
	gone := filepath.Join(t.TempDir(), "gone")
	testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), fmt.Sprintf(`{"tree":%q}`, gone))
	testkit.Write(t, filepath.Join(r.fake, "all.json"), fmt.Sprintf(`[{"id":"sess-1","title":"SD-1","path":%q,"profile":"personal"}]`, gone))
	if code, out, errOut := r.send("--pause", r.taskDir); code != 0 {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if row := r.onlyRow(); row.Head != "" || row.Result != "landed" {
		t.Errorf("row %+v", row)
	}
}

func TestSendPauseWithoutSession(t *testing.T) {
	r := newSendRig(t, "claude")
	testkit.Write(t, filepath.Join(r.fake, "all.json"), "[]")
	code, _, errOut := r.send("--pause", r.taskDir)
	if code != 1 || !strings.Contains(errOut, "executor's session cannot be found") {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if row := r.onlyRow(); row.Kind != "pause" || !strings.HasPrefix(row.Result, "refused: ") {
		t.Errorf("row %+v", row)
	}
}

// agyPane gives the rig's Antigravity session a pane with text in its input box, and an agent-deck that fails every
// session send. At Enter the typed line is copied to sent.txt, its letter is read and agy records it.
func (r *sendRig) agyPane(text string) {
	r.t.Helper()
	cli := filepath.Join(filepath.Dir(r.fake), "home", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cli, 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.t.Setenv("HOME", filepath.Join(filepath.Dir(r.fake), "home"))
	testkit.AgySummariesDB(r.t, cli, nil)
	r.answer(1, `{"error":"session send must not be called for agy"}`)
	testkit.FakeAgyTmux(r.t, r.bin, r.fake, testkit.AgyPane(text, "repo │ main │ Gemini Helium (High) │ 0%q"))
	testkit.Write(r.t, filepath.Join(r.fake, "enter.sh"), `printf '%s' "$text" > "$d/sent.txt"
printf '%s' "$text" | { `+testkit.FakeMailMark("true")+`}
`+testkit.AgyRecord(cli, r.worktree, "conv-1"))
}

// An Antigravity send goes through tmux directly (never agent-deck session send): mail read proves letters,
// a draft in the box refuses without typing, and a line left standing after Enter is uncertain.
func TestSendAntigravity(t *testing.T) {
	t.Run("landed after mail read", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 0 || errOut != "" || !strings.Contains(afterSummary(t, out), "landed") {
			t.Fatalf("exit %d: out=%q err=%q", code, out, errOut)
		}
		if len(r.sends()) != 0 {
			t.Errorf("agent-deck session send must not be called: %v", r.sends())
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q", got)
		}
		if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != testkit.Read(t, r.msg) {
			t.Errorf("mail text %q", got)
		}
		if row := r.onlyRow(); !strings.HasPrefix(row.SendID, "hm-") || !strings.Contains(row.Result, "landed") {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("draft in box fails without typing", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("my draft")
		code, _, errOut := r.send(r.taskDir, r.msg)
		if code != 1 || !strings.Contains(errOut, "the input box holds text") || !strings.Contains(errOut, "horde mail ring hm-") {
			t.Fatalf("exit %d: err=%q", code, errOut)
		}
		if strings.Contains(testkit.Read(t, filepath.Join(r.fake, "tmux.log")), "send-keys") {
			t.Errorf("must not send any key while draft is in box")
		}
		if row := r.onlyRow(); !strings.HasPrefix(row.SendID, "hm-") || !strings.Contains(row.Result, "failed: the input box holds text") {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("still in box after Enter is uncertain", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		testkit.Write(t, filepath.Join(r.fake, "enter.sh"), "")
		testkit.Write(t, filepath.Join(r.fake, "keep"), "")
		old := deck.AgyTiming
		deck.AgyTiming.Render = 50 * time.Millisecond
		defer func() { deck.AgyTiming = old }()
		code, _, errOut := r.send(r.taskDir, r.msg)
		if code != 1 || !strings.Contains(errOut, "uncertain:") || !strings.Contains(errOut, "horde mail ring hm-") {
			t.Fatalf("exit %d: err=%q", code, errOut)
		}
		if row := r.onlyRow(); !strings.HasPrefix(row.SendID, "hm-") || !strings.Contains(row.Result, "uncertain:") {
			t.Errorf("row %+v", row)
		}
	})
}

// Antigravity may start a new conversation after a session restart; non-pause messages carry the task's launch line in front
// on ONE line (no newline) so the stop hook still knows the executor. Other tools, launch.txt itself, pauses, and missing launch.txt are unchanged.
func TestSendAntigravityPrefixesLaunchLine(t *testing.T) {
	t.Run("fix round", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		launch := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), launch+"\n")
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		roundText := testkit.Read(t, r.msg)
		wantPrefix := launch + " The task goes on; a message from the lead: horde mail hm-"
		got := testkit.Read(t, filepath.Join(r.fake, "sent.txt"))
		if !strings.HasPrefix(got, wantPrefix) || strings.Contains(got, "\n") {
			t.Errorf("sent %q, want one-line prefix %q", got, wantPrefix)
		}
		if m := hooks.LaunchRe.FindStringSubmatch(got); m == nil || m[1] != "SD-1" {
			t.Errorf("the stop hook does not know the executor by %q", got)
		}
		if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != roundText {
			t.Errorf("mail text %q, want %q", got, roundText)
		}
		if len(r.notifies()) != 0 {
			t.Errorf("fix round switched transition records on: %v", r.notifies())
		}
	})
	t.Run("launch line unchanged", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		launchLine := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), launchLine+"\n")
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); got != launchLine {
			t.Errorf("sent %q, want %q", got, launchLine)
		}
	})
	t.Run("without launch.txt", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q", got)
		}
		if got, want := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"), testkit.Read(t, r.msg); got != want {
			t.Errorf("mail text %q, want %q", got, want)
		}
	})
	t.Run("blank launch.txt", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.looked(0)
		r.agyPane("")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "  \n\t\n")
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q", got)
		}
		if got, want := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"), testkit.Read(t, r.msg); got != want {
			t.Errorf("mail text %q, want %q", got, want)
		}
	})
	t.Run("pause unchanged", func(t *testing.T) {
		r := newSendRig(t, "antigravity")
		r.agyPane("")
		launch := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), launch+"\n")
		code, out, errOut := r.send("--pause", r.taskDir)
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		want := "Pause: finish the command you are running, then stop and report your state (last commit, what is done, what is left). Do not start new work until the lead answers."
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q", got)
		}
		if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != want {
			t.Errorf("mail text %q, want %q", got, want)
		}
	})
	t.Run("claude unchanged", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		launch := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), launch+"\n")
		code, out, errOut := r.send(r.taskDir, r.msg)
		if code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q", got)
		}
		if got, want := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"), testkit.Read(t, r.msg); got != want {
			t.Errorf("mail text %q, want %q", got, want)
		}
	})
}

func TestSendUsage(t *testing.T) {
	for _, args := range [][]string{
		nil, {"task"}, {"--pause"}, {"--pause", "task", "file"}, {"--force", "task"}, {"task", "--pause"},
		{"--anyway", "--pause", "task"}, {"--anyway", "task", "note.md"},
		{"task", "-m"}, {"-m", "hi"}, {"-m", "hi", "task"},
		{"--pause", "task", "-m", "hi"}, {"task", "-m", "hi", "--pause"},
		{"--anyway", "task", "-m", "hi"}, {"task", "-m", "hi", "--anyway"},
		{"--keep-model", "task", "-m", "hi"}, {"task", "-m", "hi", "--keep-model"},
		{"task", "note.md", "-m", "hi"}, {"task", "-m", "hi", "note.md"},
		{"task", "-m", "a", "-m", "b"},
	} {
		var out, errOut bytes.Buffer
		if code := run(append([]string{"send"}, args...), &out, &errOut); code != 64 {
			t.Errorf("send %v: exit %d, want 64", args, code)
		}
	}
}

func TestSendMessageFlag(t *testing.T) {
	messageFiles := func(t *testing.T, dir string) []string {
		t.Helper()
		matches, err := filepath.Glob(filepath.Join(dir, "message-*.md"))
		if err != nil {
			t.Fatal(err)
		}
		return matches
	}

	t.Run("writes one file, sends its text and names it in the row", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		text := "short note for executor"
		code, out, errOut := r.send(r.taskDir, "-m", text)
		if code != 0 || !strings.Contains(out, "send: landed") {
			t.Fatalf("exit %d: %q %q", code, out, errOut)
		}
		files := messageFiles(t, r.taskDir)
		if len(files) != 1 {
			t.Fatalf("message files = %v, want 1", files)
		}
		base := filepath.Base(files[0])
		if matched := regexp.MustCompile(`^message-\d{8}T\d{6}Z\.md$`).MatchString(base); !matched {
			t.Errorf("filename %q does not match message-<UTC 20060102T150405Z>.md", base)
		}
		if got := testkit.Read(t, files[0]); got != text {
			t.Errorf("file content %q, want %q", got, text)
		}
		if got := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); !strings.HasPrefix(got, "horde mail hm-") {
			t.Errorf("sent %q, want ring line", got)
		}
		if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); got != text {
			t.Errorf("mail text %q, want %q", got, text)
		}
		row := r.onlyRow()
		if row.Kind != "message" || row.File != files[0] || row.Result != "landed" {
			t.Errorf("row %+v, want file %q", row, files[0])
		}
	})

	t.Run("two in the same second make two files", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		fixed := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
		oldNow := executor.SendNow
		executor.SendNow = func() time.Time { return fixed }
		t.Cleanup(func() { executor.SendNow = oldNow })
		if code, out, errOut := r.send(r.taskDir, "-m", "first"); code != 0 {
			t.Fatalf("first exit %d: %q %q", code, out, errOut)
		}
		if code, out, errOut := r.send(r.taskDir, "-m", "second"); code != 0 {
			t.Fatalf("second exit %d: %q %q", code, out, errOut)
		}
		rows := r.rows()
		if len(rows) != 2 {
			t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
		}
		if want := filepath.Join(r.taskDir, "message-20261223T120000Z.md"); rows[0].File != want {
			t.Errorf("first file = %q, want %q", rows[0].File, want)
		}
		if want := filepath.Join(r.taskDir, "message-20261223T120000Z-2.md"); rows[1].File != want {
			t.Errorf("second file = %q, want %q", rows[1].File, want)
		}
		if got := testkit.Read(t, rows[0].File); got != "first" {
			t.Errorf("first file = %q", got)
		}
		if got := testkit.Read(t, rows[1].File); got != "second" {
			t.Errorf("second file = %q", got)
		}
	})

	t.Run("text that looks like a flag is sent verbatim", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		for _, text := range []string{"-leading", "--keep-model", "--anyway", "--pause"} {
			if code, out, errOut := r.send(r.taskDir, "-m", text); code != 0 {
				t.Fatalf("%q: exit %d: %q %q", text, code, out, errOut)
			}
			rows := r.rows()
			last := rows[len(rows)-1]
			if got := testkit.Read(t, last.File); got != text {
				t.Errorf("%q: file = %q", text, got)
			}
		}
	})

	t.Run("blank refuses and writes nothing", func(t *testing.T) {
		for _, text := range []string{"", "   ", "\t\n"} {
			r := newSendRig(t, "claude")
			code, _, errOut := r.send(r.taskDir, "-m", text)
			if code != 1 || !strings.Contains(errOut, "empty") {
				t.Errorf("%q: exit %d, stderr %q", text, code, errOut)
			}
			if files := messageFiles(t, r.taskDir); len(files) != 0 {
				t.Errorf("%q: wrote message files %v", text, files)
			}
			if _, err := os.Stat(filepath.Join(r.taskDir, "sends.jsonl")); err == nil {
				t.Errorf("%q: wrote sends.jsonl", text)
			}
			if len(r.sends()) != 0 {
				t.Errorf("%q: reached agent-deck: %v", text, r.sends())
			}
		}
	})

	t.Run("refused send names the saved file", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.looked(0)
		r.session("claude", "stopped", "live")
		code, _, errOut := r.send(r.taskDir, "-m", "retry me")
		if code != 1 {
			t.Fatalf("exit %d, want 1: %q", code, errOut)
		}
		files := messageFiles(t, r.taskDir)
		if len(files) != 1 {
			t.Fatalf("message files = %v, want 1", files)
		}
		if !strings.Contains(errOut, "message saved to "+files[0]) {
			t.Errorf("stderr %q does not name saved file %q", errOut, files[0])
		}
		if row := r.onlyRow(); row.File != files[0] || !strings.HasPrefix(row.Result, "refused: ") {
			t.Errorf("row %+v, want file %q", row, files[0])
		}
	})

	t.Run("non-task dir without brief.md refuses and writes nothing", func(t *testing.T) {
		r := newSendRig(t, "claude")
		plain := t.TempDir()
		code, _, errOut := r.send(plain, "-m", "stray message")
		if code != 1 || !strings.Contains(errOut, "brief.md") {
			t.Errorf("exit %d, stderr %q, want refusal naming brief.md", code, errOut)
		}
		if files := messageFiles(t, plain); len(files) != 0 {
			t.Errorf("wrote message files in non-task dir: %v", files)
		}
		if _, err := os.Stat(filepath.Join(plain, "sends.jsonl")); err == nil {
			t.Errorf("wrote sends.jsonl in non-task dir")
		}
		if len(r.sends()) != 0 {
			t.Errorf("reached agent-deck: %v", r.sends())
		}
	})

	t.Run("forbidden pairs write nothing", func(t *testing.T) {
		for _, args := range [][]string{
			{"--pause", "-m", "hi"},
			{"--anyway", "-m", "hi"},
			{"--keep-model", "-m", "hi"},
		} {
			r := newSendRig(t, "claude")
			full := append([]string{args[0], r.taskDir}, args[1:]...)
			if code, _, _ := r.send(full...); code != 64 {
				t.Errorf("%v: exit %d, want 64", full, code)
			}
			if files := messageFiles(t, r.taskDir); len(files) != 0 {
				t.Errorf("%v: wrote message files %v", full, files)
			}
		}
	})
}

// fixRound writes a fix-round-<n>.md with body and returns its path.
func (r *sendRig) fixRound(n int, body string) string {
	r.t.Helper()
	p := filepath.Join(r.t.TempDir(), fmt.Sprintf("fix-round-%d.md", n))
	testkit.Write(r.t, p, body)
	if n >= 3 { // the lead's decision on the labels, required from round 3
		testkit.Write(r.t, filepath.Join(r.taskDir, fmt.Sprintf("decision-round-%d.md", n)), "decision\n")
	}
	return p
}

func (r *sendRig) deckLog() string { return testkit.Read(r.t, filepath.Join(r.fake, "deck.log")) }

const executionRound = "Fix round 2\n- [execution] the code got the stated decision wrong\n"

func TestSendEscalatesToOpus(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	log := r.deckLog()
	iCmd := strings.Index(log, "-p personal session command sess-1 /model opus --json --wait-idle 2m")
	iSet := strings.Index(log, "-p personal session set sess-1 model opus")
	iSend := strings.Index(log, "session send --queue")
	if iCmd < 0 || iSet < iCmd || iSend < iSet {
		t.Fatalf("want command, set, send in that order:\n%s", log)
	}
	rows := r.rows()
	if len(rows) != 2 || rows[0].Kind != "model" || rows[0].Model != "opus" || rows[0].Result != "switched" ||
		rows[0].File == "" || rows[1].Kind != "message" || rows[1].Result != "landed" {
		t.Fatalf("rows %+v", rows)
	}
}

// The model switch runs without the caller's AGENTDECK_PROFILE, like every send call (DECK-PROFILES).
func TestSendSwitchWithoutAgentdeckProfile(t *testing.T) {
	r := newSendRig(t, "claude")
	t.Setenv("AGENTDECK_PROFILE", "work")
	r.looked(0)
	if code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound)); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	log := r.deckLog()
	if !strings.Contains(log, "-p personal session command sess-1 /model opus") || strings.Contains(log, "ENV=") {
		t.Fatalf("an agent-deck call kept AGENTDECK_PROFILE or the switch is missing:\n%s", log)
	}
}

func TestSendSwitchOnce(t *testing.T) {
	r := newSendRig(t, "claude")
	for n := 2; n <= 3; n++ {
		r.looked(0)
		if code, out, errOut := r.send(r.taskDir, r.fixRound(n, executionRound)); code != 0 {
			t.Fatalf("exit %d: %s%s", code, out, errOut)
		}
	}
	if n := strings.Count(r.deckLog(), "session command"); n != 1 {
		t.Errorf("%d switches, want 1", n)
	}
}

func TestSendSwitchNotProven(t *testing.T) {
	cases := map[string]func(r *sendRig){
		"verdict not ok": func(r *sendRig) {
			testkit.Write(r.t, filepath.Join(r.fake, "command.json"), `{"ok":false,"error":"composer holds unsent text"}`)
		},
		"command fails": func(r *sendRig) {
			testkit.Write(r.t, filepath.Join(r.fake, "command.json"), "boom")
			testkit.Write(r.t, filepath.Join(r.fake, "command.exit"), "1")
		},
		"unreadable verdict": func(r *sendRig) { testkit.Write(r.t, filepath.Join(r.fake, "command.json"), "not json") },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, "claude")
			r.looked(0)
			arrange(r)
			code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
			if code != 1 || afterSummary(t, out) != "" {
				t.Fatalf("exit %d, out %q", code, out)
			}
			for _, want := range []string{"horde: send refused: model switch to opus not proven (", "); send again, or pass --keep-model to send on the current model"} {
				if !strings.Contains(errOut, want) {
					t.Errorf("stderr %q lacks %q", errOut, want)
				}
			}
			if calls := r.sends(); len(calls) != 0 {
				t.Errorf("the round was sent: %v", calls)
			}
			row := r.onlyRow()
			if row.Kind != "model" || row.Model != "opus" || !strings.HasPrefix(row.Result, "refused: ") {
				t.Errorf("row %+v", row)
			}
		})
	}
}

func TestSendSetFailureIsAWarning(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	testkit.Write(t, filepath.Join(r.fake, "set.exit"), "1")
	code, _, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
	if code != 0 || !strings.Contains(errOut, "warning") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	rows := r.rows()
	if len(rows) != 2 || !strings.HasPrefix(rows[0].Result, "switched; set failed: ") {
		t.Fatalf("rows %+v", rows)
	}
}

func TestSendNoSwitch(t *testing.T) {
	cases := map[string]struct {
		tool, model string
		n           int
		body        string
		args        []string
	}{
		"round 1":              {"claude", "sonnet", 1, executionRound, nil},
		"no execution finding": {"claude", "sonnet", 2, "- [fix] a thing\n- [brief] [execution] inside\n", nil},
		"not sonnet":           {"claude", "opus", 2, executionRound, nil},
		"kimi":                 {"claude", "k3-256k", 2, executionRound, nil},
		"not claude":           {"antigravity", "sonnet", 2, executionRound, nil},
		"keep model":           {"claude", "sonnet", 2, executionRound, []string{"--keep-model"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t, c.tool)
			r.looked(0)
			b, _ := json.Marshal([]map[string]string{{"id": "sess-1", "tool": c.tool, "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": c.model}})
			testkit.Write(t, filepath.Join(r.fake, "profile.json"), string(b))
			if c.tool == "antigravity" {
				r.agyPane("")
			}
			args := append(slices.Clone(c.args), r.taskDir, r.fixRound(c.n, c.body))
			if code, out, errOut := r.send(args...); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out, errOut)
			}
			if strings.Contains(r.deckLog(), "session command") || strings.Contains(r.deckLog(), "session set") {
				t.Errorf("switched:\n%s", r.deckLog())
			}
			if row := r.onlyRow(); row.Kind != "message" || row.Model != "" {
				t.Errorf("row %+v", row)
			}
		})
	}
}

func TestSendKeepModelNeedsFixRound(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	if code, _, _ := r.send("--keep-model", r.taskDir, filepath.Join(t.TempDir(), "notes.md")); code != 64 {
		t.Errorf("a non fix-round file: exit %d, want 64", code)
	}
	if code, _, _ := r.send("--keep-model", "--pause", r.taskDir); code != 64 {
		t.Errorf("--pause: exit %d, want 64", code)
	}
}

// Live: HORDE_LIVE_SESSION=<id of a sonnet claude session> runs the whole path against the real agent-deck.
func TestLiveEscalation(t *testing.T) {
	id := os.Getenv("HORDE_LIVE_SESSION")
	if id == "" {
		t.Skip("HORDE_LIVE_SESSION not set")
	}
	real, err := exec.LookPath("agent-deck") // before the rig puts its fake first on PATH
	if err != nil {
		t.Fatal(err)
	}
	// testkit.Setup and the rig isolate HOME, CLAUDE_CONFIG_DIR, the XDG dirs, git and HORDE_HOME and put a fake tmux
	// on PATH; the real agent-deck runs with the environment as the test run found it, nothing else.
	realEnv, hasHome := "", false
	for _, kv := range testkit.RealEnv {
		hasHome = hasHome || strings.HasPrefix(kv, "HOME=") && kv != "HOME="
		realEnv += " " + shQuote(kv)
	}
	if !hasHome {
		t.Fatal("HOME was unset or empty when the tests started; the real agent-deck needs it")
	}
	r := newSendRig(t, "claude")
	r.looked(0)
	bin := t.TempDir()
	// Only the session lookup is faked; the list row, the switch, the persist and the send are the real agent-deck.
	shim := `#!/bin/sh
case "$*" in *"list --json -all") cat "$FAKE/all.json"; exit 0 ;; esac
exec env -i` + realEnv + ` ` + shQuote(real) + ` "$@"
`
	testkit.Write(t, filepath.Join(bin, "agent-deck"), shim)
	if err := os.Chmod(filepath.Join(bin, "agent-deck"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	b, _ := json.Marshal([]map[string]string{{"id": id, "title": "SD-1", "path": r.worktree, "profile": "personal"}})
	testkit.Write(t, filepath.Join(r.fake, "all.json"), string(b))
	executor.SendPollEvery, executor.SendPollLimit = time.Second, 3*time.Minute
	code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
	t.Logf("exit %d, stdout: %q, stderr: %q", code, out, errOut)
	for _, row := range r.rows() {
		t.Logf("row: %+v", row)
	}
	if code != 0 || r.rows()[0].Result != "switched" {
		t.Fatal("not switched and sent")
	}
}

// An agent-deck notice on stderr beside an ok verdict must not spoil the verdict.
func TestSendSwitchIgnoresStderr(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	testkit.Write(t, filepath.Join(r.fake, "command.err"), "notice: update available\n")
	code, out, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	if rows := r.rows(); len(rows) != 2 || rows[0].Result != "switched" {
		t.Fatalf("rows %+v", rows)
	}
}

// A commit that lands while the switch runs: no round, a refused message row, and the next send does not switch again.
func TestSendHeadMovesDuringSwitch(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	script := fmt.Sprintf("#!/bin/sh\nset -e\ngit -C %s -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m during-switch\n", r.worktree)
	testkit.Write(t, filepath.Join(r.fake, "on-command"), script)
	if err := os.Chmod(filepath.Join(r.fake, "on-command"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := r.send(r.taskDir, r.fixRound(2, executionRound))
	want := "horde: send refused: a commit landed during the model switch; the status above is fresh, read it and send again, or --anyway"
	if code != 1 || strings.TrimSpace(errOut) != want {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	moved := strings.TrimSpace(testkit.Git(t, r.worktree, "rev-parse", "HEAD"))
	if got := r.statusHead(); got != moved {
		t.Errorf("status.json head %s, want %s", got, moved)
	}
	if calls := r.sends(); len(calls) != 0 {
		t.Errorf("the round was sent: %v", calls)
	}
	rows := r.rows()
	if len(rows) != 2 || rows[0].Kind != "model" || rows[0].Result != "switched" || rows[1].Kind != "message" ||
		!strings.HasPrefix(rows[1].Result, "refused: a commit landed during the model switch") || rows[1].Head != moved {
		t.Fatalf("rows %+v", rows)
	}
	if err := os.Remove(filepath.Join(r.fake, "on-command")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := r.send(r.taskDir, r.fixRound(3, executionRound)); code != 0 {
		t.Fatalf("second send: exit %d: %s%s", code, out, errOut)
	}
	if n := strings.Count(r.deckLog(), "session command"); n != 1 {
		t.Errorf("%d switches, want 1", n)
	}
}

func TestSendAnywayHeadMovesDuringSwitch(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	testkit.Executable(t, filepath.Join(r.fake, "on-command"), fmt.Sprintf("#!/bin/sh\nset -e\ngit -C %s -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m during-switch\n", r.worktree))
	code, out, errOut := r.send("--anyway", r.taskDir, r.fixRound(2, executionRound))
	moved := strings.TrimSpace(testkit.Git(t, r.worktree, "rev-parse", "HEAD"))
	if code != 0 || errOut != "" || !strings.Contains(out, "send: note: the executor committed since your last look (") || len(r.sends()) != 1 {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if rows := r.rows(); len(rows) != 2 || rows[1].Head != moved || r.statusHead() != moved {
		t.Fatalf("rows %+v", rows)
	}
}

func TestSendThirdRoundNeedsDecisionNote(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	round3 := filepath.Join(t.TempDir(), "fix-round-3.md")
	testkit.Write(t, round3, "- [fix] again\n")
	code, _, errOut := r.send(r.taskDir, round3)
	if code != 1 || !strings.Contains(errOut, "decision-round-3.md") || len(r.sends()) != 0 {
		t.Fatalf("%d %s %v", code, errOut, r.sends())
	}
	if row := r.onlyRow(); !strings.HasPrefix(row.Result, "refused: ") {
		t.Errorf("%+v", row)
	}
	testkit.Write(t, filepath.Join(r.taskDir, "decision-round-3.md"), "mostly [brief]: rewrite the brief\n")
	if code, _, errOut := r.send(r.taskDir, round3); code != 0 || len(r.sends()) != 1 {
		t.Errorf("%d %s %v", code, errOut, r.sends())
	}
}

func TestSendSecondRoundNeedsNoNote(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	round2 := filepath.Join(t.TempDir(), "fix-round-2.md")
	testkit.Write(t, round2, "- [fix] again\n")
	if code, _, errOut := r.send(r.taskDir, round2, "--keep-model"); code != 0 {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestSendKeepModelStillNeedsDecisionNote(t *testing.T) {
	r := newSendRig(t, "claude")
	r.looked(0)
	round3 := filepath.Join(t.TempDir(), "fix-round-3.md")
	testkit.Write(t, round3, "- [execution] x\n")
	if code, _, errOut := r.send(r.taskDir, round3, "--keep-model"); code != 1 || !strings.Contains(errOut, "decision-round-3.md") || len(r.sends()) != 0 {
		t.Errorf("%d %s", code, errOut)
	}
	if code, _, errOut := r.send(r.taskDir, round3); code != 1 || !strings.Contains(errOut, "decision-round-3.md") || strings.Contains(r.deckLogOrEmpty(), "session command") {
		t.Errorf("auto-switch path: %d %s", code, errOut)
	}
}

func (r *sendRig) deckLogOrEmpty() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	return string(b)
}

// shQuote quotes s as one sh word.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// notifies are the "session set-transition-notify" calls the fake agent-deck saw.
func (r *sendRig) notifies() []string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "deck.log"))
	var calls []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "set-transition-notify") {
			calls = append(calls, line)
		}
	}
	return calls
}

func (r *sendRig) setTranscriptPath(path string) {
	r.t.Helper()
	var rows []map[string]string
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.fake, "profile.json"))), &rows); err != nil {
		r.t.Fatal(err)
	}
	rows[0]["transcript_path"] = path
	b, _ := json.Marshal(rows)
	testkit.Write(r.t, filepath.Join(r.fake, "profile.json"), string(b))
}

func (r *sendRig) emptyTranscript() {
	r.t.Helper()
	tr := filepath.Join(r.fake, "transcript.jsonl")
	testkit.Write(r.t, tr, "")
	r.setTranscriptPath(tr)
}

// horde launch starts every executor with -no-transition-notify: a proven delivery of the task line (launch.txt)
// switches its transition records on (except for antigravity, whose working state agent-deck misreads as waiting);
// any other file or an unproven delivery leaves them as they are.
func TestSendLaunchLineSwitchesTransitionRecordsOn(t *testing.T) {
	on := []string{"-p personal session set-transition-notify sess-1 on"}
	for _, c := range []struct {
		tool string
		want []string
	}{
		{"claude", on},
		{"antigravity", nil},
	} {
		t.Run(c.tool, func(t *testing.T) {
			r := newSendRig(t, c.tool)
			if c.tool == "antigravity" {
				r.agyPane("")
			} else {
				r.emptyTranscript()
			}
			launch := filepath.Join(r.taskDir, "launch.txt")
			testkit.Write(t, launch, "Task SD-1: implement. Brief: "+filepath.Join(r.taskDir, "brief.md")+"\n")
			r.looked(0)
			if code, out, errOut := r.send(r.taskDir, r.msg); code != 0 || len(r.notifies()) != 0 {
				t.Fatalf("fix round: exit %d, notifies %q: %q %q", code, r.notifies(), out, errOut)
			}
			if code, out, errOut := r.send(r.taskDir, "launch.txt"); code != 0 || !slices.Equal(r.notifies(), c.want) {
				t.Fatalf("launch.txt: exit %d, notifies %q, want %q: %q %q", code, r.notifies(), c.want, out, errOut)
			}
		})
	}
	t.Run("a copy elsewhere", func(t *testing.T) { // the task line is the text, not the path
		r := newSendRig(t, "claude")
		r.emptyTranscript()
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		cp := filepath.Join(t.TempDir(), "line.txt")
		testkit.Write(t, cp, "Task SD-1: implement.")
		r.looked(0)
		if code, out, errOut := r.send(r.taskDir, cp); code != 0 || !slices.Equal(r.notifies(), on) {
			t.Fatalf("exit %d, notifies %q: %q %q", code, r.notifies(), out, errOut)
		}
	})
	t.Run("unproven", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.emptyTranscript()
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		r.looked(0)
		r.delivery(`{"state":"failed","reason":"target not running"}`)
		if code, _, _ := r.send(r.taskDir, "launch.txt"); code != 1 || len(r.notifies()) != 0 {
			t.Fatalf("exit %d, notifies %q", code, r.notifies())
		}
	})
	t.Run("switch-on fails", func(t *testing.T) {
		r := newSendRig(t, "claude")
		r.emptyTranscript()
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		testkit.Write(t, filepath.Join(r.fake, "notify.fail"), "")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		want := "send: warning: transition records stay off for SD-1: "
		cmd := "; run agent-deck -p personal session set-transition-notify sess-1 on\n"
		if code != 0 || !strings.Contains(out, "send: landed") || !strings.Contains(errOut, want) || !strings.Contains(errOut, cmd) {
			t.Fatalf("exit %d: %q %q", code, out, errOut)
		}
	})
}

func TestSendLaunchChecksTranscriptFirst(t *testing.T) {
	on := []string{"-p personal session set-transition-notify sess-1 on"}
	setTranscript := func(r *sendRig, path, claudeID string) {
		row := map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "model": "sonnet"}
		if path != "" {
			row["transcript_path"] = path
		}
		allRow := map[string]string{"id": "sess-1", "title": "SD-1", "path": r.worktree, "profile": "personal"}
		if claudeID != "" {
			allRow["claude_session_id"] = claudeID
			row["claude_session_id"] = claudeID
		}
		bp, _ := json.Marshal([]map[string]string{row})
		ba, _ := json.Marshal([]map[string]string{allRow})
		testkit.Write(t, filepath.Join(r.fake, "profile.json"), string(bp))
		testkit.Write(t, filepath.Join(r.fake, "all.json"), string(ba))
	}
	t.Run("line already in transcript sends nothing and turns notify on", func(t *testing.T) {
		r := newSendRig(t, "claude")
		tr := filepath.Join(t.TempDir(), "t.jsonl")
		line := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), line+"\n")
		testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"`+line+`"}}`+"\n")
		setTranscript(r, tr, "")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 0 || !strings.Contains(out, "send: delivered: the line stands in the transcript already") {
			t.Fatalf("exit %d: %q %q", code, out, errOut)
		}
		if len(r.sends()) != 0 {
			t.Errorf("sent although line already in transcript: %q", r.sends())
		}
		if !slices.Equal(r.notifies(), on) {
			t.Errorf("notifies %q, want %q", r.notifies(), on)
		}
		if row := r.onlyRow(); !row.Proven() || row.Result != "delivered: the line stands in the transcript already" {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("unknown transcript refuses without sending", func(t *testing.T) {
		r := newSendRig(t, "claude")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		setTranscript(r, "", "")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "transcript") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
		if len(r.notifies()) != 0 {
			t.Errorf("notifies %q, want none", r.notifies())
		}
	})
	t.Run("unreadable transcript refuses without sending", func(t *testing.T) {
		r := newSendRig(t, "claude")
		trDir := t.TempDir()
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		setTranscript(r, trDir, "")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "transcript") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
	})
	t.Run("line missing sends as today", func(t *testing.T) {
		r := newSendRig(t, "claude")
		tr := filepath.Join(t.TempDir(), "t.jsonl")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"other"}}`+"\n")
		setTranscript(r, tr, "")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 0 || len(r.sends()) == 0 || !strings.Contains(out, "send: landed") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
		if !slices.Equal(r.notifies(), on) {
			t.Errorf("notifies %q, want %q", r.notifies(), on)
		}
	})
	t.Run("empty tool still checks transcript", func(t *testing.T) {
		r := newSendRig(t, "")
		tr := filepath.Join(t.TempDir(), "t.jsonl")
		line := "Task SD-1: implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), line+"\n")
		testkit.Write(t, tr, `{"type":"user","isSidechain":false,"message":{"role":"user","content":"`+line+`"}}`+"\n")
		row := map[string]string{"id": "sess-1", "tool": "", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "transcript_path": tr}
		bp, _ := json.Marshal([]map[string]string{row})
		testkit.Write(t, filepath.Join(r.fake, "profile.json"), string(bp))
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 0 || len(r.sends()) != 0 || !strings.Contains(out, "send: delivered: the line stands in the transcript already") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
	})
	t.Run("custom tool with claude launch.json checks transcript", func(t *testing.T) {
		r := newSendRig(t, "kimi-custom")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.json"), `{"harness":"kimi"}`)
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "transcript") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
	})
	t.Run("missing named transcript path refuses without sending", func(t *testing.T) {
		r := newSendRig(t, "claude")
		missing := filepath.Join(t.TempDir(), "does-not-exist.jsonl")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		setTranscript(r, missing, "")
		r.looked(0)
		mainDir, _ := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir))))
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "transcript cannot be found") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
		for _, w := range []string{"horde status " + r.taskDir, "agent-deck -p personal session stop sess-1", "agent-deck -p personal remove sess-1", "git -C " + mainDir + " worktree remove " + r.worktree, "launch again"} {
			if !strings.Contains(errOut, w) {
				t.Errorf("stderr lacks %q:\n%s", w, errOut)
			}
		}
		if len(r.notifies()) != 0 {
			t.Errorf("notifies %q, want none", r.notifies())
		}
	})
	t.Run("claude id with no transcript file refuses without sending", func(t *testing.T) {
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		t.Setenv("HORDE_BECK_REPO", "/some/repo")
		r := newSendRig(t, "claude")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		setTranscript(r, "", "cid-missing")
		r.looked(0)
		mainDir, _ := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(filepath.Dir(r.taskDir))))
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "transcript cannot be found") || !strings.Contains(errOut, "cid-missing") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
		for _, w := range []string{"agent-deck -p personal session stop sess-1", "agent-deck -p personal remove sess-1", "git -C " + mainDir + " worktree remove " + r.worktree + " (a dispatcher cannot run this: ask the owner to run it)", "launch again"} {
			if !strings.Contains(errOut, w) {
				t.Errorf("stderr lacks %q:\n%s", w, errOut)
			}
		}
		if len(r.notifies()) != 0 {
			t.Errorf("notifies %q, want none", r.notifies())
		}
	})
	t.Run("custom tool with corrupt launch.json refuses without sending", func(t *testing.T) {
		r := newSendRig(t, "kimi-custom")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
		testkit.Write(t, filepath.Join(r.taskDir, "launch.json"), "{not json")
		r.looked(0)
		code, out, errOut := r.send(r.taskDir, "launch.txt")
		if code != 1 || len(r.sends()) != 0 || !strings.Contains(errOut, "cannot parse launch.json") {
			t.Fatalf("exit %d, sends %q: %q %q", code, r.sends(), out, errOut)
		}
	})
}

func TestSendWayOutUsesHordeStatusInsteadOfSessionOutput(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv(beckRepoEnv, "/some/repo")
	r := newSendRig(t, "claude")
	testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), "Task SD-1: implement.\n")
	row := map[string]string{"id": "sess-1", "tool": "claude", "status": "waiting", "status_source": "live", "tmux_session": "tm-1", "claude_session_id": "cid-missing"}
	bp, _ := json.Marshal([]map[string]string{row})
	testkit.Write(t, filepath.Join(r.fake, "profile.json"), string(bp))
	r.looked(0)
	code, _, errOut := r.send(r.taskDir, "launch.txt")
	if code != 1 || !strings.Contains(errOut, "horde status "+r.taskDir) || strings.Contains(errOut, "session output") {
		t.Fatalf("exit %d: want horde status and no session output:\n%s", code, errOut)
	}
}
