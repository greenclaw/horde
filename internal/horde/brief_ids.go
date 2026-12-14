package horde

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"horde/internal/repo"
)

var (
	briefSpanRe = regexp.MustCompile("`([^`\n]+)`")
	briefIDRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*[A-Za-z0-9_]$`)
	briefIDMark = regexp.MustCompile(`[A-Z_]`)
	briefCallRe = regexp.MustCompile(`\([^()]*\)$`) // a call written as Foo() or Foo(x)
)

// briefIDs are the identifier-like backtick spans of the brief's "## Decisions already made" section (up to the next
// "## " heading outside a code fence), a call's parentheses cut, a dotted name by its last part, each once: that part
// has at least 4 characters and an upper-case letter or "_" (so `CLAUDE.md` or `x.go` are never searched as "md", "go").
func briefIDs(text string) []string {
	var ids []string
	seen := map[string]bool{}
	in, fence := false, false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fence = !fence
		}
		if h, ok := strings.CutPrefix(line, "## "); ok && !fence {
			in = strings.HasPrefix(h, "Decisions already made")
			continue
		}
		if !in {
			continue
		}
		for _, m := range briefSpanRe.FindAllStringSubmatch(line, -1) {
			s := briefCallRe.ReplaceAllString(m[1], "")
			if !briefIDRe.MatchString(s) {
				continue
			}
			if i := strings.LastIndex(s, "."); i >= 0 {
				s = s[i+1:]
			}
			if len(s) < 4 || !briefIDMark.MatchString(s) {
				continue
			}
			if !seen[s] {
				seen[s] = true
				ids = append(ids, s)
			}
		}
	}
	return ids
}

// reportMissingIDs prints one line naming every identifier of the brief's Decisions that git grep does not find in the
// Base commit's tree (issue #113); it never refuses: a failure is one warning line on warn and the caller goes on.
func reportMissingIDs(prefix, main, briefPath, base string, out, warn io.Writer) {
	text, err := os.ReadFile(briefPath)
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: %v\n", prefix, err)
		return
	}
	ids := briefIDs(string(text))
	if len(ids) == 0 {
		return
	}
	if base == "" {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: brief has no Base commit\n", prefix)
		return
	}
	env, err := repo.GitConfigEnv(os.Environ(), repo.SafeGit)
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: %v\n", prefix, err)
		return
	}
	git := func(args ...string) *exec.Cmd {
		c := exec.Command("git", append([]string{"-C", main}, args...)...)
		c.Env = env
		return c
	}
	short, err := git("rev-parse", "--short", "--verify", base+"^{commit}").Output()
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: Base %s is not a commit here: %v\n", prefix, base, err)
		return
	}
	var missing []string
	for _, id := range ids {
		err := git("grep", "-q", "-F", "-e", id, base, "--").Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee) && ee.ExitCode() == 1:
			missing = append(missing, id)
		default:
			fmt.Fprintf(warn, "%s: warning: Decisions names not checked: git grep %s: %v\n", prefix, id, err)
			return
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(out, "%s: not found at Base %s: %s (names the task creates are expected; check the rest)\n",
			prefix, strings.TrimSpace(string(short)), strings.Join(missing, ", "))
	}
}
