package repo

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestParseRegenerable(t *testing.T) {
	for profile, want := range map[string]Regenerable{
		"":                                  {},
		"Regenerable: none <!-- c -->\n":    {},
		"Regenerable: TODO (default: none)": {},
		"- Regenerable: gen.txt -> ./scripts/gen.sh --all <!-- c -->\n": {"gen.txt", "./scripts/gen.sh --all"},
		"Regenerable: ./cfg/pyproject.toml -> make baseline":            {"cfg/pyproject.toml", "make baseline"},
		"Regenerable: `gen.txt -> a -> b`":                              {"gen.txt", "a -> b"},
	} {
		got, err := ParseRegenerable([]byte(profile))
		if err != nil || got != want {
			t.Errorf("%q: %+v, %v; want %+v", profile, got, err, want)
		}
	}
	for v, want := range map[string]string{
		"gen.txt":             "no \" -> \"",
		"gen.txt->x":          "no \" -> \"",
		"/abs/gen.txt -> x":   "absolute",
		"../gen.txt -> x":     "..",
		"a/../../g -> x":      "..",
		"a/../g -> x":         "..",
		"gen*.txt -> x":       "glob",
		"gen[1].txt -> x":     "glob",
		" -> x":               "no \" -> \"",
		"'' -> x":             "no path",
		". -> x":              "no path",
		"gen.txt ->  <!---->": "no \" -> \"",
	} {
		_, err := ParseRegenerable([]byte("Regenerable: " + v + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error naming %q", v, err, want)
		}
	}
}

func TestGitConfigEnv(t *testing.T) {
	kv := [][2]string{{"core.hooksPath", "/dev/null"}, {"core.pager", "cat"}}
	env, err := GitConfigEnv([]string{"A=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=x.y", "GIT_CONFIG_VALUE_0=z"}, kv)
	want := []string{"A=1", "GIT_CONFIG_KEY_0=x.y", "GIT_CONFIG_VALUE_0=z", "GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1=/dev/null",
		"GIT_CONFIG_KEY_2=core.pager", "GIT_CONFIG_VALUE_2=cat", "GIT_CONFIG_COUNT=3"}
	if err != nil || !slices.Equal(env, want) {
		t.Errorf("%q %v", env, err)
	}
	if env, err := GitConfigEnv([]string{"A=1"}, kv[:1]); err != nil || !slices.Equal(env, []string{"A=1", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/dev/null", "GIT_CONFIG_COUNT=1"}) {
		t.Errorf("%q %v", env, err)
	}
	if _, err := GitConfigEnv([]string{"GIT_CONFIG_COUNT=x"}, kv); err == nil {
		t.Error("a count that is not a number passed")
	}
}

// HandMerges names the merges somebody decided, not git's own, and git show --remerge-diff has a patch for each.
func TestHandMerges(t *testing.T) {
	for name, c := range map[string]struct {
		branches []string // merged into task, whose a.txt says "task"
		put      string   // a.txt after the merge, "" when git's own result is committed
		hand     bool
		err      string
	}{
		"git's own":                     {[]string{"clean"}, "", false, ""},
		"a clean merge changed by hand": {[]string{"clean"}, "by hand\n", true, ""},
		"a conflict resolved":           {[]string{"edit"}, "both\n", true, ""},
		"a deletion of the base undone": {[]string{"gone"}, "task\n", true, ""}, // the tree git leaves is the committed one
		"three parents":                 {[]string{"clean", "third"}, "", false, "has 3 parents"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			git := func(args ...string) string {
				return testkit.Git(t, dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
			}
			put := func(file, content string) {
				testkit.Write(t, filepath.Join(dir, file), content)
				git("add", file)
			}
			git("init", "-q", "-b", "main")
			put("a.txt", "a\n")
			git("commit", "-q", "-m", "init")
			for _, b := range []string{"clean", "third", "edit", "gone", "task"} {
				git("checkout", "-q", "-b", b, "main")
				switch b {
				case "gone":
					git("rm", "-q", "a.txt")
				case "edit", "task":
					put("a.txt", b+"\n")
				default:
					put(b+".txt", "x\n")
				}
				git("commit", "-q", "-m", b)
			}
			merge := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "--no-commit", "--no-ff"}, c.branches...)...)
			if err := merge.Run(); (err != nil) != (c.branches[0] == "edit" || c.branches[0] == "gone") {
				t.Fatalf("merge: %v", err)
			}
			if c.put != "" {
				put("a.txt", c.put)
			}
			git("commit", "-q", "-m", "m")
			hand, err := HandMerges(dir, "main..task")
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("%v %v", hand, err)
				}
				return
			}
			if err != nil || (len(hand) == 1) != c.hand {
				t.Fatalf("%v %v", hand, err)
			}
			if c.hand && !strings.Contains(git("show", "--remerge-diff", hand[0]), "diff --git a/a.txt b/a.txt") {
				t.Errorf("no patch: %s", git("show", "--remerge-diff", hand[0]))
			}
		})
	}
}

// Each side of the arrow is unquoted by itself, the command only of backticks: in them sh would run the command and then
// its output as a second one, while other quotes mean to sh what the owner's window shows.
func TestParseRegenerableUnquotesEachPart(t *testing.T) {
	for v, want := range map[string]Regenerable{
		"`a.txt` -> `make gen`":     {Path: "a.txt", Command: "make gen"},
		"`a.txt -> make gen`":       {Path: "a.txt", Command: "make gen"},
		"a.txt -> \"./my gen\"":     {Path: "a.txt", Command: "\"./my gen\""}, // one program path with a space
		"a.txt -> 'make gen; b'":    {Path: "a.txt", Command: "'make gen; b'"},
		"`a.txt` -> `make \"a b\"`": {Path: "a.txt", Command: "make \"a b\""},
		"a.txt -> \"my gen\" 'x'":   {Path: "a.txt", Command: "\"my gen\" 'x'"},
		"a.txt -> `a` && echo `b`":  {Path: "a.txt", Command: "`a` && echo `b`"},
	} {
		if got, err := ParseRegenerable([]byte("Regenerable: " + v + "\n")); err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", v, got, err, want)
		}
	}
}
