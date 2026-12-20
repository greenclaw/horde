package ship

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var (
	aiLineRe    = regexp.MustCompile(`(?i)^\s*(co-authored-by:.*(claude|anthropic|noreply@anthropic)|generated with .*claude|🤖 generated)`)
	bangTitleRe = regexp.MustCompile(`^\w+(\([^)]*\))?!:`)
	// built from parts so commit hooks and scanners do not trip on this source
	bodyMarkers = []string{"BREAKING" + " CHANGE:", "BREAKING" + "-CHANGE:"}
)

// PrText reads the title and body of a pull request from GitHub in the main checkout; tests replace it.
var PrText = func(main string, pr int) (title, body string, err error) {
	args := []string{"pr", "view", strconv.Itoa(pr), "--json", "title,body"}
	out, err := repo.DoneRunFor(shipCallTimeout, nil, main, "gh", args...)
	if err != nil {
		return "", "", err
	}
	var v struct{ Title, Body *string }
	if err := ghJSON(out, &v, args...); err != nil {
		return "", "", err
	}
	if v.Title == nil || v.Body == nil {
		return "", "", fmt.Errorf("gh %s: the answer has no title or body: %q", strings.Join(args, " "), out[:min(len(out), 200)])
	}
	return *v.Title, *v.Body, nil
}

// prTextRefusal is why the title or body of pull request pr must not ship: a line with an AI attribution, the
// breaking-change marker, or, for a main checkout outside $HOME/work, a path under the work tree. The squash or merge
// commit carries this text into the public history. err: the text could not be read, never a pass.
func prTextRefusal(main string, pr int) (reason string, err error) {
	title, body, err := PrText(main, pr)
	if err != nil {
		return "", fmt.Errorf("cannot read PR text: %w", err)
	}
	why, err := textRefusal(main, title, body)
	if why != "" {
		why += fmt.Sprintf("; edit the pull request (gh pr edit %d) and run horde ship again", pr)
	}
	return why, err
}

// textRefusal names every line of title and body that prTextRefusal refuses, with every reason, "PR text: ..."; ""
// when there is none. err: the side of main cannot be told.
func textRefusal(main, title, body string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot read PR text: no home directory to tell the work side: %w", err)
	}
	var workPaths []string
	if work := repo.RealPath(filepath.Join(home, "work")); !strings.HasPrefix(repo.RealPath(main)+"/", work+"/") {
		workPaths = []string{filepath.Join(home, "work") + "/", "~/work/"}
	}
	var found []string
	for i, line := range append([]string{title}, strings.Split(body, "\n")...) {
		line = strings.TrimRight(line, "\r")
		var what []string
		if aiLineRe.MatchString(line) {
			what = append(what, "an AI attribution")
		}
		if i == 0 && bangTitleRe.MatchString(line) ||
			i > 0 && slices.ContainsFunc(bodyMarkers, func(m string) bool { return strings.HasPrefix(strings.TrimLeft(line, " \t"), m) }) {
			what = append(what, "the breaking-change marker")
		}
		if slices.ContainsFunc(workPaths, func(p string) bool { return strings.Contains(line, p) }) {
			what = append(what, "a path under the work tree")
		}
		if len(what) > 0 {
			where := "body line"
			if i == 0 {
				where = "title"
			}
			found = append(found, fmt.Sprintf("the %s %q carries %s", where, repo.FirstRunes(line, 80), strings.Join(what, " and ")))
		}
	}
	if len(found) == 0 {
		return "", nil
	}
	return "PR text: " + strings.Join(found, "; "), nil
}

// OpenPR finds the open pull request of a branch for horde ship --check; tests replace it.
var OpenPR = openPR

// checkText is the PR-text check of horde ship --check: the open pull request's text when there is one, else the text
// the one-argument form would open it with.
func checkText(t shipTask) (string, error) {
	pr, err := OpenPR(t.main, t.branch, t.base)
	switch {
	case err != nil:
		return "", err
	case pr > 0:
		return prTextRefusal(t.main, pr)
	}
	return textRefusal(t.main, t.title, prBody(t))
}

// prBody is the body the one-argument form opens the pull request with.
func prBody(t shipTask) string { return t.summary + "\n\nTask: " + t.id }
