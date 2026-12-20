package repo

import (
	"os"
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

func TestClaudeEnvDisablesEngram(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  bool
		val  string
	}{
		{name: "unset"},
		{name: "replaces existing value", set: true, val: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv("ENGRAM_DISABLE", tc.val)
			} else {
				// t.Setenv ensures the original value is restored even if the key was absent in the caller's shell.
				t.Setenv("ENGRAM_DISABLE", "")
				if err := os.Unsetenv("ENGRAM_DISABLE"); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for _, v := range ClaudeEnv() {
				if strings.HasPrefix(v, "ENGRAM_DISABLE=") {
					got = append(got, v)
				}
			}
			if len(got) != 1 || got[0] != "ENGRAM_DISABLE=1" {
				t.Fatalf("ENGRAM_DISABLE entries = %q, want [\"ENGRAM_DISABLE=1\"]", got)
			}
		})
	}
}
