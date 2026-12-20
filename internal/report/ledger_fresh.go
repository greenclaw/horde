package report

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

func FirstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// evalPath resolves symlinks as deeply as possible; it climbs to parent directories only on os.IsNotExist.
func evalPath(p string) (string, error) {
	p = filepath.Clean(p)
	r, err := filepath.EvalSymlinks(p)
	if err == nil {
		return r, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		r, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
	}
}

func isWithinDir(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func expandHomePath(f string) (string, bool) {
	if f == "~" {
		home, err := os.UserHomeDir()
		return home, err == nil
	}
	if rest, ok := strings.CutPrefix(f, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		return filepath.Join(home, rest), true
	}
	return f, true
}

func extractChangedPath(raw, relBase, mainDir string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	resolve := func(cand string) (string, bool) {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			return "", false
		}
		expanded, ok := expandHomePath(cand)
		if !ok {
			return "", false
		}
		if filepath.IsAbs(expanded) {
			return filepath.Clean(expanded), true
		}
		cleanRel := filepath.Clean(expanded)
		if (cleanRel == ".horde" || strings.HasPrefix(cleanRel, ".horde"+string(filepath.Separator))) && mainDir != "" {
			if relBase == "" {
				return filepath.Join(mainDir, cleanRel), true
			}
			if _, err := os.Lstat(filepath.Join(relBase, cleanRel)); err != nil {
				return filepath.Join(mainDir, cleanRel), true
			}
		}
		if relBase == "" {
			return "", false
		}
		return filepath.Join(relBase, cleanRel), true
	}
	full, ok := resolve(raw)
	if !ok {
		return "", false
	}
	if _, err := os.Lstat(full); err != nil {
		if first, _, cut := strings.Cut(raw, " "); cut {
			if alt, ok2 := resolve(first); ok2 {
				if _, err2 := os.Lstat(alt); err2 == nil {
					return alt, true
				}
			}
		}
	}
	return full, true
}

func firstOutsideHorde(out string) string {
	for _, line := range strings.Split(out, "\n") {
		f := filepath.Clean(strings.TrimSpace(line))
		if f == "." || f == "" {
			continue
		}
		if f != ".horde" && !strings.HasPrefix(f, ".horde"+string(filepath.Separator)) {
			return f
		}
	}
	return ""
}

// treeRuleWaived returns true when all changed_files are outside any git checkout or under main checkout's .horde/,
// changed_files is non-empty, a real file resolves for freshness, Base is known, and the checked tree itself has no
// tracked, committed-since-Base, or untracked changes outside .horde/.
// When the waiver was in play (every entry outside git or under .horde/) and fails, reason explains why.
func treeRuleWaived(taskDir, checkDir, tree string, changed []string, base string) (bool, string) {
	if len(changed) == 0 {
		return false, ""
	}
	mainDir, ok := repo.MainCheckout(taskDir)
	if !ok && tree != "" {
		mainDir, ok = repo.MainCheckout(tree)
	}
	var mainHorde string
	var mainHordeErr error
	if ok {
		mainHorde, mainHordeErr = evalPath(filepath.Join(mainDir, ".horde"))
	}
	relBase := tree
	if relBase == "" {
		relBase = mainDir
	}
	if relBase == "" {
		relBase = checkDir
	}
	var firstErrReason string
	setErr := func(r string) {
		if firstErrReason == "" {
			firstErrReason = r
		}
	}
	for _, raw := range changed {
		full, ok := extractChangedPath(raw, relBase, mainDir)
		if !ok {
			return false, ""
		}
		resolved, err := evalPath(full)
		if err != nil {
			setErr(fmt.Sprintf("cannot resolve %q: %s", raw, FirstLine(err.Error())))
			continue
		}
		if mainHorde != "" && isWithinDir(resolved, mainHorde) {
			continue
		}
		if TreeRoot(resolved) != "" {
			return false, ""
		}
		if _, err := os.Lstat(full); err != nil {
			if os.IsNotExist(err) {
				setErr(fmt.Sprintf("%q does not exist", raw))
			} else {
				setErr(fmt.Sprintf("cannot stat %q: %s", raw, FirstLine(err.Error())))
			}
		}
	}
	if firstErrReason != "" {
		return false, firstErrReason
	}
	if mainHordeErr != nil {
		return false, "cannot resolve .horde: " + FirstLine(mainHordeErr.Error())
	}
	if newest, _ := newestChangedFiles(taskDir, checkDir, tree, changed); newest.IsZero() {
		return false, "no changed_files entry resolved to a file for freshness"
	}
	if tree == "" {
		return true, ""
	}
	if base == "" {
		return false, "brief has no Base commit"
	}
	if exec.Command("git", "-C", tree, "cat-file", "-e", base+"^{commit}").Run() != nil {
		return false, fmt.Sprintf("unknown Base commit %s", base)
	}
	diffHead, err := repo.GitOut("-C", tree, "-c", "core.quotePath=false", "diff", "--name-only", "HEAD")
	if err != nil {
		return false, FirstLine(err.Error())
	}
	if f := firstOutsideHorde(diffHead); f != "" {
		return false, fmt.Sprintf("checked tree has uncommitted change %s", f)
	}
	diffBase, err := repo.GitOut("-C", tree, "-c", "core.quotePath=false", "diff", "--name-only", base+"..HEAD")
	if err != nil {
		return false, FirstLine(err.Error())
	}
	if f := firstOutsideHorde(diffBase); f != "" {
		return false, fmt.Sprintf("checked tree has commit since Base touching %s", f)
	}
	untracked, err := repo.GitOut("-C", tree, "-c", "core.quotePath=false", "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return false, FirstLine(err.Error())
	}
	if f := firstOutsideHorde(untracked); f != "" {
		return false, fmt.Sprintf("checked tree has untracked file %s", f)
	}
	return true, ""
}

// newestChange is the reference time for freshness: the newest modification time among the tracked files that differ
// from HEAD in the tree that holds dir, and the files the report lists in changed_files that resolve inside that tree
// (relative to the top level, or absolute). Untracked files the report does not list and files outside the tree are ignored.
// ponytail: a deleted file is not noticed.
func newestChange(dir string, changed []string, base string) (time.Time, string, error) {
	newest, name, _, err := newestOutside(dir, changed, base, nil)
	return newest, name, err
}

// newestOutside is newestChange without the files that match the docs globs, unless a listed code file is gone;
// gone names that file.
func newestOutside(dir string, changed []string, base string, docs []string) (newest time.Time, name, gone string, err error) {
	files, gone, err := datedOutside(dir, changed, base, docs)
	for _, f := range files {
		if !f.docs && f.mod.After(newest) {
			newest, name = f.mod, f.rel
		}
	}
	return newest, name, gone, err
}

// datedFile is a changed file, relative to the tree's top, with the time newestOutside dates it by; docs marks a
// file that matches the docs globs, which newestOutside leaves out.
type datedFile struct {
	rel  string
	mod  time.Time
	docs bool
}

// datedOutside is every changed file newestOutside sees, each with its date; the ones it leaves out are marked docs.
func datedOutside(dir string, changed []string, base string, docs []string) (files []datedFile, gone string, err error) {
	top, err := repo.GitOut("-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, "", err
	}
	topResolved, err := evalPath(top)
	if err != nil {
		return nil, "", err
	}
	out, err := repo.GitOut("-C", top, "-c", "core.quotePath=false", "diff", "--name-only", "--no-renames", "HEAD")
	if err != nil {
		return nil, "", err
	}
	dirty := map[string]bool{}
	for _, f := range strings.Split(out, "\n") {
		dirty[filepath.Clean(strings.TrimSpace(f))] = true
	}
	if base != "" && exec.Command("git", "-C", top, "cat-file", "-e", base+"^{commit}").Run() == nil {
		// files committed since the brief's Base sha; an unknown sha adds nothing
		if more, err := repo.GitOut("-C", top, "-c", "core.quotePath=false", "diff", "--name-only", "--no-renames", base+"..HEAD"); err == nil {
			out += "\n" + more
		}
	}
	if gone = codeGone(topResolved, strings.Split(out, "\n"), changed, docs); gone != "" {
		docs = nil
	}
	type seen struct {
		rel  string
		mod  time.Time
		link bool // listed as a symlink: its own state is not its target's, so it keeps the target's mtime
		docs bool
	}
	var cands []seen
	see := func(f string) {
		f = strings.TrimSpace(f)
		if f == "" {
			return
		}
		expanded, ok := expandHomePath(f)
		if !ok {
			return
		}
		// The path must match as listed too: a code symlink that points into the docs is not docs.
		listedDocs := isDocs(docs, treeRel(topResolved, expanded))
		if !filepath.IsAbs(expanded) {
			expanded = filepath.Join(top, expanded)
		}
		fi, err := os.Stat(expanded)
		if err != nil || fi.IsDir() {
			return
		}
		resolved, err := filepath.EvalSymlinks(expanded)
		if err != nil {
			return
		}
		if TreeRoot(resolved) != topResolved {
			return
		}
		rel, err := filepath.Rel(topResolved, resolved)
		if err != nil || !isWithinDir(resolved, topResolved) {
			return
		}
		if rel == ".horde" || strings.HasPrefix(rel, ".horde"+string(filepath.Separator)) {
			return
		}
		li, err := os.Lstat(expanded)
		cands = append(cands, seen{rel, fi.ModTime(), err != nil || li.Mode()&os.ModeSymlink != 0, listedDocs && isDocs(docs, rel)})
	}
	for _, f := range strings.Split(out, "\n") {
		see(f)
	}
	for _, f := range changed {
		see(f)
		if first, _, ok := strings.Cut(f, " "); ok { // "main.go (what changed)"
			see(first)
		}
	}
	var clean []string
	for _, c := range cands {
		if !dirty[c.rel] && !c.link {
			clean = append(clean, c.rel)
		}
	}
	head := headTimes(top, clean, base)
	for _, c := range cands {
		mod := c.mod
		if h, ok := head[c.rel]; ok && !c.link && h.Before(mod) {
			mod = h
		}
		files = append(files, datedFile{c.rel, mod, c.docs})
	}
	return files, gone, nil
}

// reflogLimit bounds the HEAD reflog walk of headTimes when Base is not met first.
const reflogLimit = 200

// headTimes dates each tracked file of files (relative to top, all equal to HEAD) by the newest HEAD reflog entry
// that changed its blob, rounded up to the end of that second; a file the walk never sees change gets the oldest
// entry walked. The caller takes min(mtime, that time): a rewrite with identical content keeps the early time, while
// a merge, fast-forward, checkout or reset after the check is dated by the move itself, not by the commit's own time.
// A missing or unreadable reflog, or a failed git call, yields nil: mtime alone, as before. An unparsable line or an
// entry whose commit is gone ends the walk there, like the bound: older moves can only date a file later than the
// oldest entry walked, never earlier.
// ponytail: a file that differs from HEAD and is rewritten identically still voids the check (it keeps its mtime).
// ponytail: an edit made, checked and then reverted to HEAD's content reads fresh.
// ponytail: cost is two git calls and one read of the reflog; the walk stops at Base or after reflogLimit entries.
func headTimes(top string, files []string, base string) map[string]time.Time {
	if len(files) == 0 {
		return nil
	}
	ls, err := repo.GitOut(append([]string{"--literal-pathspecs", "-C", top, "-c", "core.quotePath=false", "ls-files", "--"}, files...)...)
	if err != nil {
		return nil
	}
	tracked := map[string]bool{}
	for _, f := range strings.Split(ls, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			tracked[filepath.Clean(f)] = true
		}
	}
	if len(tracked) == 0 {
		return nil
	}
	logPath, err := repo.GitOut("-C", top, "rev-parse", "--path-format=absolute", "--git-path", "logs/HEAD")
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(strings.TrimSpace(logPath))
	if err != nil {
		return nil
	}
	baseSha := ""
	if base != "" {
		baseSha, _ = repo.GitOut("-C", top, "rev-parse", "--verify", "--quiet", base+"^{commit}")
		baseSha = strings.TrimSpace(baseSha)
	}
	type entry struct {
		old, new string
		at       time.Time
	}
	var walked []entry // newest first
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	for i := len(lines) - 1; i >= 0 && len(walked) < reflogLimit; i-- {
		head, _, _ := strings.Cut(lines[i], "\t")
		f := strings.Fields(head)
		if len(f) < 4 {
			break
		}
		sec, err := strconv.ParseInt(f[len(f)-2], 10, 64)
		if err != nil {
			break
		}
		walked = append(walked, entry{f[0], f[1], time.Unix(sec+1, 0).Add(-time.Nanosecond)})
		if baseSha != "" && f[1] == baseSha {
			break
		}
	}
	// An entry whose commit is gone (pruned) ends the walk, so one diff-tree cannot fail on it.
	var shas strings.Builder
	for _, e := range walked {
		shas.WriteString(e.old + "\n" + e.new + "\n")
	}
	check := exec.Command("git", "-C", top, "cat-file", "--batch-check=%(objectname)")
	check.Stdin = strings.NewReader(shas.String())
	found, err := check.Output()
	if err != nil {
		return nil
	}
	missing := map[string]bool{}
	for _, l := range strings.Split(string(found), "\n") {
		if s, ok := strings.CutSuffix(strings.TrimSpace(l), " missing"); ok && strings.Trim(s, "0") != "" {
			missing[s] = true
		}
	}
	for i, e := range walked {
		if missing[e.old] || missing[e.new] {
			walked = walked[:i]
			break
		}
	}
	if len(walked) == 0 {
		return nil
	}
	// One diff-tree for every move: --always prints each pair's old sha as a header, then the paths it changed.
	var pairs strings.Builder
	var moved []int // indexes into walked, in the order of the pairs
	for i, e := range walked {
		if strings.Trim(e.old, "0") != "" && e.old != e.new {
			pairs.WriteString(e.old + " " + e.new + "\n")
			moved = append(moved, i)
		}
	}
	changed := make([]map[string]bool, len(walked)) // paths each entry changed
	if len(moved) > 0 {
		cmd := exec.Command("git", "-C", top, "diff-tree", "--stdin", "--always", "-r", "-z", "--name-only", "--no-renames")
		cmd.Stdin = strings.NewReader(pairs.String())
		out, err := cmd.Output()
		if err != nil {
			return nil
		}
		k := -1
		for _, tok := range strings.Split(string(out), "\x00") {
			switch {
			case k+1 < len(moved) && tok == walked[moved[k+1]].old:
				k++
				changed[moved[k]] = map[string]bool{}
			case k >= 0 && tok != "":
				changed[moved[k]][tok] = true
			}
		}
		if k != len(moved)-1 {
			return nil // not one header per pair: the output is not what was asked for
		}
	}
	times := map[string]time.Time{}
	for f := range tracked {
		times[f] = walked[len(walked)-1].at
		for i, e := range walked {
			if strings.Trim(e.old, "0") == "" || changed[i][f] {
				times[f] = e.at
				break
			}
		}
	}
	return times
}

// newestChangedFiles computes freshness over changed_files when the tree rule is waived
// (files under main/.horde/ or outside any git checkout).
func newestChangedFiles(taskDir, checkDir, tree string, changed []string) (time.Time, string) {
	mainDir, ok := repo.MainCheckout(taskDir)
	if !ok && tree != "" {
		mainDir, ok = repo.MainCheckout(tree)
	}
	var mainResolved string
	if ok {
		mainResolved, _ = evalPath(mainDir)
	}
	relBase := tree
	if relBase == "" {
		relBase = mainDir
	}
	if relBase == "" {
		relBase = checkDir
	}
	reportPath, reportErr := evalPath(filepath.Join(taskDir, "report.json"))
	stopCheckPath, stopErr := evalPath(filepath.Join(taskDir, "stop-check.json"))
	var newest time.Time
	var name string
	for _, raw := range changed {
		full, ok := extractChangedPath(raw, relBase, mainDir)
		if !ok {
			continue
		}
		resolved, err := evalPath(full)
		if err != nil {
			continue
		}
		if reportErr == nil && resolved == reportPath || stopErr == nil && resolved == stopCheckPath {
			continue
		}
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() {
			continue
		}
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
			name = full
			if mainResolved != "" {
				if rel, err := filepath.Rel(mainResolved, resolved); err == nil && isWithinDir(resolved, mainResolved) {
					name = rel
				}
			}
		}
	}
	return newest, name
}
