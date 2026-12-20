package gate

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

// baseMergeCarry: the commits from the review head from to the head merge the base in, and the task-side patch is
// unchanged outside the Post-accept paths (repo.BaseMergeCarry, which horde ship's ReviewGate uses too). origin's base
// is fetched as the base check fetches it. A git error carries nothing and is one warning line per review head.
func (g *gateRun) baseMergeCarry(from string) bool {
	if ok, seen := g.baseCarry[from]; seen {
		return ok
	}
	ok, err := g.baseMergeSame(from)
	if err != nil && g.ctx.Err() == nil {
		g.say(fmt.Sprintf("warning: review carry over the base merge from %.7s: %s; the review runs", from, repo.OneLine(err.Error(), 200)))
	}
	if g.baseCarry == nil {
		g.baseCarry = map[string]bool{}
	}
	g.baseCarry[from] = ok
	return ok
}

func (g *gateRun) baseMergeSame(from string) (bool, error) {
	// no merge at all: nothing to fetch or warn about
	if merges, err := repo.GitOut("-C", g.tree, "rev-list", "--merges", from+".."+g.head); err != nil || merges == "" {
		return false, err
	}
	branch := strings.TrimPrefix(g.baseBranch(), "origin/") // a Base written as origin/<b>
	if !usableRef(branch) {
		return false, fmt.Errorf("the brief's Base line names no branch")
	}
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(g.ctx, rangeFetchTimeout)
	defer cancel()
	ref, err := baseRef(ctx, filepath.Dir(common), branch)
	if err != nil {
		return false, err
	}
	_, same, err := repo.BaseMergeCarry(g.tree, from, g.head, fullBaseRef(ref), g.globs)
	return same && err == nil, err
}
