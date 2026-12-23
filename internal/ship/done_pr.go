package ship

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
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
	// gh's own repository choice can be an upstream (gh repo set-default); the PRs must be origin's, whose
	// refs/pull/<n>/head is fetched below
	repoName, owner, err := l.originGitHub()
	if err != nil {
		return prMatch{}, err
	}
	args := []string{"pr", "list", "-R", repoName, "--head", branch, "--state", "merged", "--limit", "1000", "--json", "number,headRefOid,baseRefName,mergedAt,headRepositoryOwner"}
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
	// repo.EffectiveBase's Name is the Base branch or origin's default branch, both accepted here already; base comes
	// with its origin/ prefix dropped (RunDone, briefBaseLine)
	bases := []string{base, l.defaultBranch()}
	slices.SortStableFunc(prs, func(a, b mergedPRRow) int { return b.MergedAt.Compare(a.MergedAt) }) // newest first
	var why []string
	for _, pr := range prs {
		n := fmt.Sprintf("pr:#%d", pr.Number)
		switch {
		case !strings.EqualFold(pr.HeadRepositoryOwner.Login, owner): // --head also lists a fork's PR of that branch name
			why = append(why, fmt.Sprintf("%s comes from %s, not %s", n, pr.HeadRepositoryOwner.Login, owner))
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
			if _, err := repo.DoneRun(l.main, "git", "cat-file", "-e", pr.HeadRefOid+"^{commit}"); err != nil {
				return prMatch{}, fmt.Errorf("%s: origin's refs/pull/%d/head does not hold %s", n, pr.Number, pr.HeadRefOid)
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

// sshHostname is the host ssh connects to for an alias of ~/.ssh/config (git@github-work:o/r.git), read with ssh -G,
// which connects nowhere; the name as written when ssh cannot tell.
var sshHostname = func(host string) string {
	out, err := repo.DoneRun(".", "ssh", "-G", "--", host)
	if err != nil {
		return host
	}
	for _, line := range strings.Split(out, "\n") {
		if h, ok := strings.CutPrefix(line, "hostname "); ok && h != "" {
			return h
		}
	}
	return host
}

// githubURLRe reads HOST, OWNER and REPO from https://HOST/OWNER/REPO, ssh://[user@]HOST[:port]/OWNER/REPO and
// [user@]HOST:OWNER/REPO, an optional .git or / at the end.
var githubURLRe = regexp.MustCompile(`^(?:(?:https?|ssh|git)://(?:[^@/]+@)?([^/:]+)(?::\d+)?/|(?:[^@/]+@)?([^/:]+):)([^/]+)/([^/]+?)(?:\.git)?/?$`)

// originGitHub is origin's repository as gh -R takes it (HOST/OWNER/REPO) and its owner, read from the configured
// URL as written (git applies insteadOf only when it connects).
func (l leftover) originGitHub() (name, owner string, err error) {
	url, err := repo.DoneRun(l.main, "git", "config", "--get", "remote.origin.url")
	if err != nil {
		return "", "", err
	}
	return parseOrigin(url)
}

// parseOrigin is originGitHub for a URL already read.
func parseOrigin(url string) (name, owner string, err error) {
	m := githubURLRe.FindStringSubmatch(url)
	if m == nil {
		return "", "", fmt.Errorf("origin's URL %q names no HOST/OWNER/REPO for gh", url)
	}
	host := m[1] + m[2]
	// gh knows github.com, not the hostname an ssh alias resolves to (GitHub's port-443 setup is ssh.github.com)
	if !strings.HasPrefix(url, "http") && host != "github.com" {
		if host = sshHostname(host); host == "ssh.github.com" {
			host = "github.com"
		}
	}
	return host + "/" + m[3] + "/" + m[4], m[3], nil
}
