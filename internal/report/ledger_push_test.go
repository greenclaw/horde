package report

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// pushProblems runs the ledger rules from the worktree (branch "wt") on one passed command check.
func pushProblems(t *testing.T, check string, rows ...Entry) []string {
	t.Helper()
	mainDir, wt := testkit.Repo(t)
	for i := range rows {
		rows[i].Cmd = strings.NewReplacer("{wt}", wt, "{main}", mainDir).Replace(rows[i].Cmd)
		switch rows[i].Tree {
		case "main":
			rows[i].Tree = TreeRoot(mainDir)
		default:
			rows[i].Tree = TreeRoot(wt)
		}
	}
	var lines []string
	for _, e := range rows {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	ledger := filepath.Join(t.TempDir(), "S.jsonl")
	testkit.Write(t, ledger, strings.Join(lines, "\n")+"\n")
	t.Chdir(wt)
	dw := []any{map[string]any{"check": check, "kind": "command", "result": "pass"}}
	return ledgerProblems(t.TempDir(), dw, []string{ledger}, false, "", nil, "", map[string]int{normalise(check): 0})
}

func row(tree, cmd string) Entry {
	exit := 0
	return Entry{TS: time.Now(), OK: true, Exit: &exit, Cmd: cmd, Tree: tree}
}

func TestPushNamingTheBranchSatisfiesPushCheck(t *testing.T) {
	for _, c := range []struct {
		name, check string
		rows        []Entry
		pass        bool
	}{
		{"own branch", "git push -u origin", []Entry{row("", "git push -u origin wt")}, true},
		{"own branch, hook wrapper", "git push -u origin", []Entry{row("", hookWrap("git push -u origin wt"))}, true},
		{"--set-upstream", "git push --set-upstream origin", []Entry{row("", "git push --set-upstream origin wt")}, true},
		{"--set-upstream check, -u run", "git push --set-upstream origin", []Entry{row("", "git push -u origin wt")}, true},
		{"-u check, --set-upstream run", "git push -u origin", []Entry{row("", "git push --set-upstream origin wt")}, true},
		{"cd chain, relative dir in the tree", "git push -u origin", []Entry{row("", "cd sub && git push -u origin wt")}, true},
		{"the plain form still counts", "git push -u origin", []Entry{row("", "git push -u origin")}, true},
		{"single-quoted branch", "git push -u origin", []Entry{row("", "git push -u origin 'wt'")}, true},
		{"double-quoted branch", "git push -u origin", []Entry{row("", `git push -u origin "wt"`)}, true},
		{"quoted branch, --set-upstream run", "git push -u origin", []Entry{row("", "git push --set-upstream origin 'wt'")}, true},
		{"quoted other branch", "git push -u origin", []Entry{row("", "git push -u origin 'other'")}, false},
		{"quoted HEAD", "git push -u origin", []Entry{row("", "git push -u origin 'HEAD'")}, false},
		{"mixed quoting inside the word", "git push -u origin", []Entry{row("", "git push -u origin 'w'\"t\"")}, true},
		{"quote in the middle", "git push -u origin", []Entry{row("", "git push -u origin w'x'")}, false},
		{"adjacent quotes join", "git push -u origin", []Entry{row("", "git push -u origin 'w't")}, true},
		{"backslash escape", "git push -u origin", []Entry{row("", "git push -u origin w\\t")}, true},
		{"quote chars kept literally", "git push -u origin", []Entry{row("", "git push -u origin \"w'x'\"")}, false},
		{"quoted placeholder check", "git push -u origin <branch>", []Entry{row("", "git push -u origin 'wt'")}, true},
		{"set-upstream check, double-quoted run", "git push --set-upstream origin", []Entry{row("", `git push -u origin "wt"`)}, true},
		{"another branch", "git push -u origin", []Entry{row("", "git push -u origin other")}, false},
		{"HEAD form", "git push -u origin", []Entry{row("", "git push -u origin HEAD")}, false},
		{"chained", "git push -u origin", []Entry{row("", "git add -A && git push -u origin wt")}, false},
		{"piped", "git push -u origin", []Entry{row("", "git push -u origin wt | tail -1")}, false},
		{"another tree", "git push -u origin", []Entry{row("main", "git push -u origin wt")}, false},
		{"failed", "git push -u origin", []Entry{func() Entry { e := row("", "git push -u origin wt"); one := 1; e.Exit, e.OK = &one, false; return e }()}, false},
		{"no tolerance for other commands", "git push origin", []Entry{row("", "git push origin wt")}, false},
		{"placeholder <your task branch>", "git push -u origin <your task branch>", []Entry{row("", "git push -u origin wt")}, true},
		{"placeholder <branch>", "git push -u origin <branch>", []Entry{row("", "git push -u origin wt")}, true},
		{"placeholder, --set-upstream", "git push --set-upstream origin <branch>", []Entry{row("", "git push -u origin wt")}, true},
		{"placeholder, another branch", "git push -u origin <branch>", []Entry{row("", "git push -u origin other")}, false},
		{"placeholder, HEAD form", "git push -u origin <branch>", []Entry{row("", "git push -u origin HEAD")}, false},
		{"placeholder, chained", "git push -u origin <branch>", []Entry{row("", "git add -A && git push -u origin wt")}, false},
		{"two placeholders", "git push -u origin <remote> <branch>", []Entry{row("", "git push -u origin wt")}, false},
		{"placeholder on another command", "git push origin <branch>", []Entry{row("", "git push origin wt")}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := pushProblems(t, c.check, c.rows...)
			if c.pass != (len(p) == 0) {
				t.Errorf("pass=%v, problems: %q", c.pass, p)
			}
		})
	}
}

// git -C <dir> <rest> counts as git <rest> under the go -C directory rule ({wt}: the checked tree, {main}: another tree).
func TestGitDashCCountsAsPlainGit(t *testing.T) {
	for _, c := range []struct {
		name, check, cmd string
		pass             bool
	}{
		{"push, own tree, own branch", "git push -u origin", "git -C {wt} push -u origin wt", true},
		{"push, quoted own tree", "git push -u origin", "git -C '{wt}' push -u origin wt", true},
		{"push --set-upstream, own tree", "git push -u origin", "git -C {wt} push --set-upstream origin wt", true},
		{"push placeholder check, own tree", "git push -u origin <branch>", "git -C {wt} push -u origin wt", true},
		{"push, another tree's path", "git push -u origin", "git -C {main} push -u origin wt", false},
		{"push, own tree, another branch", "git push -u origin", "git -C {wt} push -u origin other", false},
		{"push, own tree, HEAD form", "git push -u origin", "git -C {wt} push -u origin HEAD", false},
		{"push, own tree, chained", "git push -u origin", "git add -A && git -C {wt} push -u origin wt", false},
		{"diff --check, own tree", "git diff --check", "git -C {wt} diff --check", true},
		{"diff --check, relative dir", "git diff --check", "git -C . diff --check", true},
		{"diff --check, another tree", "git diff --check", "git -C {main} diff --check", false},
		{"diff --check, -c before -C", "git diff --check", "git -c x=y -C {wt} diff --check", false},
		{"diff --check, two -C", "git diff --check", "git -C {wt} -C . diff --check", false},
		{"diff --check, --git-dir", "git diff --check", "git --git-dir={wt}/.git diff --check", false},
		{"diff --check, --work-tree", "git diff --check", "git --work-tree={wt} diff --check", false},
		{"diff --check, expansion", "git diff --check", "git -C $D diff --check", false},
		{"diff --check, option as dir", "git diff --check", "git -C -p diff --check", false},
		{"diff --check, quoted option as dir", "git diff --check", "git -C '-p' diff --check", false},
		{"diff --check, empty dir", "git diff --check", "git -C '' diff --check", false},
		{"check written with -C, row as written", "git -C . diff --check", "git -C . diff --check", true},
		{"check written with -C naming another tree, row as written", "git -C ../x log -1", "git -C ../x log -1", true},
		{"check written with -C, plain row", "git -C . diff --check", "git diff --check", false},
		{"go check written with -C, row as written", "go -C . vet ./...", "go -C . vet ./...", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := pushProblems(t, c.check, row("", c.cmd))
			if c.pass != (len(p) == 0) {
				t.Errorf("pass=%v, problems: %q", c.pass, p)
			}
		})
	}
}

func TestThisTreeRunWithOtherArgumentsIsNamed(t *testing.T) {
	t.Run("push naming another branch, plain form in another tree", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "git push -u origin", row("main", "git push -u origin"), row("", "git push -u origin feature/x")), "\n")
		if !strings.Contains(p, "ran in this tree with different arguments") || strings.Contains(p, "ran only in another tree") ||
			!strings.Contains(p, `closest recorded: "git push -u origin feature/x" (extra: feature/x)`) {
			t.Errorf("got %s", p)
		}
	})
	t.Run("extra flags", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("main", "go test ./..."), row("", "go test -run X ./...")), "\n")
		if !strings.Contains(p, "ran in this tree with different arguments") || !strings.Contains(p, "(extra: -run X)") {
			t.Errorf("got %s", p)
		}
	})
	t.Run("only in this tree, extra flags", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("", "go test -run X ./...")), "\n")
		if !strings.Contains(p, "ran in this tree with different arguments") || strings.Contains(p, "never ran") ||
			!strings.Contains(p, `closest recorded: "go test -run X ./..." (extra: -run X)`) {
			t.Errorf("got %s", p)
		}
	})
	t.Run("only another command in this tree: never ran", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("", "go vet ./...")), "\n")
		if !strings.Contains(p, "never ran") || strings.Contains(p, "different arguments") {
			t.Errorf("got %s", p)
		}
	})
	t.Run("another command in this tree: another tree", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("main", "go test ./..."), row("", "go vet ./...")), "\n")
		if !strings.Contains(p, "ran only in another tree") || strings.Contains(p, "different arguments") ||
			!strings.Contains(p, `closest recorded: "go vet ./..."`) {
			t.Errorf("got %s", p)
		}
	})
	t.Run("git -C naming its own other tree: that tree is named", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "git diff --check", row("main", "git -C {main} diff --check")), "\n")
		if !strings.Contains(p, "ran only in another tree, ") || !strings.Contains(p, "/main; run it in the tree you are checking") {
			t.Errorf("got %s", p)
		}
	})
	t.Run("nothing in this tree: another tree", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("main", "go test ./...")), "\n")
		if !strings.Contains(p, "ran only in another tree") || strings.Contains(p, "different arguments") {
			t.Errorf("got %s", p)
		}
	})
}

// The cd wrapper forms the other command checks accept count for the push check too, under the same directory rules
// ({wt}: the checked tree on branch wt, {main}: another tree); a refused wrapper is named in the refusal.
func TestPushThroughCdWrapper(t *testing.T) {
	const ph = "git push -u origin <your task branch>"
	for _, c := range []struct {
		name, check, cmd string
		pass             bool
	}{
		{"hook wrapper, cd into the tree", ph, hookWrap("cd {wt} && git push -u origin wt"), true},
		{"one-line subshell, cd into the tree", ph, "(cd {wt} && git push -u origin wt)", true},
		{"plain cd chain into the tree", "git push -u origin", "cd {wt} && git push -u origin wt", true},
		{"quoted dir, --set-upstream", ph, "(cd '{wt}' && git push --set-upstream origin wt)", true},
		{"cd into the tree, another branch", ph, "(cd {wt} && git push -u origin other)", false},
		{"cd into the tree, HEAD form", ph, "(cd {wt} && git push -u origin HEAD)", false},
		{"cd into another tree", ph, "(cd {main} && git push -u origin wt)", false},
		{"hook wrapper, cd into another tree", ph, hookWrap("cd {main} && git push -u origin wt"), false},
		{"cd into an expansion", ph, "(cd $D && git push -u origin wt)", false},
		{"cd out of the tree", ph, "(cd .. && git push -u origin wt)", false},
		{"compound after the push", ph, "(cd {wt} && git push -u origin wt && echo ok)", false},
		{"compound after the push, hook wrapper", ph, hookWrap("cd {wt} && git push -u origin wt; echo ok"), false},
		{"command between cd and push", ph, "(cd {wt} && git add -A && git push -u origin wt)", false},
		{"cd or push", ph, "cd {wt} || git push -u origin wt", false},
		{"piped", ph, "(cd {wt} && git push -u origin wt) | tail -1", false},
		{"cd ; push, same tree", ph, "cd {wt}; git push -u origin wt", true},
		{"git -C the tree (accepted on Base too)", ph, "git -C {wt} push -u origin wt", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := pushProblems(t, c.check, row("", c.cmd))
			if c.pass != (len(p) == 0) {
				t.Errorf("pass=%v, problems: %q", c.pass, p)
			}
		})
	}
	t.Run("cd ; push from another tree's row", func(t *testing.T) {
		if p := pushProblems(t, ph, row("main", "cd {wt}; git push -u origin wt")); len(p) == 0 {
			t.Error("a ; after the cd must not prove the push for a row of another tree")
		}
	})
	t.Run("bad cd before a subshell push is named", func(t *testing.T) {
		p := strings.Join(pushProblems(t, ph, row("", "cd {main}; (git push -u origin wt)")), "\n")
		if !strings.Contains(p, "whose directory is not proven to be this tree") {
			t.Errorf("got %s", p)
		}
	})
	t.Run("the newest wrapped row is named", func(t *testing.T) {
		older, newer := row("", "(cd {main} && git push -u origin wt)"), row("", "(cd /x && git push -u origin wt)")
		older.TS = newer.TS.Add(time.Minute)
		p := strings.Join(pushProblems(t, ph, older, newer), "\n")
		if !strings.Contains(p, "/main && git push") || strings.Contains(p, "/x &&") {
			t.Errorf("got %s", p)
		}
	})
	for n, cmd := range []string{"(cd {wt} && git push -u origin wt && echo ok)", "(cd {wt} && git add -A && git push -u origin wt)", "git add -A && git push -u origin wt"} {
		t.Run(fmt.Sprintf("compound row names the reason %d", n), func(t *testing.T) {
			p := strings.Join(pushProblems(t, ph, row("", cmd)), "\n")
			if !strings.Contains(p, "which runs other commands besides the push") || strings.Contains(p, "different arguments") || strings.Contains(p, "missing:") || strings.Contains(p, "closest recorded") {
				t.Errorf("got %s", p)
			}
		})
	}
	for n, cmd := range []string{hookWrap("cd {wt} && git push -u origin wt 2>&1 | tail -3"), "git push -u origin wt | tail -1", "(cd {wt} && git push -u origin wt) | tail -1"} {
		t.Run(fmt.Sprintf("piped push names the pipe %d", n), func(t *testing.T) {
			p := strings.Join(pushProblems(t, ph, row("", cmd)), "\n")
			if !strings.Contains(p, "inside a pipe") || strings.Contains(p, "different arguments") || strings.Contains(p, "missing:") {
				t.Errorf("got %s", p)
			}
		})
	}
	t.Run("hidden wrapper beside another closest row", func(t *testing.T) {
		p := strings.Join(pushProblems(t, ph, row("", "git push -u origin other"), row("", "(cd /x && git push -u origin wt)")), "\n")
		if !strings.Contains(p, "different arguments; run it as written after your last change; also as \"(cd /x") ||
			strings.Contains(p, "recorded only") || !strings.Contains(p, `closest recorded: "git push -u origin other"`) {
			t.Errorf("got %s", p)
		}
	})
	for n, cmd := range []string{"(cd {main} && git push -u origin wt)", hookWrap("cd {main} && git push -u origin wt")} {
		t.Run(fmt.Sprintf("refusal names the wrapper %d", n), func(t *testing.T) {
			p := strings.Join(pushProblems(t, ph, row("", cmd)), "\n")
			if !strings.Contains(p, "whose directory is not proven to be this tree") || !strings.Contains(p, "/main && git push -u origin wt") || strings.Contains(p, "different arguments") {
				t.Errorf("got %s", p)
			}
		})
	}
}
