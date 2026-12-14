package repo

import (
	"strings"
	"testing"
)

func TestClaudeEnvDropsAgentDeck(t *testing.T) {
	t.Setenv("AGENTDECK_INSTANCE_ID", "lead-1")
	t.Setenv("HORDE_KEEP", "1")
	kept := false
	for _, v := range ClaudeEnv() {
		if strings.HasPrefix(v, "AGENTDECK_") {
			t.Errorf("kept %s", v)
		}
		kept = kept || v == "HORDE_KEEP=1"
	}
	if !kept {
		t.Error("dropped an unrelated variable")
	}
}
