package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

// agyModelRig: the menu rig's task with an Antigravity session whose pane (pane.txt) is read by a fake tmux; a send
// copies pane-after.txt over it when that file exists, as agy redraws its status bar after /model.
func agyModelRig(t *testing.T, bar string) *menuRig {
	t.Helper()
	r := newMenuRigFor(t, "antigravity", "", "", "")
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then cat "$FAKE/all.json"; else cat "$FAKE/profile.json"; fi ;;
"session show") echo '{"id":"sess-1","tool":"antigravity","model":""}' ;;
"session send") cat >> "$FAKE/sent.txt"; [ -f "$FAKE/pane-after.txt" ] && cp "$FAKE/pane-after.txt" "$FAKE/pane.txt"; echo '{"delivery":"submitted"}' ;;
*) exit 2 ;;
esac
`)
	testkit.Executable(t, filepath.Join(bin, "tmux"), "#!/bin/sh\n[ \"$1\" = -u ] && shift\n[ \"$1\" = capture-pane ] && exec cat \"$FAKE/pane.txt\"\nexit 2\n")
	testkit.Executable(t, filepath.Join(bin, "agy"), "#!/bin/sh\n[ \"$1\" = models ] || exit 2\necho 'Fetching available models...'\nprintf 'gemini-4-neon-high\\tGemini 4 Neon (High)\\ngemini-pro-orchestrator-neon\\tOrchestrator (Neon)\\n'\n")
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), "> \n"+bar+"\n\n")
	limit, every := agyProofLimit, agyProofEvery
	agyProofLimit, agyProofEvery = 100*time.Millisecond, time.Millisecond
	t.Cleanup(func() { agyProofLimit, agyProofEvery = limit, every })
	return r
}

func runModel(r *menuRig, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := RunModel(append([]string{r.taskDir}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestAgyModelProvenByStatusBar(t *testing.T) {
	r := agyModelRig(t, "horde │ feature-task-MN-1 │ ↑43 │ ███░░░░░░░ 33% │ Gemini 4 Neon (High) │ 100%q")
	testkit.Write(t, filepath.Join(r.fake, "pane-after.txt"), "x │ Orchestrator (Neon) │ 100%q\n")
	code, out, errOut := runModel(r, "gemini-pro-orchestrator-neon", "limit", "hit")
	if code != 0 || !strings.Contains(out, "switched to gemini-pro-orchestrator-neon (status bar: Orchestrator (Neon))") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	if sent := testkit.Read(t, filepath.Join(r.fake, "sent.txt")); sent != "/model gemini-pro-orchestrator-neon" {
		t.Errorf("sent %q", sent)
	}
	row := r.lastRow()
	if row.Kind != "model" || row.Model != "gemini-pro-orchestrator-neon" || row.Reason != "limit hit" || row.Result != "switched: status bar shows Orchestrator (Neon)" {
		t.Errorf("row %+v", row)
	}
}

func TestAgyModelBarUnchangedNotProven(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 100%q")
	code, _, errOut := runModel(r, "gemini-pro-orchestrator-neon")
	if code != 1 || !strings.Contains(errOut, "not proven: status bar still shows Gemini 4 Neon (High)") {
		t.Fatalf("code %d err %q", code, errOut)
	}
	row := r.lastRow()
	if row.Kind != "model" || !strings.HasPrefix(row.Result, "not proven: status bar still shows Gemini 4 Neon (High)") || !strings.Contains(row.Result, "send: submitted") {
		t.Errorf("row %+v", row)
	}
}

func TestAgyModelRefusedBeforeSend(t *testing.T) {
	for name, c := range map[string]struct{ bar, model, want string }{
		"unknown id": {"x │ Gemini 4 Neon (High) │ 1%q", "gemini-9", `agy has no model "gemini-9"`},
		"same model": {"x │ Gemini 4 Neon (High) │ 1%q", "gemini-4-neon-high", "already runs gemini-4-neon-high"},
		"no bar":     {"just output", "gemini-4-neon-high", "no model agy lists in the status bar"},
	} {
		t.Run(name, func(t *testing.T) {
			r := agyModelRig(t, c.bar)
			code, _, errOut := runModel(r, c.model)
			if code != 1 || !strings.Contains(errOut, c.want) {
				t.Fatalf("code %d err %q", code, errOut)
			}
			if r.sent() {
				t.Error("sent")
			}
			if _, err := os.Stat(filepath.Join(r.taskDir, "sends.jsonl")); err == nil {
				t.Error("row written")
			}
		})
	}
}
