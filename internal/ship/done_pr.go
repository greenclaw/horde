package ship

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"horde/internal/repo"
)

// prMatch is a merged pull request that proves the task's work reached the base (a squash merge leaves neither
// ancestry nor patch equivalence to find).
type prMatch struct {
	number int
	head   string // headRefOid
}

// mergedPRRow is one row of gh pr list --json number,headRefOid,baseRefName,mergedAt,headRepositoryOwner.
type mergedPRRow struct {
	Number              int
	HeadRefOid          string
	BaseRefName         string
	MergedAt            time.Time
	HeadRepositoryOwner struct{ Login string }
}

func (m prMatch) proof() string { return fmt.Sprintf("pull request pr:#%d", m.number) }

// prProof finds the newest merged pull request of branch on origin that holds tip: (a) tip is in its head (a gh pr
// update-branch merge on top is fine), (b) it was merged into base or origin's default branch, (c) the stop check's head
// is in tip. tip is the stop check's head when the branch is gone. Any gh or git failure is an error: no proof on doubt.
func (l leftover) prProof(branch, tip, base string) (prMatch, error) {
	if l.head == "" {
		return prMatch{}, errors.New("no recorded head")
	}
	if err := l.ancestor(l.head, tip); err != nil {
		return prMatch{}, fmt.Errorf("the accepted head %s is not in %s at %s", l.head, branch, tip)
	}
	args := []string{"pr", "list", "--head", branch, "--state", "merged", "--json", "number,headRefOid,baseRefName,mergedAt,headRepositoryOwner"}
	out, err := repo.DoneRun(l.main, "gh", args...)
	if err != nil {
		return prMatch{}, err
	}
	var prs []mergedPRRow
	if err := ghJSON(out, &prs, args...); err != nil {
		return prMatch{}, err
	}
	if len(prs) == 0 {
		return prMatch{}, fmt.Errorf("no merged pull request of %s", branch)
	}
	// gh pr list --head matches the branch name only, so a fork's pull request of that name is listed too
	vargs := []string{"repo", "view", "--json", "owner"}
	if out, err = repo.DoneRun(l.main, "gh", vargs...); err != nil {
		return prMatch{}, err
	}
	var origin struct{ Owner struct{ Login string } }
	if err := ghJSON(out, &origin, vargs...); err != nil {
		return prMatch{}, err
	}
	if origin.Owner.Login == "" {
		return prMatch{}, errors.New("gh repo view names no owner")
	}
	// ponytail: repo.EffectiveBase's Name is the Base branch or origin's default branch, both accepted here already
	bases := []string{base, l.defaultBranch()}
	slices.SortStableFunc(prs, func(a, b mergedPRRow) int { return b.MergedAt.Compare(a.MergedAt) }) // newest first
	var why []string
	for _, pr := range prs {
		n := fmt.Sprintf("pr:#%d", pr.Number)
		switch {
		case pr.HeadRepositoryOwner.Login != origin.Owner.Login:
			why = append(why, fmt.Sprintf("%s comes from %s, not %s", n, pr.HeadRepositoryOwner.Login, origin.Owner.Login))
			continue
		case pr.BaseRefName == "" || !slices.Contains(bases, pr.BaseRefName):
			why = append(why, fmt.Sprintf("%s was merged into %q", n, pr.BaseRefName))
			continue
		case !sha40Re.MatchString(pr.HeadRefOid):
			why = append(why, fmt.Sprintf("%s has no head commit (%q)", n, pr.HeadRefOid))
			continue
		}
		if _, err := repo.DoneRun(l.main, "git", "cat-file", "-e", pr.HeadRefOid+"^{commit}"); err != nil {
			if _, err := repo.DoneRun(l.main, "git", "fetch", "origin", "refs/pull/"+strconv.Itoa(pr.Number)+"/head"); err != nil {
				return prMatch{}, fmt.Errorf("%s: %w", n, err)
			}
		}
		extra, err := repo.DoneRun(l.main, "git", "rev-list", pr.HeadRefOid+".."+tip)
		if err != nil {
			return prMatch{}, fmt.Errorf("%s: %w", n, err)
		}
		if extra != "" {
			c := strings.Fields(extra)
			why = append(why, fmt.Sprintf("%s has %d commit(s) not in pull request %s: %s", branch, len(c), n, strings.Join(c, " ")))
			continue
		}
		return prMatch{pr.Number, pr.HeadRefOid}, nil
	}
	return prMatch{}, errors.New(strings.Join(why, "; "))
}
