package horde

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// The beck's sandbox must reach what a beck needs (BECK-SBX, 2026-12-11): SSH keys for git over ssh, the macOS trust
// service for gh's TLS, and no excluded command Claude Code can never match.
func TestBeckSettingsSandboxReach(t *testing.T) {
	newBeckFake(t)
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Sandbox struct {
			Filesystem                   struct{ AllowRead []string }
			EnableWeakerNetworkIsolation bool
			ExcludedCommands             []string
			Credentials                  any
		}
	}
	readJSON(t, p.settings, &s)
	// only ~/.ssh, as an absolute path: no other credential directory
	if want := []string{filepath.Join(os.Getenv("HOME"), ".ssh")}; !reflect.DeepEqual(s.Sandbox.Filesystem.AllowRead, want) {
		t.Errorf("allowRead = %q, want %q", s.Sandbox.Filesystem.AllowRead, want)
	}
	if !s.Sandbox.EnableWeakerNetworkIsolation {
		t.Error("enableWeakerNetworkIsolation is off: sandboxed gh fails with x509 OSStatus -26276")
	}
	if s.Sandbox.Credentials != nil { // never preset none: the other credentials stay hidden
		t.Errorf("credentials set: %v", s.Sandbox.Credentials)
	}
	for _, c := range s.Sandbox.ExcludedCommands {
		if strings.HasPrefix(c, "git -C") {
			t.Errorf("excludedCommands has %q: Claude Code keeps every git -C line sandboxed", c)
		}
	}
	role := testkit.Read(t, p.role)
	for _, want := range []string{"git -C", "$(", "--value-file", "horde feedback --file"} {
		if !strings.Contains(role, want) {
			t.Errorf("role text lacks %q: %s", want, role)
		}
	}
}
