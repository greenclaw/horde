package deck

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A session in a worktree outside the repository's directory is the repository's too: it counts for the profile.
func TestProfileCountsSessionsInOutsideWorktrees(t *testing.T) {
	for name, tc := range map[string]struct{ sibling, want, refuse string }{
		"another profile": {"work", "", "several profiles (personal, work)"},
		// the only session sits in the outside worktree
		"the same profile": {"personal", "personal", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			main, wt := filepath.Join(dir, "main"), filepath.Join(dir, "sibling")
			gitdir := filepath.Join(main, ".git", "worktrees", "sibling")
			for _, d := range []string{gitdir, wt, filepath.Join(dir, "bin")} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Write(t, filepath.Join(wt, ".git"), "gitdir: "+gitdir+"\n")
			testkit.Write(t, filepath.Join(gitdir, "commondir"), "../..\n")
			rows := `[{"id":"b","path":"` + wt + `","profile":"` + tc.sibling + `"},` +
				// gone, under the outside worktree: not here
				`{"id":"c","path":"` + filepath.Join(wt, "gone") + `","profile":"other"}`
			if tc.sibling != "personal" {
				rows += `,{"id":"a","path":"` + main + `","profile":"personal"}`
			}
			rows += "]"
			testkit.Executable(t, filepath.Join(dir, "bin", "agent-deck"), "#!/bin/sh\n"+
				"case \"$*\" in\n"+
				"  \"profile list --json\") echo '{\"default_profile\":\"personal\",\"profiles\":[{\"name\":\"personal\"},{\"name\":\"work\"}]}' ;;\n"+
				"  *\"session current\"*) echo '{\"code\":\"NOT_FOUND\"}'; exit 1 ;;\n"+
				"  *\"list --json -all\") echo '"+rows+"' ;;\n"+
				"  *) exit 1 ;;\n"+
				"esac\n")
			t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("AGENTDECK_PROFILE", "")

			// "." is horde spawn's way to ask with no repository: no session is "here", wherever the command runs
			t.Chdir(main)
			if p, err := CallerProfile("", ".", false, io.Discard); err == nil {
				t.Errorf("with main \".\": got %q, want a refusal between two profiles", p)
			}

			got, err := CallerProfile("", main, false, io.Discard)
			if got != tc.want && tc.refuse == "" || tc.refuse == "" && err != nil || tc.refuse != "" && (err == nil || !strings.Contains(err.Error(), tc.refuse)) {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
}
