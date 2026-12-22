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

// Every variable that keeps session text out of a headless run is set exactly once, whatever the caller has.
func TestClaudeEnvSetsHeadlessVars(t *testing.T) {
	for key, want := range map[string]string{
		"COGSCRIBE_DISABLE":               "1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1",
		"HORDE_HEADLESS":                  "1",
	} {
		for _, tc := range []struct {
			name string
			set  bool
		}{{name: "unset"}, {name: "replaces existing value", set: true}} {
			t.Run(key+" "+tc.name, func(t *testing.T) {
				// t.Setenv ensures the original value is restored even if the key was absent in the caller's shell.
				t.Setenv(key, "0")
				if !tc.set {
					if err := os.Unsetenv(key); err != nil {
						t.Fatal(err)
					}
				}
				var got []string
				for _, v := range ClaudeEnv() {
					if strings.HasPrefix(v, key+"=") {
						got = append(got, v)
					}
				}
				if len(got) != 1 || got[0] != key+"="+want {
					t.Fatalf("%s entries = %q, want one %s=%s", key, got, key, want)
				}
			})
		}
	}
}
