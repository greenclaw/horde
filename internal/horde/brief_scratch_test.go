package horde

import (
	"strings"
	"testing"
)

func TestBriefTemplateScratchLineForbidsStash(t *testing.T) {
	if !strings.HasPrefix(briefMD, "<!-- horde-version: 27 -->\n") {
		t.Errorf("brief template first line must be version 27, got %q", strings.SplitN(briefMD, "\n", 2)[0])
	}
	if !strings.Contains(briefMD, "\nTicket: "+ticketPlaceholders[2]+"     Lead session:") {
		t.Error("the template's Ticket placeholder is not the one the ticket check knows")
	}
	var line string
	for _, l := range strings.Split(briefMD, "\n") {
		if strings.HasPrefix(l, "Scratch:") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("brief template has no Scratch: line")
	}
	for _, want := range []string{"never `git stash`", "git worktree add --detach <main checkout>/.horde/tasks/<ID>/base", "copy the new test files", "git worktree remove --force", "git worktree prune", "goes with `docker rm -f -v <its exact name>`, which takes its unnamed volumes too <!--", "<!-- enforcement: none by code;"} {
		if !strings.Contains(line, want) {
			t.Errorf("Scratch line lacks %q: %s", want, line)
		}
	}
}

func TestBriefTemplateRuleInputsAndRedRun(t *testing.T) {
	for _, want := range []string{"tried on (at least 3, one that must not match), else it says \"unverified - check first\"", "base test -run <Test> ./pkg` exits 1", "`success` means that every Done-when line holds on the last commit (a passed command holds until a later commit can change its result: do not run it again before that)"} {
		if !strings.Contains(briefMD, want) {
			t.Errorf("brief template lacks %q", want)
		}
	}
}

func TestContractNamesWhoRefusesALaunch(t *testing.T) {
	if v := versionOf(hordeMD); v != 32 {
		t.Errorf("HORDE.md version %d, want 32", v)
	}
	if !strings.Contains(hordeMD, "`horde launch` refuses one without it") || !strings.Contains(hordeMD, "a hook refuses an Agent call that starts an executor") {
		t.Error("HORDE.md does not say what refuses a launch")
	}
	if !strings.Contains(hordeMD, "commits what it changed and runs again the Done-when commands whose result that can change") || strings.Contains(hordeMD, "recommits and reruns the Done-when commands") {
		t.Error("HORDE.md still asks to recommit and rerun all Done-when commands")
	}
}
