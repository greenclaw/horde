package horde

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestUnquotedGlob(t *testing.T) {
	for cmd, want := range map[string]string{
		"rg foo -g !*.md":              "!*.md",
		"rg foo -g '!*.md'":            "",
		"rg foo -g \"!*.md\"":          "",
		"go test ./...":                "",
		"ls a\\*b":                     "",
		"ls a*b c?":                    "a*b",
		"echo $(ls *.go) x":            "",
		"[ -f x ] && ls f[ab]":         "f[ab]",
		"ls f[ab]":                     "f[ab]",
		"git push -u origin <branch>":  "",
		"test $? -eq 0":                "",
		"echo $* $# ${v%*.go} ${x:-*}": "",
		"echo $(echo \")\") ls *.md":   "*.md",
		"echo $(echo \"(\") ls *.md":   "*.md",
		"x;ls *.go":                    "*.go",
		"[[ x == a* ]]":                "",
		"echo `ls *.go` $((2*3))":      "",
		"ls a*) *.go":                  "a*",
	} {
		if got := unquotedGlob(cmd); got != want {
			t.Errorf("unquotedGlob(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestLaunchWarnsOnUnquotedGlob(t *testing.T) {
	_, _, task := launchRepo(t)
	p := filepath.Join(task, "brief.md")
	b := testkit.Read(t, p)
	b = strings.Replace(b, "## Done when\n", "## Done when\n- `rg foo -g !*.md`\n- `rg foo -g '!*.md'`\n- `go test ./...`\n", 1)
	testkit.Write(t, p, b)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	want := "launch: warning: Done-when command \"rg foo -g !*.md\" has an unquoted glob !*.md: zsh stops with \"no matches found\" when nothing matches; quote it\n"
	if !strings.Contains(errb.String(), want) || strings.Count(errb.String(), "unquoted glob") != 1 {
		t.Errorf("stderr = %q, want exactly the line %q", errb.String(), want)
	}
}

func TestAdoptWarnsOnUnquotedGlob(t *testing.T) {
	var out bytes.Buffer
	info, err := report.ParseBrief(writeBrief(t, "## Done when\n- `rg foo -g !*.md`\n"))
	if err != nil {
		t.Fatal(err)
	}
	reportGlobs("adopt", info, &out)
	if want := "adopt: warning: Done-when command \"rg foo -g !*.md\" has an unquoted glob !*.md:"; !strings.HasPrefix(out.String(), want) {
		t.Errorf("out = %q", out.String())
	}
}

func writeBrief(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "brief.md")
	testkit.Write(t, p, "# T\n\n"+body)
	return p
}
