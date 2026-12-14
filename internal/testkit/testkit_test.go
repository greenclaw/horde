package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	realHome, _ := os.UserHomeDir()
	root := Setup()
	realHomeSeen = realHome
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

var realHomeSeen string

// After Setup no test reaches the real home or Claude config.
func TestSetupIsolatesHomeAndClaudeConfig(t *testing.T) {
	root := filepath.Dir(TestRoot)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg := os.Getenv("CLAUDE_CONFIG_DIR")
	if realHomeSeen == "" {
		t.Log("real home unknown before Setup (HOME unset): only the Setup-root check runs")
	}
	for name, p := range map[string]string{"home": home, "CLAUDE_CONFIG_DIR": cfg} {
		if !strings.HasPrefix(p, root+string(os.PathSeparator)) {
			t.Errorf("%s = %q, not under the Setup root %q", name, p, root)
		}
		if realHomeSeen != "" && (p == realHomeSeen || strings.HasPrefix(p, realHomeSeen+string(os.PathSeparator))) {
			t.Errorf("%s = %q is under the real home %q", name, p, realHomeSeen)
		}
	}
	if fi, err := os.Stat(cfg); err != nil || !fi.IsDir() {
		t.Errorf("CLAUDE_CONFIG_DIR %q is not a directory: %v", cfg, err)
	}
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		if v := os.Getenv(k); v == "" || strings.HasPrefix(v, root) {
			t.Errorf("%s = %q, want the developer's value pinned before HOME moved", k, v)
		}
	}
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s = %q is still set", k, v)
		}
	}
}
