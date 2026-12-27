package horde

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/greenclaw/horde/internal/repo"
)

// beckGitDenies are written to the main checkout's .git only (a worktree's .git is a file): git push and git fetch run
// unsandboxed for the beck (beckExcluded) and run the hooks and the programs .git/config names.
// config.worktree is read when extensions.worktreeConfig is on, in the main checkout and per linked worktree.
var beckGitDenies = []string{".git/hooks", ".git/config", ".git/config.worktree", ".git/worktrees/*/config.worktree"}

// beckSkip are the top-level entries never closed by default: git's own, the trees of executors and horde's state.
var beckSkip = []string{".git", ".worktrees", ".horde"}

// beckEntryCheck refuses a Code dirs or Open dirs entry that is not a clean relative path: a top-level name or glob, or
// a sub-path (a/b) without glob characters.
func beckEntryCheck(e string) error {
	switch {
	case !safeProfileText(e):
		return fmt.Errorf("%q in Code dirs or Open dirs holds a control character or a comment delimiter", e)
	case e == "." || filepath.IsAbs(e) || path.Clean(e) != e || slices.Contains(strings.Split(e, "/"), ".."):
		return fmt.Errorf("%q in Code dirs or Open dirs is not a clean path relative to the repository root (no leading /, no .., no empty part)", e)
	case strings.Contains(e, "/") && strings.ContainsAny(e, "*?[\\"):
		return fmt.Errorf("%q in Code dirs or Open dirs: a sub-path names one path, without glob characters", e)
	}
	return nil
}

// beckTopLevel are the entries without a slash.
func beckTopLevel(entries []string) []string {
	var out []string
	for _, e := range entries {
		if !strings.Contains(e, "/") {
			out = append(out, e)
		}
	}
	return out
}

// beckTreeNames are the names in rel (slash-separated, "" for the root) of the main checkout and of every tree under
// .worktrees, sorted. A directory missing in a tree adds nothing; any other read error refuses, since an unlisted
// child would stay open.
func beckTreeNames(main, rel string) ([]string, error) {
	trees, err := filepath.Glob(filepath.Join(main, ".worktrees", "*"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, tree := range append([]string{main}, trees...) {
		entries, err := os.ReadDir(filepath.Join(tree, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) { // a file in one tree, a directory in another
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("cannot list %s: %v: the dispatcher cannot close what it cannot see", filepath.Join(tree, rel), err)
		}
		for _, e := range entries {
			if !slices.Contains(names, e.Name()) {
				names = append(names, e.Name())
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// beckUnsorted is the refusal for tracked top-level entries neither list names, which horde dispatcher --on sorts.
type beckUnsorted struct {
	msg   string
	names []string
}

func (e beckUnsorted) Error() string { return e.msg }

// beckDenies are the paths, relative to a tree root, a beck may not write: every Code dirs entry, and every top-level
// entry on disk (main checkout and .worktrees trees) that is not tracked and that Open dirs does not list (closed by
// default; such an entry never refuses a start, caches come and go). A tracked entry in neither list refuses, as before.
// The sandbox cannot reopen a path inside a denied one, so a denied entry holding an Open sub-path is replaced by its
// children, one level at a time down to the Open path, minus the Open path. Code wins over the same path in Open dirs.
func beckDenies(main, profile string, code, open []string) ([]string, error) {
	for _, e := range append(append([]string{}, code...), open...) {
		if err := beckEntryCheck(e); err != nil {
			return nil, err
		}
	}
	topCode, topOpen := beckTopLevel(code), beckTopLevel(open)
	files, err := gitZ(main, "ls-files", "-z") // -z: git C-quotes some names (a double quote) even with core.quotepath=off
	if err != nil {
		return nil, err
	}
	tracked, unclassified := map[string]bool{}, []string{}
	for _, f := range files {
		name, _, _ := strings.Cut(f, "/")
		if name == "" || tracked[name] {
			continue
		}
		tracked[name] = true
		if !beckMatches(topCode, name) && !beckMatches(topOpen, name) {
			unclassified = append(unclassified, name)
		}
	}
	if len(unclassified) > 0 {
		return nil, fmt.Errorf("top-level entries in neither Code dirs nor Open dirs of %s (a new code dir would stay open): %s", profile, strings.Join(unclassified, ", "))
	}
	var openSubs []string
	for _, o := range open {
		if first, _, ok := strings.Cut(o, "/"); ok {
			openSubs = append(openSubs, o)
			for _, c := range topCode {
				if c != first && beckMatches([]string{c}, first) {
					return nil, fmt.Errorf("Open dirs entry %q lies under the Code dirs glob %q: list that top-level entry in Code dirs by its name", o, c)
				}
			}
		}
	}
	roots := append([]string{}, code...)
	names, err := beckTreeNames(main, "")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if !slices.Contains(beckSkip, n) && !tracked[n] && !beckMatches(topCode, n) && !beckMatches(topOpen, n) {
			roots = append(roots, n)
		}
	}
	var deny []string
	add := func(p string) {
		if !slices.Contains(deny, p) {
			deny = append(deny, p)
		}
	}
	var split func(d string) error
	split = func(d string) error {
		kids, err := beckTreeNames(main, d)
		if err != nil {
			return err
		}
		for _, k := range kids {
			c := d + "/" + k
			switch {
			case slices.Contains(open, c):
			case beckHolds(c, openSubs):
				if err := split(c); err != nil {
					return err
				}
			default:
				add(c)
			}
		}
		return nil
	}
	for _, d := range roots {
		if beckHolds(d, openSubs) {
			if err := split(d); err != nil {
				return nil, err
			}
			continue
		}
		add(d)
	}
	return deny, nil
}

// beckBuildNames are the usual build, dependency and cache directories, which nobody opens to a dispatcher.
var beckBuildNames = []string{"__pycache__", "node_modules", "bower_components", "vendor", "venv", "env", "virtualenv", "build", "dist", "out", "target", "bin", "obj", "tmp", "cache", "coverage", "htmlcov", "*.egg-info"}

// beckIgnoredDirs are the top-level directories of the main checkout that git ignores and that hold no tracked file,
// minus those the plan's Code dirs or Open dirs name (a sub-path of one too), names with a leading dot or one a profile
// list cannot hold, and beckBuildNames.
func beckIgnoredDirs(p beckPlan) ([]string, error) {
	// --directory names a directory git ignores whole as "name/", and lists one with a tracked file by what is in it
	entries, err := gitZ(p.main, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	listed := append(append([]string{}, p.code...), p.open...)
	var out []string
	for _, e := range entries {
		n, dir := strings.CutSuffix(e, "/")
		if dir && !strings.Contains(n, "/") && !strings.HasPrefix(n, ".") && safeName(n) &&
			!beckMatches(beckBuildNames, strings.ToLower(n)) && !beckMatches(beckTopLevel(listed), n) && !beckHolds(n, listed) {
			out = append(out, n)
		}
	}
	return out, nil
}

// beckIgnoredLine prints, for horde dispatcher --on, the one line that names beckIgnoredDirs (ten at most) and the
// command that opens one; it asks nothing.
func beckIgnoredLine(p beckPlan, stdout io.Writer) {
	dirs, err := beckIgnoredDirs(p)
	if err != nil {
		fmt.Fprintf(stdout, "dispatcher: warning: the ignored directories closed to the dispatcher are not known: %v\n", err)
	}
	if len(dirs) == 0 {
		return
	}
	names := strings.Join(dirs[:min(10, len(dirs))], ", ")
	if len(dirs) > 10 {
		names += fmt.Sprintf(" and %d more", len(dirs)-10)
	}
	fmt.Fprintf(stdout, "closed to the dispatcher, not tracked by git: %s; open one with horde profile set \"Open dirs\" \"%s\"\n",
		names, listValue(append(slices.Clone(p.open), "<dir>")))
}

// beckUnclassified are the tracked top-level entries (from the index, git ls-files -s) that no top-level Code dirs or
// Open dirs entry matches, in index order, each with whether the index holds it as a regular file or as a directory
// (tracked paths under it).
func beckUnclassified(main string, code, open []string) (names []string, isFile, isDir map[string]bool, err error) {
	files, err := gitZ(main, "ls-files", "-s", "-z")
	if err != nil {
		return nil, nil, nil, err
	}
	topCode, topOpen := beckTopLevel(code), beckTopLevel(open)
	isFile, isDir = map[string]bool{}, map[string]bool{}
	seen := map[string]bool{}
	for _, f := range files {
		meta, p, _ := strings.Cut(f, "\t")
		name, _, inDir := strings.Cut(p, "/")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if !beckMatches(topCode, name) && !beckMatches(topOpen, name) {
			mode, _, _ := strings.Cut(meta, " ")
			names, isFile[name], isDir[name] = append(names, name), !inDir && isFileMode(mode), inDir
		}
	}
	return names, isFile, isDir, nil
}

// beckClassify sorts the unclassified tracked top-level entries by horde init's rule, narrowed (topLevelOpen): the
// names that go to Code dirs and to Open dirs. A mode without classify (horde spawn) or a caller inside a dispatcher
// (HORDE_BECK_REPO set; horde allow excepted, whose plan the owner sees first) refuses as before; so does any entry with
// a name safeName refuses.
func beckClassify(main, profile string, code, open []string, m beckMode) (addCode, addOpen []string, err error) {
	names, isFile, isDir, err := beckUnclassified(main, code, open)
	if err != nil || len(names) == 0 {
		return nil, nil, err
	}
	refusal := fmt.Sprintf("top-level entries in neither Code dirs nor Open dirs of %s (a new code dir would stay open): %s", profile, strings.Join(names, ", "))
	switch {
	case !m.classify:
		return nil, nil, beckUnsorted{msg: refusal, names: names}
	case os.Getenv("HORDE_BECK_REPO") != "" && !m.window:
		return nil, nil, fmt.Errorf("%s; HORDE_BECK_REPO is set, so the caller is a dispatcher, which never classifies entries: the owner runs horde dispatcher", refusal)
	}
	var unsafe []string
	for _, n := range names {
		switch isOpen, ok := topLevelOpen(n, isFile[n], isDir[n], true); {
		case !ok:
			unsafe = append(unsafe, n)
		case isOpen:
			addOpen = append(addOpen, n)
		default:
			addCode = append(addCode, n)
		}
	}
	if len(unsafe) > 0 {
		return nil, nil, fmt.Errorf("top-level entries in neither Code dirs nor Open dirs of %s, with a name horde cannot list in a profile: %s", profile, strings.Join(unsafe, ", "))
	}
	return addCode, addOpen, nil
}

// beckOthers are the rule paths outside main a dispatcher's file tools may not write: the main checkout of every
// repository in the horde registry and every other directory beside main, symlinks resolved, each once, as <dir>/**. They
// are read at a start, at --on and at horde init --all, so a repository registered later is open until the next one; a repository elsewhere
// that horde does not know stays open. What the dispatcher itself writes stays open: main (its own lists decide there),
// the dispatcher's Claude Code config directories (ownDirs) with their memory, the premise record and its caches; inside these only another
// repository's checkout is closed. A directory that holds one of them is
// closed entry by entry around it, so only a new entry right beside it stays open. An unreadable registry or a path
// holding `*`, `?`, `[`, `]`, `\` or a newline refuses the start.
func beckOthers(main string, ownDirs []string) ([]string, error) {
	repos, err := repo.ReadRepos()
	if err != nil {
		reg, _ := repo.ReposFile()
		return nil, fmt.Errorf("cannot read the horde registry %s: %v: the dispatcher cannot close what it cannot see", reg, err)
	}
	keep := append([]string{main, beckCacheDir(main)}, ownDirs...)
	if home, err := os.UserHomeDir(); err == nil {
		keep = append(keep, beckPremise(home))
	}
	var out []string
	seen := map[string]bool{}
	var around func(dir string) error
	add := func(d string, isDir bool) error {
		d = repo.RealPath(d)
		if seen[d] {
			return nil
		}
		seen[d] = true
		// the exact match first, against every one: a kept path may hold another
		if slices.ContainsFunc(keep, func(k string) bool { return repo.SamePath(d, k) }) {
			return nil
		}
		if slices.ContainsFunc(keep, func(k string) bool { return beckContains(d, k) }) {
			return around(d)
		}
		if slices.ContainsFunc(keep, func(k string) bool { return beckContains(k, d) }) { // inside one only another repository's checkout is closed
			if m, err := beckMain(d); err != nil || !repo.SamePath(m, d) {
				return nil
			}
		}
		// Claude Code reads a rule's path as a gitignore pattern; it takes parentheses as spelled (documented) and documents
		// no escape for these, and an escaped ? or \ matched nothing (probed 2026-12-20): a rule that fails open
		if strings.ContainsAny(d, "*?[]\\\n\r") {
			return fmt.Errorf("%s cannot be closed to the dispatcher: its path holds one of * ? [ ] \\ or a newline, which a permission rule does not match as spelled; rename or move it", d)
		}
		if isDir {
			d = filepath.Join(d, "**")
		}
		out = append(out, d)
		return nil
	}
	// entries adds dir's entries: the directories, and with files the files too
	entries := func(dir string, files bool) error {
		list, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("cannot list %s: %v: the dispatcher cannot close what it cannot see", dir, err)
		}
		for _, e := range list {
			p := filepath.Join(dir, e.Name())
			fi, err := os.Stat(p)
			if errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir() && !files {
				continue
			}
			// a link that cannot be followed for another reason than a missing target is closed, not skipped
			if err := add(p, err != nil || fi.IsDir()); err != nil {
				return err
			}
		}
		return nil
	}
	around = func(dir string) error { return entries(dir, true) }
	for _, r := range repos {
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("the horde registry names %q, which is not an absolute path: correct the line", r)
		}
		if err := add(r, true); err != nil {
			return nil, err
		}
	}
	if err := entries(filepath.Dir(main), false); err != nil {
		return nil, err
	}
	return out, nil
}

func beckContains(dir, p string) bool { return repo.Within(dir, p) }

// beckHolds tells whether one of paths lies strictly under d.
func beckHolds(d string, paths []string) bool {
	for _, p := range paths {
		if strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// beckCovered tells whether rel (slash-separated, relative to the main checkout) is or lies under a path the settings
// deny: a tree-relative entry of deny in the main checkout or, for .worktrees/<x>/..., in that tree; beckGitDenies in
// the main checkout only.
func beckCovered(rel string, deny []string) bool {
	all := append(append([]string{}, deny...), beckGitDenies...)
	if parts := strings.SplitN(rel, "/", 3); len(parts) == 3 && parts[0] == ".worktrees" {
		rel, all = parts[2], deny
	}
	parts := strings.Split(rel, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		for _, d := range all {
			if ok, _ := path.Match(d, prefix); ok || d == prefix {
				return true
			}
		}
	}
	return false
}

// beckInside are the paths inside main (relative, slash-separated) a command token names: the token as written,
// every link on its way and what it ends at (a writable link could be pointed elsewhere, a writable target rewritten). A
// path that is missing or cannot be read counts when isPath says the token is one (the beck could create it before horde runs it).
func beckInside(main, tok string, isPath bool) []string {
	p := tok
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		p = main + "/" + p // not cleaned: .. after a link leaves the link's target
	}
	cands := append([]string{filepath.Clean(p)}, beckHops(p)...)
	if _, err := os.Lstat(p); err != nil && !isPath {
		return nil
	}
	var out []string
	for _, c := range cands {
		// by file identity, since macOS takes main in any letter case; the outermost match, so a link back to main stays named
		rel := "."
		for d := c; ; d = filepath.Dir(d) {
			if repo.SamePath(main, d) {
				rel, _ = filepath.Rel(d, c)
			}
			if d == filepath.Dir(d) {
				break
			}
		}
		if rel != "." && !slices.Contains(out, filepath.ToSlash(rel)) {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

// beckHops are the links followed on the way of the absolute path p, the directories a .. leaves (a link put in their
// place would lead elsewhere) and the path it ends at, which may not exist.
func beckHops(p string) []string {
	var out []string
	cur, rest := "/", strings.Split(p, "/")
	for len(rest) > 0 && len(out) < 255 { // a loop of links ends here, as it does in the kernel
		if rest[0] == ".." {
			out = append(out, cur)
		}
		next := filepath.Join(cur, rest[0])
		rest = rest[1:]
		target, err := os.Readlink(next)
		if err != nil {
			cur = next
			continue
		}
		out = append(out, next)
		if filepath.IsAbs(target) {
			cur = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return append(out, cur)
}

// beckTokens split a shell command into words on blanks and shell operators, quotes stripped, plus the value of every
// name=value word. ponytail: no shell parser; a token match is the start check, the deny rules are the protection.
func beckTokens(cmd string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(cmd, func(r rune) bool { return strings.ContainsRune(" \t\n;&|()<>", r) }) {
		w = strings.NewReplacer("'", "", "\"", "", "`", "").Replace(w)
		out = append(out, w)
		if _, v, ok := strings.Cut(w, "="); ok && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// beckImplicit are the files a runner (make, just, npm, pnpm, yarn, bun) reads from its working directory without the
// command naming them.
var beckImplicit = map[string][]string{
	"make": {"GNUmakefile", "makefile", "Makefile"}, "just": {"justfile", "Justfile", ".justfile"},
	"npm": {"package.json"}, "pnpm": {"package.json"}, "yarn": {"package.json"}, "bun": {"package.json"},
}

// beckCommandCheck refuses a start when a program horde runs outside the beck's sandbox lives where the beck can write:
// every token of the Ship command and the Regenerable command, and core.hooksPath, that names a path inside main must
// be denied, the path and the directory holding it. shipCommand and data are the profile's, whose path profile names.
func beckCommandCheck(main, profile, shipCommand string, data []byte, deny []string) error {
	type cmd struct{ key, change, text string }
	cmds := []cmd{{"Ship command", "Ship command in " + profile, shipCommand}}
	regen, err := repo.ParseRegenerable(data)
	if err != nil {
		return fmt.Errorf("Regenerable in %s: %v: the dispatcher cannot tell what horde gate runs", profile, err)
	}
	cmds = append(cmds, cmd{"Regenerable", "Regenerable in " + profile, regen.Command})
	if hooks, err := repo.GitOut("-C", main, "config", "--get", "core.hooksPath"); err == nil && hooks != "" {
		cmds = append(cmds, cmd{"core.hooksPath", "git config core.hooksPath", hooks})
	}
	rootNames, err := os.ReadDir(main)
	if err != nil {
		return err
	}
	for _, c := range cmds {
		toks := beckTokens(c.text)
		if c.key == "core.hooksPath" {
			toks = []string{c.text}
		}
		// ponytail: the files the common runners read unnamed, by their exact name on disk (a case-insensitive file
		// system would find Makefile as makefile, which no Code dirs entry names); another runner's file needs its name
		for _, tok := range slices.Clone(toks) {
			for _, f := range beckImplicit[path.Base(tok)] {
				if slices.ContainsFunc(rootNames, func(e os.DirEntry) bool { return e.Name() == f }) {
					toks = append(toks, f)
				}
			}
		}
		for _, tok := range toks {
			// ponytail: a missing word counts as a path when it holds a slash (no URL, variable or flag); a missing bare
			// name (ship, {pr}) is taken for an argument
			isPath := c.key == "core.hooksPath" || strings.Contains(tok, "/") && !strings.ContainsAny(tok, "$:") && !strings.HasPrefix(tok, "-")
			for _, rel := range beckInside(main, tok, isPath) {
				// the git dir is never closed whole: a path beckGitDenies closes needs no closed directory
				if dir := path.Dir(rel); !beckCovered(rel, deny) || dir != "." && !strings.HasPrefix(rel, ".git/") && !beckCovered(dir, deny) {
					return fmt.Errorf("%s names %q (%s), which a dispatcher could write, it or the directory holding it: horde runs it outside the sandbox; close it in Code dirs or change %s", c.key, tok, rel, c.change)
				}
			}
		}
	}
	return nil
}
