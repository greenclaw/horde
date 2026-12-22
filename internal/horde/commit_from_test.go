package horde

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// fromDir is a directory of the lead's finished files, laid out as the repository.
func fromDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, p, content)
	}
	return dir
}

// snapshot is every path of the tree with its mode and content or link target, the index entries and HEAD.
func (r *doneRig) snapshot() string {
	r.t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(r.tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var content []byte
		switch {
		case info.Mode().IsRegular():
			content, err = os.ReadFile(p)
		case info.Mode()&fs.ModeSymlink != 0:
			var to string
			to, err = os.Readlink(p)
			content = []byte(to)
		}
		fmt.Fprintf(&b, "%s %s %q\n", p, info.Mode(), content)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return b.String() + testkit.Git(r.t, r.tree, "ls-files", "-s") + "\n" + testkit.Git(r.t, r.tree, "ls-files", "-v") + "\n" + testkit.Git(r.t, r.tree, "rev-parse", "HEAD")
}

// commitDocs puts docs files on the task branch past the accepted head, as an earlier horde commit would.
func (r *doneRig) commitDocs(files map[string]string) {
	r.t.Helper()
	r.put(files)
	testkit.Git(r.t, r.tree, "add", "-A")
	testkit.Git(r.t, r.tree, "commit", "-qm", "docs: before")
}

func TestCommitFromReplacesAndCreatesAndShips(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/guide.md": "one\ntwo\n", "docs/same.md": "same\n"})
	if err := os.Chmod(filepath.Join(r.tree, "docs/guide.md"), 0o755); err != nil { // #nosec G302 -- the mode is what the test checks
		t.Fatal(err)
	}
	testkit.Git(t, r.tree, "commit", "-qam", "docs: mode")
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Link(filepath.Join(r.tree, "docs/guide.md"), outside); err != nil {
		t.Fatal(err)
	}
	before := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	from := fromDir(t, map[string]string{"docs/guide.md": "one\nthree\nfour\n", "docs/sub/deep/[n] é.md": "new\n", "docs/same.md": "same\n"})
	code, out := horde(t, "commit", "--from", from, r.task, "-m", "docs: guide")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	tip := testkit.Git(t, r.main, "rev-parse", r.branch)
	if testkit.Git(t, r.main, "rev-parse", tip+"^") != before {
		t.Fatalf("not one commit over %s", before)
	}
	want := fmt.Sprintf("committed %.12s on %s: 2 path(s); not pushed\n+2 -1 docs/guide.md\n+1 -0 docs/sub/deep/[n] é.md\n", tip, r.branch)
	if out != want {
		t.Errorf("output %q\nwant   %q", out, want)
	}
	for rel, mode := range map[string]fs.FileMode{"docs/guide.md": 0o755, "docs/sub/deep/[n] é.md": 0o644} {
		info, err := os.Stat(filepath.Join(r.tree, rel))
		if err != nil || info.Mode() != mode {
			t.Errorf("%s: mode %v, %v", rel, info, err)
		}
		if got, want := testkit.Read(t, filepath.Join(r.tree, rel)), testkit.Read(t, filepath.Join(from, rel)); got != want {
			t.Errorf("%s: %q", rel, got)
		}
	}
	if got := testkit.Read(t, outside); got != "one\ntwo\n" {
		t.Errorf("written through a hard link: %q", got)
	}
	if st := testkit.Git(t, r.tree, "status", "--porcelain"); st != "" {
		t.Errorf("tree left dirty: %s", st)
	}
	if code, out := horde(t, "ship", "--check", r.task); code != 0 || !strings.HasPrefix(out, "ready: ") {
		t.Errorf("ship --check: %d %s", code, out)
	}
}

func TestCommitFromRefusals(t *testing.T) {
	ok := map[string]string{"docs/a.md": "lead\n"}
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, want string
		files      map[string]string
		setup      func(t *testing.T, r *doneRig, from string)
	}{
		{"tree not clean", "is not clean (docs/late.md)", ok, func(t *testing.T, r *doneRig, _ string) {
			r.put(map[string]string{"docs/late.md": "late\n"})
		}},
		{"path outside", "pkg/x.go is outside Post-accept paths (docs/**)", map[string]string{"docs/a.md": "lead\n", "pkg/x.go": "x\n"}, nil},
		{"symlink in dir", "docs/l.md is not a regular file", ok, func(t *testing.T, r *doneRig, from string) {
			link(t, "a.md", filepath.Join(from, "docs/l.md"))
		}},
		{"symlinked directory in dir", "docs/d is not a regular file", ok, func(t *testing.T, r *doneRig, from string) {
			link(t, t.TempDir(), filepath.Join(from, "docs/d"))
		}},
		{"empty dir", "nothing to commit", nil, nil},
		{"all equal", "nothing to commit", map[string]string{"docs/a.md": "tree\n"}, nil},
		{"dir missing", "no such file", ok, func(t *testing.T, r *doneRig, from string) {
			if err := os.Rename(from, from+".gone"); err != nil {
				t.Fatal(err)
			}
		}},
		{"git component", "docs/.GIT: a .git path", map[string]string{"docs/.GIT/config": "x\n"}, nil},
		{"ignored", "docs/x.log: git ignores it", map[string]string{"docs/a.md": "lead\n", "docs/x.log": "x\n"}, func(t *testing.T, r *doneRig, _ string) {
			testkit.Write(t, filepath.Join(r.main, ".git", "info", "exclude"), ".horde/\n.worktrees/\n*.log\n")
		}},
		{"ignored and equal on disk", "docs/x.log: git ignores it", map[string]string{"docs/a.md": "lead\n", "docs/x.log": "x\n"}, func(t *testing.T, r *doneRig, _ string) {
			testkit.Write(t, filepath.Join(r.main, ".git", "info", "exclude"), ".horde/\n.worktrees/\n*.log\n")
			r.put(map[string]string{"docs/x.log": "x\n"})
		}},
		{"target is a symlink", "docs/l.md in the tree is a symlink", map[string]string{"docs/l.md": "lead\n"}, func(t *testing.T, r *doneRig, _ string) {
			link(t, "a.md", filepath.Join(r.tree, "docs/l.md"))
			testkit.Git(t, r.tree, "add", "-A")
			testkit.Git(t, r.tree, "commit", "-qm", "docs: link")
		}},
		{"target is a directory", "docs/d in the tree is not a regular file", map[string]string{"docs/d": "lead\n"}, func(t *testing.T, r *doneRig, _ string) {
			r.commitDocs(map[string]string{"docs/d/x.md": "x\n"})
		}},
		{"parent is a file", "docs/a.md in the tree is not a directory", map[string]string{"docs/a.md/x.md": "lead\n"}, nil},
		{"line ends only", "docs/a.md: git sees no change, the file differs only in what git normalizes (line ends)", map[string]string{"docs/a.md": "tree\r\n"}, func(t *testing.T, r *doneRig, _ string) {
			r.commitDocs(map[string]string{"docs/.gitattributes": "*.md text\n"})
		}},
		{"assume-unchanged, equal on disk", "docs/a.md: flagged assume-unchanged or skip-worktree", map[string]string{"docs/a.md": "lead\n", "docs/b.md": "lead\n"}, func(t *testing.T, r *doneRig, _ string) {
			testkit.Git(t, r.tree, "update-index", "--assume-unchanged", "docs/a.md")
			r.put(map[string]string{"docs/a.md": "lead\n"})
		}},
		{"skip-worktree target", "docs/a.md: flagged assume-unchanged or skip-worktree", ok, func(t *testing.T, r *doneRig, _ string) {
			testkit.Git(t, r.tree, "update-index", "--skip-worktree", "docs/a.md")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := commitRig(t, commitProfile)
			r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
			from := fromDir(t, tc.files)
			if tc.setup != nil {
				tc.setup(t, r, from)
			}
			before := r.snapshot()
			var out, errb strings.Builder
			code := run([]string{"commit", r.task, "--from", from, "-m", "docs: x"}, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), tc.want) || strings.Count(errb.String(), "\n") != 1 || out.String() != "" {
				t.Errorf("want exit 1 and one stderr line with %q; got %d\nstdout: %s\nstderr: %s", tc.want, code, out.String(), errb.String())
			}
			if after := r.snapshot(); after != before {
				t.Errorf("tree, index or HEAD changed:\n%s\nwas:\n%s", after, before)
			}
		})
	}
}

// The executor can write the tree: a directory it turned into a symlink is not written through.
func TestCommitFromWritesNothingThroughASymlinkedDirectory(t *testing.T) {
	r := commitRig(t, commitProfile)
	out := t.TempDir()
	testkit.Write(t, filepath.Join(out, "a.md"), "outside\n")
	if err := os.MkdirAll(filepath.Join(r.tree, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(r.tree, "docs", "sub")); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-qm", "docs: link")
	before := r.snapshot()
	code, msg := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, map[string]string{"docs/sub/a.md": "lead\n", "docs/sub/b.md": "lead\n"}))
	if code != 1 || !strings.Contains(msg, "docs/sub in the tree is a symlink") {
		t.Errorf("%d %s", code, msg)
	}
	if got := testkit.Read(t, filepath.Join(out, "a.md")); got != "outside\n" {
		t.Errorf("written through: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(out, "b.md")); err == nil {
		t.Error("created through the symlink")
	}
	if after := r.snapshot(); after != before {
		t.Errorf("changed:\n%s\nwas:\n%s", after, before)
	}
}

// On a filesystem that folds case, docs/A.md would land on docs/a.md.
func TestCommitFromRefusesAnotherSpelling(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/sub/a.md": "tree\n"})
	if _, err := os.Stat(filepath.Join(r.tree, "docs/sub/A.md")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	before := r.snapshot()
	for rel, want := range map[string]string{"docs/sub/A.md": "docs/sub/A.md", "docs/Sub/b.md": "docs/Sub"} {
		code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, map[string]string{rel: "lead\n"}))
		if code != 1 || !strings.Contains(out, want+" is spelled differently in the tree") {
			t.Errorf("%s: %d %s", rel, code, out)
		}
	}
	if after := r.snapshot(); after != before {
		t.Errorf("changed:\n%s\nwas:\n%s", after, before)
	}
}

func TestCommitFromFailureRestoresTheTree(t *testing.T) {
	files := map[string]string{"docs/a.md": "lead\n", "docs/new/dir/b.md": "new\n"}
	t.Run("commit fails", func(t *testing.T) {
		r := commitRig(t, commitProfile)
		r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
		before := r.snapshot()
		t.Setenv("GIT_AUTHOR_NAME", "") // git commit: empty ident name not allowed
		code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, files))
		if code != 1 || !strings.Contains(out, "git commit in ") || !strings.Contains(out, "its index and files are restored") {
			t.Errorf("%d %s", code, out)
		}
		if after := r.snapshot(); after != before {
			t.Errorf("changed:\n%s\nwas:\n%s", after, before)
		}
	})
	t.Run("write fails", func(t *testing.T) {
		r := commitRig(t, commitProfile)
		r.commitDocs(map[string]string{"docs/a.md": "tree\n", "docs/z/z.md": "tree\n"})
		z := filepath.Join(r.tree, "docs/z")
		if err := os.Chmod(z, 0o555); err != nil { // #nosec G302 -- a directory the write must fail in
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(z, 0o755) }) // #nosec G302 -- so TempDir can be removed
		before := r.snapshot()
		code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from",
			fromDir(t, map[string]string{"docs/a.md": "lead\n", "docs/new/b.md": "new\n", "docs/z/z.md": "lead\n"}))
		if code != 1 || !strings.Contains(out, "docs/z/") || !strings.Contains(out, "its index and files are restored") {
			t.Errorf("%d %s", code, out)
		}
		if after := r.snapshot(); after != before {
			t.Errorf("changed:\n%s\nwas:\n%s", after, before)
		}
	})
	t.Run("restore fails", func(t *testing.T) {
		r := commitRig(t, commitProfile)
		r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
		docs := filepath.Join(r.tree, "docs")
		fakeGit(t, `"commit -q"*`, "chmod 555 '"+docs+"'; echo broke >&2; exit 1")
		t.Cleanup(func() { _ = os.Chmod(docs, 0o755) }) // #nosec G302 -- so TempDir can be removed
		code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, map[string]string{"docs/a.md": "lead\n"}))
		if code != 1 || !strings.Contains(out, "left changed: docs/a.md") || strings.Contains(out, "files are restored") {
			t.Errorf("%d %s", code, out)
		}
	})
}

// Flagged files outside --from (a sparse checkout, a local config file) do not matter: a failed commit keeps their flags,
// and the next one goes through.
func TestCommitFromLeavesOtherFilesFlags(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/a.md": "tree\n", "docs/z.md": "z\n"})
	testkit.Git(t, r.tree, "update-index", "--skip-worktree", "b.txt")
	testkit.Git(t, r.tree, "update-index", "--assume-unchanged", "docs/z.md")
	before := r.snapshot()
	from := fromDir(t, map[string]string{"docs/a.md": "lead\n", "docs/[az].md": "new\n"})
	author := os.Getenv("GIT_AUTHOR_NAME")
	t.Setenv("GIT_AUTHOR_NAME", "") // git commit: empty ident name not allowed
	if code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", from); code != 1 || !strings.Contains(out, "its index and files are restored") {
		t.Errorf("%d %s", code, out)
	}
	if after := r.snapshot(); after != before {
		t.Errorf("changed:\n%s\nwas:\n%s", after, before)
	}
	t.Setenv("GIT_AUTHOR_NAME", author)
	if code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", from); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Git(t, r.tree, "ls-files", "-v"); got != "H a.txt\nS b.txt\nH docs/[az].md\nH docs/a.md\nh docs/z.md" {
		t.Errorf("flags after the commit:\n%s", got)
	}
}

// fakeGit runs script for the git calls whose arguments match the shell pattern, before or instead of the real git.
func fakeGit(t *testing.T, pattern, script string) {
	t.Helper()
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\ncase \"$*\" in "+pattern+") "+script+" ;; esac\nexec \"$REAL_GIT\" \"$@\"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

// git commit can fail after it moved HEAD: putting the old files back would leave them as edits over the new commit.
func TestCommitFromKeepsACommitThatFailedLate(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
	before := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	fakeGit(t, `"commit -q"*`, `"$REAL_GIT" "$@"; echo late >&2; exit 1`)
	code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, map[string]string{"docs/a.md": "lead\n"}))
	tip := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	if tip == before {
		t.Fatal("the fake did not commit")
	}
	if code != 1 || !strings.Contains(out, "HEAD moved") || !strings.Contains(out, tip[:12]) || strings.Contains(out, "restored") {
		t.Errorf("%d %s", code, out)
	}
	if st := testkit.Git(t, r.tree, "status", "--porcelain"); st != "" {
		t.Errorf("the new commit's tree is dirty: %s", st)
	}
}

// An interrupt before git commit finished puts everything back instead of ending the process halfway.
func TestCommitFromInterruptRestores(t *testing.T) {
	for name, f := range map[string][2]string{
		"during add":    {`*" add -A "*`, `kill -INT $PPID; sleep 0.3`},
		"during commit": {`"commit -q"*`, `kill -INT $PPID; sleep 0.3; exit 130`},
	} {
		t.Run(name, func(t *testing.T) {
			r := commitRig(t, commitProfile)
			r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
			before := r.snapshot()
			fakeGit(t, f[0], f[1])
			code, out := horde(t, "commit", r.task, "-m", "docs: x", "--from", fromDir(t, map[string]string{"docs/a.md": "lead\n", "docs/n/b.md": "new\n"}))
			if code != 1 || !strings.Contains(out, "its index and files are restored") {
				t.Errorf("%d %s", code, out)
			}
			if after := r.snapshot(); after != before {
				t.Errorf("changed:\n%s\nwas:\n%s", after, before)
			}
		})
	}
}

// A directory the executor swaps for a symlink inside the tree after the check is not followed, by write or by undo.
func TestCommitFromDirectorySwappedAfterTheCheck(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/sub/a.md": "tree\n", "docs/other/a.md": "other\n"})
	sub, other := filepath.Join(r.tree, "docs/sub"), filepath.Join(r.tree, "docs/other/a.md")
	swap := func() {
		t.Helper()
		if err := os.Rename(sub, sub+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("other", sub); err != nil {
			t.Fatal(err)
		}
	}
	for name, late := range map[string]bool{"before write": false, "before undo": true} {
		l, err := planFrom(fromDir(t, map[string]string{"docs/sub/a.md": "lead\n"}), r.tree, []string{"docs/**"})
		if err != nil {
			t.Fatal(name, err)
		}
		if !late {
			swap()
		}
		err = l.write(t.Context())
		if late {
			if err != nil {
				t.Fatal(name, err)
			}
			swap()
			if left := l.undo(); !slices.Equal(left, []string{"docs/sub/a.md"}) {
				t.Errorf("%s: left %q", name, left)
			}
		} else if err == nil || !strings.Contains(err.Error(), "docs/sub in the tree is no longer a directory") {
			t.Errorf("%s: %v", name, err)
		}
		l.tree.Close()
		if got := testkit.Read(t, other); got != "other\n" {
			t.Errorf("%s: written through: %q", name, got)
		}
		if err := errors.Join(os.Remove(sub), os.Rename(sub+".moved", sub)); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, r.tree, "checkout", "-q", "--", "docs/sub/a.md")
	}
}

// A temporary file a failed write could not remove is retried by undo, and named when it stays.
func TestCommitFromUndoNamesAStrayTemporaryFile(t *testing.T) {
	r := commitRig(t, commitProfile)
	r.commitDocs(map[string]string{"docs/a.md": "tree\n"})
	l, err := planFrom(fromDir(t, map[string]string{"docs/a.md": "lead\n"}), r.tree, []string{"docs/**"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.tree.Close()
	docs := filepath.Join(r.tree, "docs")
	r.put(map[string]string{"docs/.horde-commit-1.tmp": "x"})
	l.stray = []string{"docs/.horde-commit-1.tmp"}
	if err := os.Chmod(docs, 0o555); err != nil { // #nosec G302 -- a directory the removal must fail in
		t.Fatal(err)
	}
	left := l.undo()
	if err := os.Chmod(docs, 0o755); err != nil { // #nosec G302 -- back to what it was
		t.Fatal(err)
	}
	if !slices.Equal(left, l.stray) {
		t.Errorf("left %q", left)
	}
	if left := l.undo(); len(left) != 0 || testkit.Git(t, r.tree, "status", "--porcelain") != "" {
		t.Errorf("second undo left %q", left)
	}
}

func TestCommitFromUsage(t *testing.T) {
	r := commitRig(t, commitProfile)
	from := fromDir(t, map[string]string{"docs/a.md": "a\n"})
	for _, args := range [][]string{{r.task, "--from", from}, {r.task, "-m", "x", "--from"}, {r.task, "-m", "x", "--from", ""},
		{r.task, "-m", "x", "--from", from, "--from", from}, {"--from", from, "-m", "x"}, {r.task, "-m", "x", "-m", "y"}} {
		if code, out := horde(t, append([]string{"commit"}, args...)...); code != 64 || !strings.Contains(out, "[--from <dir>]") {
			t.Errorf("%q: %d %s", args, code, out)
		}
	}
	if code, out := horde(t, "commit", "-m", "docs: x", "--from", from, r.task); code != 0 {
		t.Errorf("-m first: %d %s", code, out)
	}
}
