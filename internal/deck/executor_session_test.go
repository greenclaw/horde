package deck

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A session whose directory is in the tree or below it loses it when horde done removes the tree; the identity of the
// executor (send, status, menu, model) does not depend on one below.
func TestTreeInUseCountsSessionsBelowTheTree(t *testing.T) {
	_, tree := testkit.Repo(t)
	sub, sibling := filepath.Join(tree, "sub"), tree+"-2"
	for _, d := range []string{sub, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tree, link); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		tree, other string
		refused     bool
		status      string // of the other session, waiting when ""
	}{
		"below":                      {tree, sub, true, ""},
		"below, not on disk":         {tree, filepath.Join(sub, "gone"), true, ""},
		"below, unclean":             {tree, sub + "/../sub/", true, ""},
		"below through a link":       {tree, filepath.Join(link, "sub"), true, ""},
		"the tree through a link":    {tree, link, true, ""},
		"a name that only starts so": {tree, sibling, false, ""},
		"above":                      {tree, filepath.Dir(tree), false, ""},
		"no path":                    {tree, "", false, ""},
		"below, stopped":             {tree, sub, false, "stopped"},
		"below, in error":            {tree, sub, true, "error"},
		"below, unreadable status":   {tree, sub, true, "?"},
		"below, no row of its own":   {tree, sub, true, "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(sub) // an empty path must not be read as the working directory
			t.Setenv("AGENTDECK_INSTANCE_ID", "")
			rows := fmt.Sprintf(`[{"id":"ad-2","status":%q,"status_source":"live"}]`, cmp.Or(c.status, "waiting"))
			if c.status == "?" {
				rows = "no json"
			}
			if c.status == "none" {
				rows = "[]"
			}
			fakeListDeck(t, fmt.Sprintf(`[{"id":"ad-1","title":"T1","path":%q,"claude_session_id":"c-1","profile":"personal"},{"id":"ad-2","title":"other","path":%q,"profile":"personal"}]`, c.tree, c.other), rows)
			err := TreeInUse(c.tree, "ad-1")
			if (err != nil) != c.refused || c.refused && !strings.Contains(err.Error(), "ad-2 (other)") {
				t.Errorf("err %v, want refused %v", err, c.refused)
			}
			if name == "below" {
				if s, err := ExecutorSession(c.tree, "c-1", "T1", false, "the tree"); err != nil || s.ID != "ad-1" {
					t.Errorf("the executor is not found beside a session below its tree: %q %v", s.ID, err)
				}
			}
		})
	}
}
