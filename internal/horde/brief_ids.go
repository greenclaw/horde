package horde

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var (
	briefSpanRe = regexp.MustCompile("`([^`\n]+)`")
	briefIDRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*[A-Za-z0-9_]$`)
	briefIDMark = regexp.MustCompile(`[A-Z_.]`)
	briefCallRe = regexp.MustCompile(`\([^()\s/]*\)$`) // a call written as Foo() or Foo(x); one with a space or slash stays whole and is skipped
)

// briefIDs are the identifier-like backtick spans of the brief's "## Decisions already made" section (up to the next
// "## " heading outside a code fence), a call's parentheses cut, each holding an upper-case letter, "_" or ".", a
// dotted name searched by its last part, which needs at least 4 characters (so `CLAUDE.md` is never searched as "md"),
// each once. A fence is a line starting with three backticks and holding no other three; one left open is an error.
func briefIDs(text string) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	in, fence := false, false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") && strings.Count(line, "```") == 1 {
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
			if !briefIDRe.MatchString(s) || !briefIDMark.MatchString(s) {
				continue
			}
			if i := strings.LastIndex(s, "."); i >= 0 {
				s = s[i+1:]
			}
			if len(s) < 4 {
				continue
			}
			if !seen[s] {
				seen[s] = true
				ids = append(ids, s)
			}
		}
	}
	if fence {
		return nil, errors.New("a code fence is never closed")
	}
	return ids, nil
}

// baseGit runs git in main with repo.SafeGit; an error names git's own stderr, so a warning says why.
func baseGit(main string) (func(args ...string) (string, error), error) {
	env, err := repo.GitConfigEnv(os.Environ(), repo.SafeGit)
	if err != nil {
		return nil, err
	}
	return func(args ...string) (string, error) {
		c := exec.Command("git", append([]string{"-C", main}, args...)...)
		var errb bytes.Buffer
		c.Env, c.Stderr = env, &errb
		out, err := c.Output()
		if msg := strings.TrimSpace(errb.String()); err != nil && msg != "" {
			err = fmt.Errorf("%w: %s", err, repo.OneLine(msg, 200))
		}
		return string(out), err
	}, nil
}

// reportMissingIDs prints one line naming every identifier of the brief's Decisions that git grep does not find in the
// Base commit's tree (issue #113); it never refuses: a failure is one warning line on warn and the caller goes on.
func reportMissingIDs(prefix, main, briefPath, base string, out, warn io.Writer) {
	text, err := os.ReadFile(briefPath)
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: %v\n", prefix, err)
		return
	}
	ids, err := briefIDs(string(text))
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: %v\n", prefix, err)
		return
	}
	if len(ids) == 0 {
		return
	}
	if base == "" {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: brief has no Base commit\n", prefix)
		return
	}
	git, err := baseGit(main)
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: %v\n", prefix, err)
		return
	}
	short, err := git("rev-parse", "--short", "--verify", base+"^{commit}")
	if err != nil {
		fmt.Fprintf(warn, "%s: warning: Decisions names not checked: Base %s: %v\n", prefix, base, err)
		return
	}
	var missing []string
	for _, id := range ids {
		_, err := git("grep", "-q", "-F", "-e", id, base, "--")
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
