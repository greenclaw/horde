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

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

const agyExecBorder = "────────────────────────────────────────────────────────────────────────────────"

func agyLaunchRig(t *testing.T, substate string) (*menuRig, string, string, string) {
	t.Helper()
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	r := newMenuRigFor(t, "antigravity", "", substate, "")
	w, we, rw, re, ae := deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait
	pl, pe := AgyLaunchProofLimit, AgyLaunchProofEvery
	deck.AgyWaitLimit = 80 * time.Millisecond
	deck.AgyWaitEvery = 10 * time.Millisecond
	deck.AgyRenderWait = 60 * time.Millisecond
	deck.AgyRenderEvery = 10 * time.Millisecond
	deck.AgyAfterEnterWait = 0
	AgyLaunchProofLimit = 180 * time.Millisecond
	AgyLaunchProofEvery = 15 * time.Millisecond
	t.Cleanup(func() {
		deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait = w, we, rw, re, ae
		AgyLaunchProofLimit, AgyLaunchProofEvery = pl, pe
	})

	home := filepath.Join(filepath.Dir(r.fake), "home")
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(cli, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	// Point agent-deck profile list/list/session send: session send always fails!
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`; else cat "$FAKE/profile.json"; fi ;;
"session show") echo '{"id":"sess-1","tool":"antigravity","model":""}' ;;
"session send") echo "session send failed" >&2; exit 1 ;;
*) exit 2 ;;
esac
`)
	pane := "\x1b[90m" + agyExecBorder + "\x1b[39m\n\x1b[94m>\x1b[39m\n\x1b[90m" + agyExecBorder + "\x1b[39m\nrepo │ main │ Gemini Helium (High) │ 0%q\n"
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), pane)
	testkit.Executable(t, filepath.Join(bin, "tmux"), `#!/bin/sh
if [ "$1" = -u ]; then shift; fi
printf '%s\n' "$*" >> "$FAKE/tmux.log"
case "$1" in
display-message) echo 0 ;;
capture-pane) cat "$FAKE/pane.txt" ;;
send-keys)
	shift
	is_lit=0
	if [ "$1" = -l ]; then is_lit=1; shift; fi
	if [ "$1" = -t ]; then shift 2; fi
	if [ "$1" = -- ]; then shift; fi
	if [ "$is_lit" = 1 ]; then
		printf '%s\n' "$1" > "$FAKE/typed.txt"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m %s\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyExecBorder+`" "$1" "`+agyExecBorder+`" > "$FAKE/pane.txt"
		exit 0
	fi
	if [ "$1" = Enter ]; then
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m\n\033[90m%s\033[39m\nrepo │ main │ Gemini Helium (High) │ 0%%q\n' "`+agyExecBorder+`" "`+agyExecBorder+`" > "$FAKE/pane.txt"
		if [ -f "$FAKE/on-enter.sh" ]; then sh "$FAKE/on-enter.sh"; fi
		exit 0
	fi
	exit 2
	;;
*) exit 2 ;;
esac
`)
	var all []struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.fake, "all.json"))), &all)
	wt := ""
	if len(all) > 0 {
		wt = all[0].Path
	}
	launchLine := "Task " + filepath.Base(r.taskDir) + ": implement. Brief: " + filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, filepath.Join(r.taskDir, "launch.txt"), launchLine+"\n")
	return r, cli, wt, launchLine
}

func writeAgyTranscript(t *testing.T, cli, convID string, msgs ...struct {
	step int
	text string
}) {
	t.Helper()
	logDir := filepath.Join(cli, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, m := range msgs {
		row := map[string]any{
			"step_index": m.step,
			"source":     "USER_EXPLICIT",
			"type":       "USER_INPUT",
			"status":     "DONE",
			"created_at": time.Now().UTC().Format(time.RFC3339),
			"content":    "<USER_REQUEST>\n" + m.text + "\n</USER_REQUEST>",
		}
		raw, _ := json.Marshal(row)
		b.Write(raw)
		b.WriteByte('\n')
	}
	testkit.Write(t, filepath.Join(logDir, "transcript.jsonl"), b.String())
}

func TestAgyLaunchOldConversationDoesNotProve(t *testing.T) {
	r, cli, wt, launchLine := agyLaunchRig(t, "")
	testkit.AgySummariesDB(t, cli, [][4]string{{"conv-old", "0", "[\"file://" + wt + "\"]", "old"}})
	writeAgyTranscript(t, cli, "conv-old", struct {
		step int
		text string
	}{0, launchLine})
	code, errOut := r.send(r.taskDir, "launch.txt")
	if code != 1 || !strings.Contains(errOut, "not proven") {
		t.Fatalf("old conversation must not prove launch: code=%d err=%q", code, errOut)
	}
}

func TestAgyLaunchLostLineDoesNotProve(t *testing.T) {
	r, cli, _, _ := agyLaunchRig(t, "")
	testkit.AgySummariesDB(t, cli, nil)
	code, errOut := r.send(r.taskDir, "launch.txt")
	if code != 1 || !strings.Contains(errOut, "not proven") {
		t.Fatalf("lost launch line must not prove: code=%d err=%q", code, errOut)
	}
}

func TestAgyLaunchNewConversationProves(t *testing.T) {
	r, cli, wt, launchLine := agyLaunchRig(t, "")
	testkit.AgySummariesDB(t, cli, [][4]string{{"conv-old", "0", "[\"file://" + wt + "\"]", "old"}})
	writeAgyTranscript(t, cli, "conv-old", struct {
		step int
		text string
	}{0, "unrelated"})
	// After Enter, simulate agy writing a new conversation containing the launch line.
	newLogDir := filepath.Join(cli, "brain", "conv-new", ".system_generated", "logs")
	rowJSON, _ := json.Marshal(map[string]any{
		"step_index": 0,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n" + launchLine + "\n</USER_REQUEST>",
	})
	testkit.Executable(t, filepath.Join(r.fake, "on-enter.sh"), "#!/bin/sh\n"+
		"mkdir -p '"+newLogDir+"'\n"+
		"printf '%s\\n' '"+string(rowJSON)+"' > '"+filepath.Join(newLogDir, "transcript.jsonl")+"'\n"+
		"sqlite3 '"+filepath.Join(cli, "conversation_summaries.db")+"' \"insert into conversation_summaries values ('conv-new','new','[\\\"file://"+wt+"\\\"]',0);\"\n")
	var out, errOut bytes.Buffer
	code := RunSend([]string{r.taskDir, "launch.txt"}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "delivered") {
		t.Fatalf("new conversation must prove launch: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestAgyLaunchNewUserMessageProves(t *testing.T) {
	r, cli, wt, launchLine := agyLaunchRig(t, "")
	testkit.AgySummariesDB(t, cli, [][4]string{{"conv-1", "0", "[\"file://" + wt + "\"]", "t"}})
	writeAgyTranscript(t, cli, "conv-1", struct {
		step int
		text string
	}{0, "earlier message"})
	rowJSON, _ := json.Marshal(map[string]any{
		"step_index": 5,
		"type":       "USER_INPUT",
		"content":    "<USER_REQUEST>\n" + launchLine + "\n</USER_REQUEST>",
	})
	tx := filepath.Join(cli, "brain", "conv-1", ".system_generated", "logs", "transcript.jsonl")
	testkit.Executable(t, filepath.Join(r.fake, "on-enter.sh"), "#!/bin/sh\n"+
		"printf '%s\\n' '"+string(rowJSON)+"' >> '"+tx+"'\n")
	var out, errOut bytes.Buffer
	code := RunSend([]string{r.taskDir, "launch.txt"}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "delivered") {
		t.Fatalf("new user message must prove launch: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestAgyInteractiveMenuStillRefused(t *testing.T) {
	r, _, _, _ := agyLaunchRig(t, "interactive-menu")
	code, errOut := r.send(r.taskDir, "launch.txt")
	if code != 1 || !strings.Contains(errOut, "waits on a prompt") {
		t.Fatalf("interactive-menu must still be refused: code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(r.fake, "tmux.log")); !os.IsNotExist(err) {
		t.Fatalf("must not touch tmux while substate is interactive-menu")
	}
}
