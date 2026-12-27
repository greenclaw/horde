package horde

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// modelRig is a status rig whose agent-deck also answers "session show", "session command" and "session set".
type modelRig struct {
	*statusRig
}

func newModelRig(t *testing.T, tool, wrapper, model string) *modelRig {
	t.Helper()
	r := &modelRig{newStatusRig(t, "MC-1", "feature/task/MC-1")}
	testkit.Executable(t, filepath.Join(r.bin, "agent-deck"), `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE/deck.log"
if [ "$1" = "-p" ]; then shift 2; fi
case "$1 $2" in
`+testkit.DeckProfileCase+`"list --json") `+testkit.CatWithSelf(`"$FAKE/all.json"`)+` ;;
"session show") cat "$FAKE/show.json" ;;
"session command") cat "$FAKE/command.json"; exit "$(cat "$FAKE/command.exit")" ;;
"session set") exit 0 ;;
*) exit 2 ;;
esac
`)
	all, _ := json.Marshal([]map[string]string{{"id": "sess-1", "title": "MC-1", "path": r.worktree, "profile": "personal"}})
	show, _ := json.Marshal(map[string]string{"id": "sess-1", "tool": tool, "wrapper": wrapper, "model": model, "model_id": model, "model_version": "alias", "command": "claude"})
	testkit.Write(t, filepath.Join(r.fake, "all.json"), string(all))
	testkit.Write(t, filepath.Join(r.fake, "show.json"), string(show))
	testkit.Write(t, filepath.Join(r.fake, "command.json"), `{"ok":true,"kind":"model"}`)
	testkit.Write(t, filepath.Join(r.fake, "command.exit"), "0")
	return r
}

func (r *modelRig) model(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(append([]string{"model", r.taskDir}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func (r *modelRig) sends() string {
	b, _ := os.ReadFile(filepath.Join(r.taskDir, "sends.jsonl"))
	return string(b)
}

func TestModelSwitchRecordsReason(t *testing.T) {
	r := newModelRig(t, "claude", "/x/some-wrapper {command}", "sonnet")
	brief := testkit.Read(t, filepath.Join(r.taskDir, "brief.md"))
	code, out, errOut := r.model("opus", "hard", "task")
	if code != 0 || !strings.Contains(out, "switched to opus") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	var row struct{ Kind, Model, Result, Reason, At string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.sends())), &row); err != nil {
		t.Fatal(err)
	}
	if row.Kind != "model" || row.Model != "opus" || row.Result != "switched" || row.Reason != "hard task" || row.At == "" {
		t.Errorf("row: %+v", row)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command sess-1 /model opus") {
		t.Errorf("no /model opus command")
	}
	if testkit.Read(t, filepath.Join(r.taskDir, "brief.md")) != brief {
		t.Error("brief changed")
	}
}

func TestModelRefusedVerdictRecordsRefusedRow(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	testkit.Write(t, filepath.Join(r.fake, "command.json"), `{"ok":false,"error":"busy"}`)
	code, _, _ := r.model("opus", "why")
	if code != 1 || !strings.Contains(r.sends(), `"result":"refused: busy"`) {
		t.Fatalf("code %d sends %q", code, r.sends())
	}
}

func TestModelRefusedBeforeAnySwitch(t *testing.T) {
	for name, c := range map[string]struct{ tool, wrapper, model string }{
		"other tool":          {"codex", "", "sonnet"},
		"kimi-env":            {"claude", "/u/kimi-env {command}", "sonnet"},
		"kimi-k3-env":         {"claude", "/u/kimi-k3-env {command}", "sonnet"},
		"same model":          {"claude", "", "opus"},
		"same model, full id": {"claude", "", "claude-opus-5-5"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newModelRig(t, c.tool, c.wrapper, c.model)
			if code, _, _ := r.model("opus"); code != 1 {
				t.Errorf("code %d", code)
			}
			if r.sends() != "" || strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command") {
				t.Errorf("recorded or switched: %q", r.sends())
			}
		})
	}
}

func TestModelFullIdSwitchesAndSymlinkedTaskDir(t *testing.T) {
	r := newModelRig(t, "claude", "/x/some-wrapper {command}", "claude-sonnet-5-5")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.taskDir, link); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"model", link, "opus", "why"}, &out, &errOut); code != 0 {
		t.Fatalf("code %d err %q", code, errOut.String())
	}
	if !strings.Contains(r.sends(), `"model":"opus"`) {
		t.Errorf("sends %q", r.sends())
	}
}

// After "switched; set failed" agent-deck still shows sonnet; the row says opus, so a switch back to sonnet runs.
func TestModelSwitchBackAfterSetFailed(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), `{"kind":"model","model":"opus","result":"switched; set failed: x"}`+"\n")
	if code, _, errOut := r.model("sonnet"); code != 0 {
		t.Fatalf("code %d err %q", code, errOut)
	}
	if code, _, _ := r.model("sonnet"); code != 1 {
		t.Errorf("a second switch to sonnet ran, code %d", code)
	}
}

// A switched row without "set failed" is no proof: agent-deck shows another model (restart, manual set), so the switch runs.
func TestModelStaleSwitchedRowDoesNotBlock(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), `{"kind":"model","model":"opus","result":"switched"}`+"\n")
	if code, _, errOut := r.model("opus"); code != 0 {
		t.Fatalf("code %d err %q", code, errOut)
	}
}

func TestModelRefusalNamesSource(t *testing.T) {
	r := newModelRig(t, "claude", "", "opus")
	if _, _, errOut := r.model("opus"); !strings.Contains(errOut, "per agent-deck") {
		t.Errorf("err %q", errOut)
	}
	r = newModelRig(t, "claude", "", "sonnet")
	testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), `{"kind":"model","model":"opus","result":"switched; set failed: x"}`+"\n")
	if _, _, errOut := r.model("opus"); !strings.Contains(errOut, "per sends.jsonl, set failed") {
		t.Errorf("err %q", errOut)
	}
}

func TestModelUnreadableSendsRefuses(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	if err := os.Mkdir(filepath.Join(r.taskDir, "sends.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, _ := r.model("opus")
	if code != 1 || strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command") {
		t.Errorf("code %d, switch ran", code)
	}
}

func TestModelUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, args := range [][]string{{"model", "dir"}, {"model", "dir", "--x"}} {
		out.Reset()
		errOut.Reset()
		if code := run(args, &out, &errOut); code != 64 || !strings.Contains(errOut.String(), "usage:") {
			t.Errorf("%v: code %d %q", args, code, errOut.String())
		}
	}
}

// A Claude session takes opus, sonnet or haiku only: an agy model id is refused before any switch.
func TestModelClaudeRefusesOtherNames(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	code, _, errOut := r.model("gemini-4-neon-high")
	if code != 1 || !strings.Contains(errOut, "opus, sonnet or haiku") || r.sends() != "" || strings.Contains(testkit.Read(t, filepath.Join(r.fake, "deck.log")), "session command") {
		t.Errorf("code %d err %q sends %q", code, errOut, r.sends())
	}
}

func TestSendsFileIsOwnerOnly(t *testing.T) {
	r := newModelRig(t, "claude", "", "sonnet")
	if code, out, errOut := r.model("opus"); code != 0 {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	wantMode(t, filepath.Join(r.taskDir, "sends.jsonl"), 0o600)

	s := newSendRig(t, "claude")
	s.looked(0)
	if code, out, errOut := s.send(s.taskDir, s.msg); code != 0 {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	wantMode(t, filepath.Join(s.taskDir, "sends.jsonl"), 0o600)
}
