package horde

import (
	"strings"
	"testing"
)

func TestBriefTemplateScratchLineForbidsStash(t *testing.T) {
	if !strings.HasPrefix(briefMD, "<!-- horde-version: 16 -->\n") {
		t.Errorf("brief template first line must be version 16, got %q", strings.SplitN(briefMD, "\n", 2)[0])
	}
	var line string
	for _, l := range strings.Split(briefMD, "\n") {
		if strings.HasPrefix(l, "Scratch:") {
			line = l
		}
	}
	for _, want := range []string{"never `git stash`", "git worktree add --detach .horde/tasks/<ID>/base", "git worktree remove --force", "<!-- enforcement: none by code;"} {
		if !strings.Contains(line, want) {
			t.Errorf("Scratch line lacks %q: %s", want, line)
		}
	}
}
