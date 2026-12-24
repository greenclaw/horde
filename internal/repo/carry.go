package repo

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// BaseMergeCarry says whether a review of from stands for to across a merge of the base (issue t:#232): from is an
// ancestor of to, from..to holds a merge whose second parent baseRef contains (the newest such merge), and the
// task-side patch of every file, git patch-id --verbatim (stable ids that ignore only line numbers, never whitespace;
// never --stable, which strips whitespace) of merge-base(from, that parent)..from against merge-base(to, baseRef)..to,
// is unchanged except in files matching globs (PostAcceptOutside). found: such a merge
// exists. A git error is returned and never carries. The gate (carries) and horde ship (ReviewGate) both use it.
func BaseMergeCarry(dir, from, to, baseRef string, globs []string) (found, same bool, err error) {
	if ok, err := ancestor(dir, from, to); err != nil || !ok {
		return false, false, err
	}
	merges, err := GitOut("-C", dir, "rev-list", "--merges", from+".."+to)
	if err != nil {
		return false, false, err
	}
	parent := ""
	for _, m := range strings.Fields(merges) { // newest first
		p, err := GitOut("-C", dir, "rev-parse", "--verify", "-q", m+"^2")
		if err != nil {
			return false, false, err
		}
		in, err := ancestor(dir, p, baseRef)
		if err != nil {
			return false, false, err
		}
		if in {
			parent = p
			break
		}
	}
	if parent == "" {
		return false, false, nil
	}
	oldStart, err := mergeBase(dir, from, parent)
	if err != nil {
		return true, false, err
	}
	newStart, err := mergeBase(dir, to, baseRef)
	if err != nil {
		return true, false, err
	}
	oldIDs, err := filePatchIDs(dir, oldStart, from)
	if err != nil {
		return true, false, err
	}
	newIDs, err := filePatchIDs(dir, newStart, to)
	if err != nil {
		return true, false, err
	}
	var differ []string
	for f, id := range oldIDs {
		if newIDs[f] != id {
			differ = append(differ, f)
		}
	}
	for f := range newIDs {
		if _, ok := oldIDs[f]; !ok {
			differ = append(differ, f)
		}
	}
	return true, PostAcceptOutside(differ, globs) == "", nil
}

// mergeBase is the merge base of a and b; of two, the tree of their clean merge, which git itself merges against (one of
// them alone would count the other's changes as the task's). More, or a conflict between them: the first, as git picks it.
func mergeBase(dir, a, b string) (string, error) {
	out, err := GitOut("-C", dir, "merge-base", "--all", a, b)
	if err != nil {
		return "", err
	}
	bases := strings.Fields(out)
	if len(bases) == 2 {
		tree, conflicts, err := MergeTree(dir, bases[0], bases[1])
		if err != nil {
			return "", err
		}
		if len(conflicts) == 0 {
			return tree, nil
		}
	}
	return bases[0], nil
}

// ancestor: a is b or an ancestor of b; an exit other than 0 or 1 is an error.
func ancestor(dir, a, b string) (bool, error) {
	err := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", a, b).Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %.7s %s: %v", a, b, err)
}

// filePatchIDs is the patch id of each file changed from a to b: one git patch-id --verbatim run over the per-file
// chunks of git diff --binary, each behind a "commit <index>" line of its own. A chunk without a hunk (a mode change,
// an empty file) gets no patch id and is keyed by its own text.
func filePatchIDs(dir, a, b string) (map[string]string, error) {
	opts := []string{"-C", dir, "diff", "--no-renames", "--no-relative", "--no-ext-diff", "--no-textconv", "--no-color", "--ignore-submodules=none"}
	names, err := exec.Command("git", append(opts, "--name-only", "-z", a, b)...).Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --name-only %.7s %.7s: %v", a, b, err)
	}
	diff, err := exec.Command("git", append(opts, "--binary", "--full-index", a, b)...).Output()
	if err != nil {
		return nil, fmt.Errorf("git diff %.7s %.7s: %v", a, b, err)
	}
	var files []string
	for _, n := range strings.Split(string(names), "\x00") {
		if n != "" {
			files = append(files, n)
		}
	}
	var chunks [][]byte
	for _, line := range bytes.SplitAfter(diff, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			chunks = append(chunks, nil)
		}
		if len(chunks) > 0 {
			chunks[len(chunks)-1] = append(chunks[len(chunks)-1], line...)
		}
	}
	if len(chunks) != len(files) {
		return nil, fmt.Errorf("git diff %.7s %.7s: %d file chunks for %d files", a, b, len(chunks), len(files))
	}
	var in bytes.Buffer
	for i, c := range chunks {
		fmt.Fprintf(&in, "commit %040x\n", i)
		in.Write(c)
	}
	cmd := exec.Command("git", "-C", dir, "patch-id", "--verbatim") // stable ids, and a whitespace-only change is a change (git 2.40+)
	cmd.Stdin = &in
	out, err := cmd.Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return nil, fmt.Errorf("git patch-id --verbatim: %v: %s", err, line)
	} else if err != nil {
		return nil, fmt.Errorf("git patch-id --verbatim: %v", err)
	}
	ids := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		id, idx, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		i, err := strconv.ParseInt(idx, 16, 64)
		if err != nil || i < 0 || int(i) >= len(files) {
			return nil, fmt.Errorf("git patch-id: unexpected line %q", line)
		}
		ids[files[i]] = id
	}
	for i, f := range files {
		if _, ok := ids[f]; !ok {
			ids[f] = fmt.Sprintf("raw:%x", sha256.Sum256(chunks[i]))
		}
	}
	return ids, nil
}
