package repo

import (
	"slices"
	"strings"
	"testing"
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
