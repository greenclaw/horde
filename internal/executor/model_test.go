package executor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestModelFamily(t *testing.T) {
	for in, want := range map[string]string{"opus": "opus", "claude-haiku-5-5": "haiku", "claude-sonnet-5-5": "sonnet", "opus[1m]": "opus", "claude-opus-5-5[1m]": "opus", "kimi": "kimi"} {
		if got := modelFamily(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestEscalatesBracketSonnet(t *testing.T) {
	if !escalates("fix-round-2.md", "[execution] x\n", StatusProfileRow{Tool: "claude", Model: "sonnet[1m]"}) {
		t.Error("sonnet[1m] did not escalate")
	}
}

// After a manual switch to haiku escalation cannot run anyway: escalates needs a sonnet session.
func TestEscalationIgnoresHaiku(t *testing.T) {
	if escalates("fix-round-2.md", "[execution] x\n", StatusProfileRow{Tool: "claude", Model: "haiku"}) {
		t.Error("escalated a haiku session")
	}
}

func TestAlreadySwitchedFollowsLastSwitchedRow(t *testing.T) {
	dir := t.TempDir()
	put := func(lines ...string) {
		testkit.Write(t, filepath.Join(dir, "sends.jsonl"), strings.Join(lines, "\n")+"\n")
	}
	opus := `{"kind":"model","model":"opus","result":"switched"}`
	sonnet := `{"kind":"model","model":"sonnet","result":"switched"}`
	refused := `{"kind":"model","model":"sonnet","result":"refused: busy"}`
	for want, lines := range map[bool][]string{true: {opus, refused}, false: {opus, sonnet, refused}} {
		put(lines...)
		if got := alreadySwitched(dir); got != want {
			t.Errorf("%v: got %v", lines, got)
		}
	}
	put()
	if alreadySwitched(dir) {
		t.Error("empty is not switched")
	}
}
