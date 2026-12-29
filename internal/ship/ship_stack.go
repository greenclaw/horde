package ship

// A task cut from the branch of another task (repo.FindParent) ships only after that task, and into its base (t:#98).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/greenclaw/horde/internal/repo"
)

// stackRefusal is preShip's check of a stacked task: why it may not ship yet, "" for a task that is not stacked or
// whose parent has shipped with this task's Base commit in it.
func stackRefusal(taskDir string) string {
	brief, err := os.ReadFile(filepath.Join(taskDir, "brief.md"))
	if err != nil {
		return "" // the review check names an unreadable brief
	}
	base, sha := briefBaseLine(brief)
	if base == "" {
		if sha != "" { // the form with a pull request number reads no base otherwise
			return "the brief's Base line names a commit but no readable branch, so whether this task is stacked is unknown; write it as Base: <branch> @ <sha>"
		}
		return "" // gateTask names a Base line without a branch
	}
	cut, via := sha, "" // the shipping task's own Base commit, and the shipped parent whose Base line base and sha are now
	unknown := func(err error) string {
		return fmt.Sprintf("whether this task is stacked on an unshipped one is unknown: %v", err)
	}
	common, err := repo.CommonDir(taskDir)
	if err != nil {
		return unknown(err)
	}
	main := filepath.Dir(common)
	if mergeBesideOrigin(main) {
		return ""
	}
	p, err := repo.FindParent(context.Background(), main, base, sha)
	if err == nil && p.Holds { // the whole chain up can be read, and ends
		err = repo.EffectiveBase(context.Background(), main, base, sha).Err
	}
	for err == nil && p.Holds {
		// the parent went into its own Base branch, which may be a task's that has not shipped. A parent whose Base line
		// names no task branch took the commits it was cut from along
		base, sha, via = p.Base, p.BaseSHA, filepath.Base(p.Dir)
		if p, err = repo.FindParent(context.Background(), main, base, sha); err == nil && !p.Holds && !repo.IsTaskBranch(base) {
			return ""
		}
	}
	switch {
	case err != nil:
		return unknown(err)
	case !p.Stacked:
		return ""
	case p.Dir == "":
		return orphanRefusal(main, base, sha, cut, via, p.Gone)
	}
	id, who := filepath.Base(p.Dir), "this task"
	if via != "" {
		who = "task " + via + ", which this one is stacked on,"
	}
	rebase := fmt.Sprintf("rebase this task onto %s and correct the brief's Base line", p.Base)
	switch state, _, _, finished := TaskState(p.Dir); {
	case state == "closed":
		return fmt.Sprintf("task %s was closed and will not ship: %s", id, rebase)
	case !finished:
		return fmt.Sprintf("ship %s first: %s is cut from its branch (when it is merged already: horde done %s)", id, who, repo.ShellWord(p.Dir))
	}
	return fmt.Sprintf("task %s shipped %.12s, which does not hold the commit %.12s %s was cut from, and neither does %s: it was rewritten after that: %s", id, p.Head, sha, who, p.Base, rebase)
}

// mergeBesideOrigin: Ship command merge beside an origin remote, which every form refuses (shipBuild too), naming the
// profile line; the checks of a stacked task leave the refusal to that.
func mergeBesideOrigin(main string) bool {
	if ShipCommand(filepath.Join(main, ".horde", "profile.md")) != mergeCommand {
		return false
	}
	origin, err := hasOrigin(main)
	return err == nil && origin
}

// orphanRefusal is stackRefusal for a Base commit that no task here holds. A Base branch gone from origin passes as
// before (lead 2026-12-14: its merge often cannot be proven, the gate leaves that ship to the lead), but a task branch
// only when cut, the commit the shipping task was cut from, is proven in origin's default branch. via is the shipped
// parent whose Base line is base @ sha, "" when that line is the shipping task's own.
func orphanRefusal(main, base, sha, cut, via string, gone bool) string {
	if gone {
		return ""
	}
	if b := repo.EffectiveBase(context.Background(), main, base, cut); b.Err != nil {
		return fmt.Sprintf("whether the Base commit %.12s is merged is unknown: %v", cut, b.Err)
	} else if b.Gone && !b.Unproven {
		return ""
	}
	where := base
	if origin, err := hasOrigin(main); err != nil || origin {
		where = "origin/" + base
	}
	if via != "" {
		return fmt.Sprintf("task %s, which this one is stacked on, shipped into %s, a branch of a task that is not here, and the commit %.12s this task was cut from is not proven in origin's default branch: rebase this task onto a merged base and correct its brief's Base line", via, base, cut)
	}
	if repo.IsTaskBranch(base) {
		return fmt.Sprintf("the brief's Base branch %s is a task's, and no task here has that name or holds its Base commit %.12s: rebase this task onto a merged base and correct the brief's Base line", base, sha)
	}
	return fmt.Sprintf("the brief's Base commit %.12s is not in %s and no task here holds it: rebase this task onto the base and correct the brief's Base line", sha, where)
}

// shippedBase is the Base branch of a brief (briefBaseLine), or, for a task stacked on one that has shipped, that
// task's own effective base, where this one ships too (stacked). A parent that cannot be read is an error beside the
// brief's branch.
func shippedBase(taskDir string, brief []byte) (base string, stacked bool, err error) {
	base, sha := briefBaseLine(brief)
	if base == "" {
		return "", false, nil
	}
	common, err := repo.CommonDir(taskDir)
	if err != nil {
		return base, false, err
	}
	main := filepath.Dir(common)
	if p, err := repo.FindParent(context.Background(), main, base, sha); err != nil || !p.Holds {
		return base, false, err
	}
	b := repo.EffectiveBase(context.Background(), main, base, sha)
	if b.Err != nil {
		return base, true, b.Err
	}
	return b.Name, true, nil
}
