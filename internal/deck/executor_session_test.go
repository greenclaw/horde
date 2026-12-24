package deck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// A session whose directory is below the executor's tree uses it as well: horde done would remove the tree under it.
func TestExecutorSessionCountsSessionsBelowTheTree(t *testing.T) {
	main, tree := testkit.Repo(t)
	sub, sibling := filepath.Join(tree, "sub"), tree+"-2"
	nested := filepath.Join(main, ".worktrees", "x")
	for _, d := range []string{sub, sibling, nested} {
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
	}{
		"below":                       {tree, sub, true},
		"below, not on disk":          {tree, filepath.Join(sub, "gone"), true},
		"below, unclean":              {tree, sub + "/../sub/", true},
		"below through a link":        {tree, filepath.Join(link, "sub"), true},
		"the tree through a link":     {tree, link, true},
		"a name that only starts so":  {tree, sibling, false},
		"above":                       {tree, filepath.Dir(tree), false},
		"no path":                     {tree, "", false},
		"a worktree of the main tree": {main, nested, false}, // a subagent's tree is the main checkout, which holds every worktree
		"the main tree itself":        {main, main, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(sub) // an empty path must not be read as the working directory
			t.Setenv("AGENTDECK_INSTANCE_ID", "")
			fakeListDeck(t, fmt.Sprintf(`[{"id":"ad-1","title":"T1","path":%q,"claude_session_id":"c-1","profile":"personal"},{"id":"ad-2","title":"other","path":%q,"profile":"personal"}]`, c.tree, c.other))
			s, err := ExecutorSession(c.tree, "c-1", "T1", false, "the tree")
			if (err != nil) != c.refused || c.refused && !strings.Contains(err.Error(), "ad-2 (other) also uses") || !c.refused && s.ID != "ad-1" {
				t.Errorf("session %q, err %v, want refused %v", s.ID, err, c.refused)
			}
		})
	}
}
