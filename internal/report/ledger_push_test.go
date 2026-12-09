package report

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

// pushProblems runs the ledger rules from the worktree (branch "wt") on one passed command check.
func pushProblems(t *testing.T, check string, rows ...Entry) []string {
	t.Helper()
	mainDir, wt := testkit.Repo(t)
	for i := range rows {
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
		{"cd chain", "git push -u origin", []Entry{row("", "cd sub && git push -u origin wt")}, false},
		{"the plain form still counts", "git push -u origin", []Entry{row("", "git push -u origin")}, true},
		{"another branch", "git push -u origin", []Entry{row("", "git push -u origin other")}, false},
		{"HEAD form", "git push -u origin", []Entry{row("", "git push -u origin HEAD")}, false},
		{"chained", "git push -u origin", []Entry{row("", "git add -A && git push -u origin wt")}, false},
		{"piped", "git push -u origin", []Entry{row("", "git push -u origin wt | tail -1")}, false},
		{"another tree", "git push -u origin", []Entry{row("main", "git push -u origin wt")}, false},
		{"failed", "git push -u origin", []Entry{func() Entry { e := row("", "git push -u origin wt"); one := 1; e.Exit, e.OK = &one, false; return e }()}, false},
		{"no tolerance for other commands", "git push origin", []Entry{row("", "git push origin wt")}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := pushProblems(t, c.check, c.rows...)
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
	t.Run("another command in this tree: another tree", func(t *testing.T) {
		p := strings.Join(pushProblems(t, "go test ./...", row("main", "go test ./..."), row("", "go vet ./...")), "\n")
		if !strings.Contains(p, "ran only in another tree") || strings.Contains(p, "different arguments") ||
			!strings.Contains(p, `closest recorded: "go vet ./..."`) {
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
