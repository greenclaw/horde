package gate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/greenclaw/horde/internal/repo"
)

// postAcceptWhy is why a review or a lead check pass of an earlier head stands when repo.PostAcceptOnly holds.
const postAcceptWhy = "later commits touch only Post-accept paths"

// passCarries reports whether rec, a pass of the lead check, stands for claimed too: every commit after the head it ran
// on (made_on, else head) is a non-merge touching only Post-accept paths. Never for the check docs: such a commit
// changes what it checked. A base merge before claimed carries no check, unlike a review: a smoke of the old base proves
// nothing about the merge. The gate's own regenerated merge of claimed takes the pass as it takes a record on claimed.
func passCarries(tree, check string, rec PreshipRecord, claimed string, globs []string) bool {
	return rec.Result == "pass" && resultCarries(tree, check, rec.madeOn(), claimed, globs)
}

// resultCarries is passCarries' rule about the commits, without the result: horde gate --record takes a fail by it too,
// else the older pass such commits carry would stand over the failure.
func resultCarries(tree, check, from, to string, globs []string) bool {
	return check != "docs" && repo.PostAcceptOnly(tree, from, to, globs)
}

// CarryLeadChecks moves each record of a pass that stands for claimed (passCarries) to it, the HORDE_HEAD by which a
// project's ship command reads the record; made_on keeps the head the check ran on. horde ship calls it right before
// that command, so it holds on every way to a ship, also one without a gate run on the claim.
func CarryLeadChecks(dir, tree, claimed string, globs []string) error {
	checks, err := leadChecks(dir)
	if err != nil {
		return err
	}
	var errs []error // one bad record does not hold back the others
	for _, c := range checks {
		rec, err := readPreship(dir, c)
		if err == nil && rec.Head != claimed && passCarries(tree, c, rec, claimed, globs) {
			// Re-read right before writing so a concurrent horde gate --record (e.g. a fail) is not overwritten.
			if cur, rerr := readPreship(dir, c); rerr != nil {
				err = rerr
			} else if cur != rec {
				err = fmt.Errorf("preship/%s.json changed while carrying its pass (now %s); left unchanged", c, cmp.Or(cur.Result, "removed"))
			} else {
				rec.Head, rec.MadeOn = claimed, rec.madeOn()
				err = repo.WriteJSONMode(filepath.Join(dir, "preship", c+".json"), rec, 0o600)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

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
	branch := g.baseBranch()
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
