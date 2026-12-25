package executor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/testkit"
)

// agyModelRig: the menu rig's task with an Antigravity session whose pane (pane.txt) is read by a fake tmux; a send
// copies pane-after.txt over it when that file exists, as agy redraws its status bar after /model.
func agyModelRig(t *testing.T, bar string) *menuRig {
	t.Helper()
	r := newMenuRigFor(t, "antigravity", "", "", "")
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	w, we, rw, re, ae := deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait
	deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait = 80*time.Millisecond, 10*time.Millisecond, 60*time.Millisecond, 10*time.Millisecond, 0
	t.Cleanup(func() {
		deck.AgyWaitLimit, deck.AgyWaitEvery, deck.AgyRenderWait, deck.AgyRenderEvery, deck.AgyAfterEnterWait = w, we, rw, re, ae
	})
	testkit.Executable(t, filepath.Join(bin, "agent-deck"), `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") if [ "$3" = "-all" ]; then `+testkit.CatWithSelf(`"$FAKE/all.json"`)+`; else cat "$FAKE/profile.json"; fi ;;
"session show") echo '{"id":"sess-1","tool":"antigravity","model":""}' ;;
"session send") echo "session send must not be called" >&2; exit 99 ;;
*) exit 2 ;;
esac
`)
	const border = "────────────────────────────────────────────────────────────────────────────────"
	testkit.Executable(t, filepath.Join(bin, "tmux"), `#!/bin/sh
[ "$1" = -u ] && shift
case "$1" in
display-message) echo 0 ;;
capture-pane)
	for a; do [ "$a" = -e ] && exec cat "$FAKE/box.txt"; done
	exec cat "$FAKE/pane.txt"
	;;
send-keys)
	shift
	is_lit=0
	[ "$1" = -l ] && { is_lit=1; shift; }
	[ "$1" = -t ] && shift 2
	[ "$1" = -- ] && shift
	if [ "$is_lit" = 1 ]; then
		[ -f "$FAKE/send.fail" ] && { echo boom >&2; exit 1; }
		printf '%s' "$1" > "$FAKE/sent.txt"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m %s\n\033[90m%s\033[39m\n%s\n' "`+border+`" "$1" "`+border+`" "$(cat "$FAKE/pane.txt" | tail -n 3 | head -n 1)" > "$FAKE/box.txt"
		exit 0
	fi
	if [ "$1" = Enter ]; then
		[ -f "$FAKE/pane-after.txt" ] && cp "$FAKE/pane-after.txt" "$FAKE/pane.txt"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m\n\033[90m%s\033[39m\n%s\n' "`+border+`" "`+border+`" "$(cat "$FAKE/pane.txt" | tail -n 3 | head -n 1)" > "$FAKE/box.txt"
		exit 0
	fi
	exit 2
	;;
*) exit 2 ;;
esac
`)
	testkit.Executable(t, filepath.Join(bin, "agy"), "#!/bin/sh\n[ \"$1\" = models ] || exit 2\n[ -f \"$FAKE/agy.txt\" ] && exec cat \"$FAKE/agy.txt\"\necho 'Fetching available models...'\nprintf 'ID\\tNAME\\n'\nprintf 'gemini-4-neon-high\\tGemini 4 Neon (High)\\ngemini-pro-orchestrator-neon\\tOrchestrator (Neon)\\n'\n")
	testkit.Write(t, filepath.Join(r.fake, "pane.txt"), "> \n"+bar+"\n\n")
	testkit.Write(t, filepath.Join(r.fake, "box.txt"), "\x1b[90m"+border+"\x1b[39m\n\x1b[94m>\x1b[39m\n\x1b[90m"+border+"\x1b[39m\n"+bar+"\n")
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
		"unknown id":                 {"x │ Gemini 4 Neon (High) │ 1%q", "gemini-9", `agy has no model "gemini-9"`},
		"same model":                 {"x │ Gemini 4 Neon (High) │ 1%q", "gemini-4-neon-high", "already runs gemini-4-neon-high"},
		"no bar":                     {"just output", "gemini-4-neon-high", "no status bar"},
		"header id":                  {"x │ Gemini 4 Neon (High) │ 1%q", "ID", `agy has no model "ID"`},
		"bar without a listed model": {"x │ Unknown Model │ 1%q", "gemini-4-neon-high", "no model agy lists in the status bar"},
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

// The bar is the lowest line with │ fields: a line under it is skipped, a picker box above it is not read, and \r and
// tmux padding do not break the match.
func TestAgyBarModelFindsBar(t *testing.T) {
	ms := []agyModel{{"gemini-4-neon-high", "Gemini 4 Neon (High)"}, {"gemini-pro-orchestrator-neon", "Orchestrator (Neon)"}}
	pane := "│ Orchestrator (Neon)  │\n> \r\nhorde │ wt │ Gemini 4 Neon (High)\r │ 100%q     \r\n  ? for shortcuts   \n\n"
	if got, ok := agyBarModel(pane, ms); !ok || got != "Gemini 4 Neon (High)" {
		t.Errorf("got %q %v", got, ok)
	}
	if _, ok := agyBarModel("> \nno bar here\n", ms); ok {
		t.Error("read a bar from a pane without one")
	}
}

func TestAgyModelSharedDisplayNameRefused(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 1%q")
	testkit.Write(t, filepath.Join(r.fake, "agy.txt"), "gemini-4-neon-high\tGemini 4 Neon (High)\na-one\tTwin\na-two\tTwin\n")
	code, _, errOut := runModel(r, "a-one")
	if code != 1 || !strings.Contains(errOut, "gives Twin to a-one and a-two") || r.sent() {
		t.Fatalf("code %d err %q sent %v", code, errOut, r.sent())
	}
}

// A failed send leads the not-proven row with its cause.
func TestAgyModelSendFailureNamedFirst(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 1%q")
	testkit.Write(t, filepath.Join(r.fake, "send.fail"), "")
	code, _, errOut := runModel(r, "gemini-pro-orchestrator-neon")
	if code != 1 || !strings.Contains(errOut, "not proven: send failed:") {
		t.Fatalf("code %d err %q", code, errOut)
	}
	if row := r.lastRow(); !strings.HasPrefix(row.Result, "not proven: send failed:") || !strings.Contains(row.Result, "boom") {
		t.Errorf("row %+v", row)
	}
}

// A table or picker row with │ on both ends is never the bar, even when it is the lowest line and names the target.
func TestAgyBarIgnoresTableRows(t *testing.T) {
	ms := []agyModel{{"gemini-pro-orchestrator-neon", "Orchestrator (Neon)"}}
	for _, pane := range []string{"x │ Gemini │ 1%q\n│ Orchestrator (Neon) │\n", "│ a │ Orchestrator (Neon) │ 1%q\n", "a │ Orchestrator (Neon) │ ready\n", "a │ b │ Orchestrator (Neon) │ 5%q │ x\n"} {
		if got, ok := agyBarModel(pane, ms); ok {
			t.Errorf("%q: read %q as the bar's model", pane, got)
		}
	}
}

// After the send no bar is readable: the result says so instead of claiming the bar still shows the old model.
func TestAgyModelNoReadAfterSend(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 1%q")
	testkit.Write(t, filepath.Join(r.fake, "pane-after.txt"), "│ Orchestrator (Neon) │\n")
	code, _, errOut := runModel(r, "gemini-pro-orchestrator-neon")
	want := "not proven: the status bar was not read after the send in 100ms (before it: Gemini 4 Neon (High)); last read: no status bar"
	if code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("code %d err %q", code, errOut)
	}
	if row := r.lastRow(); !strings.HasPrefix(row.Result, want) {
		t.Errorf("row %+v", row)
	}
}

// The quota field is optional: a bar ending in the model is read, and so is one ending in the quota.
func TestAgyBarQuotaOptional(t *testing.T) {
	ms := []agyModel{{"gemini-4-neon-high", "Gemini 4 Neon (High)"}}
	for _, pane := range []string{"horde │ wt │ ↑4 │ ██ 3% │ Gemini 4 Neon (High)\n", "horde │ wt │ Gemini 4 Neon (High) │ 100%q\n"} {
		if got, ok := agyBarModel(pane, ms); !ok || got != "Gemini 4 Neon (High)" {
			t.Errorf("%q: got %q %v", pane, got, ok)
		}
	}
}

// The bar read once after the send and then unreadable: the result dates the last read instead of "still shows".
func TestAgyModelStaleLastRead(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 1%q")
	agyProofLimit = 3 * time.Second // two reads must fit in it on a busy machine
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	// the first capture after the send sees the old bar, every later one fails
	const border = "────────────────────────────────────────────────────────────────────────────────"
	testkit.Executable(t, filepath.Join(bin, "tmux"), `#!/bin/sh
[ "$1" = -u ] && shift
case "$1" in
display-message) echo 0 ;;
send-keys)
	shift
	is_lit=0
	[ "$1" = -l ] && { is_lit=1; shift; }
	[ "$1" = -t ] && shift 2
	[ "$1" = -- ] && shift
	if [ "$is_lit" = 1 ]; then
		printf '%s' "$1" > "$FAKE/sent.txt"
		printf '\033[90m%s\033[39m\n\033[94m>\033[39m %s\n\033[90m%s\033[39m\nx │ Gemini 4 Neon (High) │ 1%%q\n' "`+border+`" "$1" "`+border+`" > "$FAKE/box.txt"
		exit 0
	fi
	printf '\033[90m%s\033[39m\n\033[94m>\033[39m\n\033[90m%s\033[39m\nx │ Gemini 4 Neon (High) │ 1%%q\n' "`+border+`" "`+border+`" > "$FAKE/box.txt"
	exit 0
	;;
capture-pane)
	for a; do [ "$a" = -e ] && exec cat "$FAKE/box.txt"; done
	[ -f "$FAKE/sent.txt" ] || exec cat "$FAKE/pane.txt"
	[ -f "$FAKE/read-once" ] && { echo gone >&2; exit 1; }
	: > "$FAKE/read-once"
	exec cat "$FAKE/pane.txt"
	;;
*) exit 2 ;;
esac
`)
	code, _, errOut := runModel(r, "gemini-pro-orchestrator-neon")
	if code != 1 || !strings.Contains(errOut, "not proven: status bar showed Gemini 4 Neon (High) when last read, ") || !strings.Contains(errOut, "later reads failed until 3s; last read: the pane cannot be read") || strings.Contains(errOut, "still shows") {
		t.Fatalf("code %d err %q", code, errOut)
	}
}

// A borderless table row higher up is never the bar: only the pane's lowest non-blank lines may hold it.
func TestAgyBarOnlyAtBottom(t *testing.T) {
	ms := []agyModel{{"gemini-pro-orchestrator-neon", "Orchestrator (Neon)"}}
	pane := "pro │ high │ Orchestrator (Neon)\nsome output\n\n────\n>\n────\n\n"
	if got, ok := agyBarModel(pane, ms); ok {
		t.Errorf("read %q from a table row above the bottom", got)
	}
	if got, ok := agyBarModel("pro │ high │ Orchestrator (Neon)\n  ? for shortcuts\n\n", ms); !ok || got != "Orchestrator (Neon)" {
		t.Errorf("a bar with one line under it: %q %v", got, ok)
	}
}

// The bar disappears after the send while a table row naming the target stays in the conversation: not proven.
func TestAgyModelTableRowAboveMissingBar(t *testing.T) {
	r := agyModelRig(t, "x │ Gemini 4 Neon (High) │ 1%q")
	testkit.Write(t, filepath.Join(r.fake, "pane-after.txt"), "pro │ high │ Orchestrator (Neon)\nmodels listed\n────\n>\n────\n")
	code, out, errOut := runModel(r, "gemini-pro-orchestrator-neon")
	if code != 1 || strings.Contains(out, "switched") || !strings.Contains(errOut, "not proven: the status bar was not read after the send") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	if row := r.lastRow(); !strings.HasPrefix(row.Result, "not proven: ") {
		t.Errorf("row %+v", row)
	}
}

func TestAgyModelNoBarNamesStatusLine(t *testing.T) {
	r := agyModelRig(t, "just output")
	code, _, errOut := runModel(r, "gemini-4-neon-high")
	if code != 1 {
		t.Fatalf("code %d err %q", code, errOut)
	}
	trimmed := strings.TrimSuffix(errOut, "\n")
	if strings.Contains(trimmed, "\n") {
		t.Errorf("refusal spans multiple lines: %q", errOut)
	}
	for _, want := range []string{"no status bar", "last line", "statusLine", "~/.gemini/antigravity-cli/settings.json", "model's display name as its last field"} {
		if !strings.Contains(trimmed, want) {
			t.Errorf("refusal %q lacks %q", trimmed, want)
		}
	}
}
