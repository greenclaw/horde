package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/buildinfo"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestInitCreatesLayoutInMainCheckout(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"HORDE.md", "profile.md", "brief-template.md", "tasks"} {
		if _, err := os.Stat(filepath.Join(mainDir, ".horde", p)); err != nil {
			t.Errorf("missing .horde/%s: %v", p, err)
		}
	}
	if got := testkit.Read(t, filepath.Join(mainDir, ".horde", "HORDE.md")); got != hordeMD {
		t.Error("HORDE.md differs from the embedded template")
	}
	if status := testkit.Git(t, mainDir, "status", "--porcelain"); status != "" {
		t.Errorf(".horde/ must be excluded from git without touching tracked files, got status:\n%s", status)
	}
}

func TestInitRemovesRetiredProfileKeys(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	fresh := testkit.Read(t, profile)
	for _, key := range []string{"Default executor model:", "Use opus for:"} {
		if strings.Contains(fresh, key) {
			t.Errorf("fresh profile holds retired key %q:\n%s", key, fresh)
		}
	}
	old := strings.Replace(fresh, "## Executors\n", "## Executors\nDefault executor model: sonnet\nUse opus for: migrations <!-- c -->\n  continued note\n", 1)
	testkit.Write(t, profile, old)
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, profile); got != fresh {
		t.Errorf("retired lines not removed exactly; got:\n%s", got)
	}
	want := []string{
		"updated " + profile + ": removed retired key Default executor model: sonnet",
		"updated " + profile + ": removed retired key Use opus for: migrations <!-- c --> continued note",
	}
	if !slices.Equal(actions, want) {
		t.Errorf("actions = %q, want %q", actions, want)
	}
	if actions, err := initRepo(mainDir); err != nil || len(actions) != 0 {
		t.Errorf("second init: actions %v, err %v", actions, err)
	}
}

func TestInitPrintsRemovedKeysWhenExcludeFails(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if err := register(mainDir); err != nil { // --all reads the registry
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	exc := filepath.Join(mainDir, ".git", "info", "exclude")
	if err := os.Remove(exc); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(exc, 0o755); err != nil { // a directory: exclude cannot read it
		t.Fatal(err)
	}
	for _, args := range [][]string{{mainDir}, {"--all"}} {
		testkit.Write(t, profile, strings.Replace(testkit.Read(t, profile), "## Executors\n", "## Executors\nUse opus for: migrations\n", 1))
		var out, errOut bytes.Buffer
		if code := runInit(args, &out, &errOut); code != 1 {
			t.Errorf("init %v: exit %d, want 1; stderr %s", args, code, errOut.String())
		}
		want := "updated " + profile + ": removed retired key Use opus for: migrations"
		if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "up to date") {
			t.Errorf("init %v: stdout %q, want %q and no up to date", args, out.String(), want)
		}
	}
}

func TestInitLeavesProfileWithoutRetiredKeys(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	custom := testkit.Read(t, profile) + "Notes about opus: keep\n"
	testkit.Write(t, profile, custom)
	if actions, err := initRepo(mainDir); err != nil || len(actions) != 0 {
		t.Errorf("init on a profile without retired keys: actions %v, err %v", actions, err)
	}
	if got := testkit.Read(t, profile); got != custom {
		t.Errorf("profile without retired keys changed:\n%s", got)
	}
}

func TestInitFromWorktreeWritesToMainCheckout(t *testing.T) {
	mainDir, worktree := testkit.Repo(t)
	if _, err := initRepo(worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "HORDE.md")); err != nil {
		t.Errorf("HORDE.md must land in the main checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".horde")); !os.IsNotExist(err) {
		t.Errorf("the worktree must get no .horde of its own, stat err = %v", err)
	}
}

func TestSecondInitChangesNothing(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	exclude := testkit.Read(t, filepath.Join(mainDir, ".git", "info", "exclude"))
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 0 {
		t.Errorf("second init reported changes: %v", actions)
	}
	if again := testkit.Read(t, filepath.Join(mainDir, ".git", "info", "exclude")); again != exclude {
		t.Errorf("exclude file changed on the second run:\n%s", again)
	}
}

func TestProfileIsNeverOverwritten(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	testkit.Write(t, profile, "mine\n")
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, profile); got != "mine\n" {
		t.Errorf("profile.md was overwritten: %q", got)
	}
}

func TestManagedFileUpdatesOnlyWhenUnedited(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(mainDir, ".horde", "HORDE.md")

	// An older installed copy that nobody edited: the next init replaces it.
	old := "<!-- horde-version: 0 -->\nold text\n"
	testkit.Write(t, path, old)
	recordInstalled(t, mainDir, "HORDE.md", old)
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, path); got != hordeMD {
		t.Errorf("an unedited old HORDE.md must be updated; actions: %v", actions)
	}

	// A locally edited copy stays, and init says so.
	testkit.Write(t, path, hordeMD+"local note\n")
	actions, err = initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, path); got != hordeMD+"local note\n" {
		t.Error("a locally edited HORDE.md must not be touched")
	}
	if !strings.Contains(strings.Join(actions, "\n"), "edited locally") {
		t.Errorf("init must report the skipped file, got: %v", actions)
	}
}

// recordInstalled makes the install record claim that `content` is what init last wrote for `name`.
func recordInstalled(t *testing.T, mainDir, name, content string) {
	t.Helper()
	rec, err := loadRecord(filepath.Join(mainDir, ".horde"))
	if err != nil {
		t.Fatal(err)
	}
	rec[name] = repo.Sum(content)
	if err := saveRecord(filepath.Join(mainDir, ".horde"), rec); err != nil {
		t.Fatal(err)
	}
}

func TestInitOutsideGitFails(t *testing.T) {
	if _, err := initRepo(t.TempDir()); err == nil {
		t.Error("init outside a git repository must fail")
	}
}

// --- review fixes -----------------------------------------------------------

func hordeDir(mainDir string) string { return filepath.Join(mainDir, ".horde") }

// Decision 1.
func TestManagedTemplatesStartWithVersionMarker(t *testing.T) {
	for _, f := range managed {
		if v := versionOf(f.content); v < 1 {
			t.Errorf("%s: embedded template needs a first-line `<!-- horde-version: N -->` marker with N >= 1", f.name)
		}
	}
}

// Decision 1.
func TestNewerInstalledFileIsKeptAndReported(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(hordeDir(mainDir), "HORDE.md")
	newer := "<!-- horde-version: 99 -->\nfrom a newer binary\n"
	testkit.Write(t, path, newer)
	recordInstalled(t, mainDir, "HORDE.md", newer) // unedited, yet newer than this binary
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, path); got != newer {
		t.Errorf("a newer installed file was downgraded: %q", got)
	}
	want := "kept " + path + ": installed version 99 is newer than this binary's " + strconv.Itoa(versionOf(hordeMD))
	if !slices.Contains(actions, want) {
		t.Errorf("want action %q, got %v", want, actions)
	}
}

// Decision 1: an unedited file of the same version but different text is replaced (>=, not >).
func TestSameVersionUneditedFileIsReplaced(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(hordeDir(mainDir), "HORDE.md")
	old := "<!-- horde-version: " + strconv.Itoa(versionOf(hordeMD)) + " -->\nsame version, other text\n"
	testkit.Write(t, path, old)
	recordInstalled(t, mainDir, "HORDE.md", old)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, path); got != hordeMD {
		t.Error("an unedited same-version file must be replaced")
	}
}

// Decision 2.
func TestGitErrorsAreShown(t *testing.T) {
	_, err := initRepo(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("git's own stderr must be in the error, got %v", err)
	}

	_, err = initRepo(filepath.Join(t.TempDir(), "nope"))
	if err == nil || strings.Contains(err.Error(), "is not inside a git repository") || !strings.Contains(err.Error(), "nope") {
		t.Errorf("a missing directory must show git's complaint, not the generic one, got %v", err)
	}

	t.Setenv("PATH", t.TempDir())
	_, err = initRepo(t.TempDir())
	if err == nil || strings.Contains(err.Error(), "is not inside a git repository") || !strings.Contains(err.Error(), "executable file not found") {
		t.Errorf("an unstartable git must show the exec error, got %v", err)
	}
}

// Decision 3.
func TestBareRepositoryIsRejectedInEveryLayout(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{filepath.Join(base, "b.git"), filepath.Join(base, "bb", ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Git(t, dir, "init", "-q", "--bare")
		_, err := initRepo(dir)
		if err == nil || !strings.Contains(err.Error(), "bare") {
			t.Errorf("%s: want an error naming the bare repository, got %v", dir, err)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "bb", ".horde")); !os.IsNotExist(err) {
		t.Errorf("nothing may be created next to a bare .git directory, stat err = %v", err)
	}
}

// Decision 4: every write replaces the file (new inode) and leaves no temp file behind.
func TestWritesAreAtomic(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	h := hordeDir(mainDir)
	exclude := filepath.Join(mainDir, ".git", "info", "exclude")
	testkit.Write(t, exclude, "*.log") // no trailing newline
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	old := "<!-- horde-version: 0 -->\nold\n"
	testkit.Write(t, filepath.Join(h, "HORDE.md"), old)
	recordInstalled(t, mainDir, "HORDE.md", old)
	paths := []string{filepath.Join(h, "HORDE.md"), filepath.Join(h, recordName)}
	before := map[string]os.FileInfo{}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		before[p] = fi
	}
	// Re-arm the exclude file so init has to rewrite it.
	testkit.Write(t, exclude, "*.log")
	exFi, _ := os.Stat(exclude)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(before[p], fi) {
			t.Errorf("%s was rewritten in place, not replaced atomically", p)
		}
	}
	if fi, _ := os.Stat(exclude); os.SameFile(exFi, fi) {
		t.Error("info/exclude was rewritten in place, not replaced atomically")
	}
	for _, d := range []string{h, filepath.Dir(exclude)} {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), "tmp") {
				t.Errorf("temp file left behind in %s: %s", d, e.Name())
			}
		}
	}
}

// Done-when: exclude file without a trailing newline keeps its last line intact.
func TestExcludeWithoutTrailingNewline(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	exclude := filepath.Join(mainDir, ".git", "info", "exclude")
	testkit.Write(t, exclude, "*.log")
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, exclude); got != "*.log\n.horde/\n" {
		t.Errorf("exclude = %q", got)
	}
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, exclude); got != "*.log\n.horde/\n" {
		t.Errorf("exclude after second run = %q", got)
	}
}

// Decision 5: a lost installed.json must not turn untouched current files into "edited".
func TestLostRecordIsRefreshedForCurrentFiles(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(hordeDir(mainDir), recordName)
	if err := os.Remove(rec); err != nil {
		t.Fatal(err)
	}
	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 0 {
		t.Errorf("a lost record must be restored silently, got %v", actions)
	}
	got, err := loadRecord(hordeDir(mainDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range managed {
		if got[f.name] != repo.Sum(f.content) {
			t.Errorf("record for %s not restored: %q", f.name, got[f.name])
		}
	}
}

// Decision 6.
func TestStatErrorIsReturned(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("profile.md", profile); err != nil { // loops on itself: stat fails with ELOOP
		t.Fatal(err)
	}
	if _, err := initRepo(mainDir); err == nil {
		t.Error("a stat error other than not-exist must be returned")
	}
}

// Decision 6.
func TestCorruptRecordErrorNamesFullPath(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(hordeDir(mainDir), recordName)
	testkit.Write(t, rec, `{"HORDE.md": "ab`)
	_, err := initRepo(mainDir)
	if err == nil || !strings.Contains(err.Error(), rec) {
		t.Errorf("error must name %s, got %v", rec, err)
	}
}

// Decision 7.
func TestCLIArguments(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	const usage = "usage: horde init [dir]"
	cases := []struct {
		args       []string
		code       int
		wantOut    string // substring of stdout
		wantErr    string // substring of stderr
		wantCreate bool
	}{
		{[]string{"init", mainDir}, 0, "created", "", true},
		{[]string{"init", mainDir, "extra"}, 64, "", usage, false},
		{[]string{"init", "-h"}, 0, usage, "", false},
		{[]string{"init", "--help"}, 0, usage, "", false},
		{[]string{"-h"}, 0, usage, "", false},
		{[]string{"--help"}, 0, usage, "", false},
		{[]string{"--help"}, 0, "horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt]\n", "", false},
		{[]string{"frobnicate"}, 64, "", usage, false},
		{nil, 64, "", usage, false},
	}
	for _, c := range cases {
		os.RemoveAll(hordeDir(mainDir))
		var out, errb strings.Builder
		if code := run(c.args, &out, &errb); code != c.code {
			t.Errorf("%v: exit %d, want %d", c.args, code, c.code)
		}
		if !strings.Contains(out.String(), c.wantOut) || !strings.Contains(errb.String(), c.wantErr) {
			t.Errorf("%v: stdout %q stderr %q", c.args, out.String(), errb.String())
		}
		_, err := os.Stat(hordeDir(mainDir))
		if created := err == nil; created != c.wantCreate {
			t.Errorf("%v: .horde created = %v, want %v", c.args, created, c.wantCreate)
		}
	}
}

// --- fix round 1 -------------------------------------------------------------

// profile.md is created atomically: a dangling symlink in its place is replaced, not written through.
func TestProfileIsCreatedAtomically(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if err := os.MkdirAll(hordeDir(mainDir), 0o755); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	target := filepath.Join(t.TempDir(), "elsewhere.md")
	if err := os.Symlink(target, profile); err != nil {
		t.Fatal(err)
	}
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("profile.md was written through the symlink, stat err = %v", err)
	}
	if fi, err := os.Lstat(profile); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("profile.md must be a regular file, got %v, %v", fi, err)
	}
}

func TestUnreadableManagedFileIsAnError(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if err := os.MkdirAll(filepath.Join(hordeDir(mainDir), "HORDE.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := initRepo(mainDir); err == nil {
		t.Error("a managed path that cannot be read must be an error, not 'edited locally'")
	}
}

func TestCLIDirThenHelpIsUsageError(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	var out, errb strings.Builder
	if code := run([]string{"init", mainDir, "-h"}, &out, &errb); code != 64 {
		t.Errorf("exit %d, want 64", code)
	}
	if _, err := os.Stat(hordeDir(mainDir)); err == nil {
		t.Error("nothing may be created")
	}
}

func TestSymlinkedExcludeIsWrittenThrough(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	shared := filepath.Join(t.TempDir(), "shared-exclude")
	testkit.Write(t, shared, "*.log\n")
	exclude := filepath.Join(mainDir, ".git", "info", "exclude")
	if err := os.Remove(exclude); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, exclude); err != nil {
		t.Fatal(err)
	}
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(exclude); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the exclude symlink must stay a symlink, got %v, %v", fi, err)
	}
	if got := testkit.Read(t, shared); got != "*.log\n.horde/\n" {
		t.Errorf("shared file = %q", got)
	}
}

func TestSpacedVersionMarkerIsHonoured(t *testing.T) {
	if v := versionOf("<!--  horde-version:   7  -->\nx"); v != 7 {
		t.Errorf("versionOf = %d, want 7", v)
	}
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(hordeDir(mainDir), "HORDE.md")
	newer := "<!--  horde-version:   99  -->\nnewer\n"
	testkit.Write(t, path, newer)
	recordInstalled(t, mainDir, "HORDE.md", newer)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	if got := testkit.Read(t, path); got != newer {
		t.Errorf("a newer file with a spaced marker was rolled back: %q", got)
	}
}

func TestSubcommandHelp(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	const usagePrefix = "usage: horde init [dir]"

	subcommands := []struct {
		name      string
		wantUsage string
	}{
		{"report", usagePrefix},
		{"tasks", usagePrefix},
		{"close", usagePrefix},
		{"done", usagePrefix},
		{"adopt", usagePrefix},
		{"feedback", "usage: horde feedback"},
		{"handover", usagePrefix},
		{"ship", usagePrefix},
		{"digest", "usage: horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt] [--premise-state FILE]\n       horde digest --triage [--side personal] | --plist"},
		{"hook", usagePrefix},
		{"install", usagePrefix},
		{"version", usagePrefix},
		{"init", usagePrefix},
	}
	for _, sub := range subcommands {
		for _, flag := range []string{"-h", "--help"} {
			t.Run(sub.name+"_"+flag, func(t *testing.T) {
				var out, errb strings.Builder
				code := run([]string{sub.name, flag}, &out, &errb)
				if code != 0 {
					t.Errorf("run(%q, %q) exit %d, want 0 (stdout=%q stderr=%q)", sub.name, flag, code, out.String(), errb.String())
				}
				if !strings.HasPrefix(out.String(), sub.wantUsage) {
					t.Errorf("run(%q, %q) stdout = %q, want prefix %q", sub.name, flag, out.String(), sub.wantUsage)
				}
				if errb.Len() != 0 {
					t.Errorf("run(%q, %q) stderr = %q, want empty", sub.name, flag, errb.String())
				}
			})
		}
	}

	t.Run("hook_stop_help", func(t *testing.T) {
		var out, errb strings.Builder
		code := run([]string{"hook", "stop", "--help"}, &out, &errb)
		if code != 64 {
			t.Errorf("exit %d, want 64", code)
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		if !strings.Contains(errb.String(), usagePrefix) {
			t.Errorf("stderr = %q, want usage", errb.String())
		}
	})

	t.Run("feedback_later_arg_help", func(t *testing.T) {
		var out, errb strings.Builder
		code := run([]string{"feedback", "text with --help"}, &out, &errb)
		if code != 0 {
			t.Errorf("exit %d, want 0 (stderr=%q)", code, errb.String())
		}
		if strings.Contains(out.String(), usagePrefix) {
			t.Errorf("stdout = %q, must not print usage for later arg", out.String())
		}
	})
}

func TestProfileKeySyncAppendsMissingKeys(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hordeDir(mainDir), "profile.md")
	// Remove keys (TODO and non-TODO defaults) and keep custom values.
	existing := strings.Join([]string{
		"# Horde profile for this repository",
		"",
		"## Executors",
		"Executor agent types (an Agent call with one of these needs a brief): implementer",
		"",
		"## Plan critique",
		"Repository size class: small",
		"",
		"## Checks",
		"Tests: go test ./...",
		"Migrations: none",
		"",
		"## Live smoke",
		"Smoke skill or command: none",
		"",
		"## Ship",
		"Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none",
		"",
		"## Review",
		"Reviewer standard (what counts as a defect here): CLAUDE.md",
		"",
		"## Boundaries",
		"Shared files only the lead edits: main.go",
	}, "\n") + "\n"
	testkit.Write(t, profile, existing)

	actions, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	got := testkit.Read(t, profile)
	// Existing content must stay intact.
	if !strings.HasPrefix(got, existing) {
		t.Errorf("existing profile content was modified:\n%s", got)
	}
	// Missing keys must be appended; non-TODO defaults carry a TODO (default: <val>) hint.
	if !strings.Contains(got, "\nDelegation policy: TODO (default: every ticket goes to an executor; the coordinator does no ticket work)\n") {
		t.Errorf("missing Delegation policy key must preserve default hint:\n%s", got)
	}
	if !strings.Contains(got, "\nSetup: TODO,") {
		t.Errorf("missing Setup key must be appended:\n%s", got)
	}
	if !strings.Contains(got, "\nLint: TODO") {
		t.Errorf("missing Lint key must be appended:\n%s", got)
	}
	// Optional "Other:" key must not be appended.
	if strings.Contains(got, "\nOther:") {
		t.Errorf("Other: must not be treated as a required key:\n%s", got)
	}
	wantLint := "updated " + profile + ": added missing key Lint"
	wantPolicy := "updated " + profile + ": added missing key Delegation policy"
	if !slices.Contains(actions, wantLint) || !slices.Contains(actions, wantPolicy) {
		t.Errorf("actions = %v, want %q and %q", actions, wantLint, wantPolicy)
	}

	// Second init must be a no-op.
	actions2, err := initRepo(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions2) != 0 {
		t.Errorf("second init after sync reported changes: %v", actions2)
	}
}

func TestVersionFormat(t *testing.T) {
	oldVersion, oldCommit := buildinfo.Version, buildinfo.Commit
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit = oldVersion, oldCommit })

	cases := []struct {
		name    string
		version string
		commit  string
		want    string
	}{
		{"tag_and_commit", "v0.1.2", "abc1234", "v0.1.2 (abc1234)"},
		{"empty_version", "", "abc1234", "abc1234"},
		{"version_equals_commit", "abc1234", "abc1234", "abc1234"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buildinfo.Version, buildinfo.Commit = c.version, c.commit
			var out, errb strings.Builder
			if code := run([]string{"version"}, &out, &errb); code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errb.String())
			}
			if got := strings.TrimSpace(out.String()); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
