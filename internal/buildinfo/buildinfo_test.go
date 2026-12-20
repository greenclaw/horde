package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestModuleVersion(t *testing.T) {
	for version, want := range map[string]string{
		"v0.2.29":                               "v0.2.29",
		"v0.2.29-0.20261220152025-0ed837411111": "v0.2.29-0.20261220152025-0ed837411111",
		"(devel)":                               "unknown",
		"":                                      "unknown",
	} {
		if got := moduleVersion(&debug.BuildInfo{Main: debug.Module{Version: version}}); got != want {
			t.Errorf("moduleVersion(%q) = %q, want %q", version, got, want)
		}
	}
}
