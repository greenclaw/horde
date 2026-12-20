package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// horde ship reads a head the gate regenerated against the merge-tree result of the accepted head and the base: the
// conflict may be only in the Regenerable path, and the resolution may touch only it and the Post-accept paths.

// regenShipFixture is mergeFixture with a profile that names gen.txt as Regenerable and no Post-accept paths; the
// accepted head and trunk both write gen.txt, so their merge conflicts in it (and in also, when given).
func regenShipFixture(t *testing.T, also string) (mainDir, taskDir, accepted string) {
	t.Helper()
	mainDir, taskDir, _ = mergeFixture(t)
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "# p\n\n## Ship\n"+shipLabel+"echo DONE\nRegenerable: gen.txt -> make gen\n")
	task, base := map[string]string{"gen.txt": "task\n"}, map[string]string{"gen.txt": "base\n"}
	if also != "" {
		task[also], base[also] = "task\n", "base\n"
	}
	accepted = commitFiles(t, mainDir, task, "task side")
	stopCheckWith(t, taskDir, `"head": "`+accepted+`", "dirty": false`)
	onBranch(t, mainDir, "trunk", base)
	return mainDir, taskDir, accepted
}

func TestShipRegeneratedMergeShipsAndRecords(t *testing.T) {
	mainDir, taskDir, accepted := regenShipFixture(t, "")
	prH := mergeIn(t, mainDir, "trunk", map[string]string{"gen.txt": "regenerated\n"})
	setPRHead(t, prH, nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	pa, _ := readShip(t, filepath.Join(taskDir, "ship.json"))["post_accept"].(map[string]any)
	files, _ := pa["files"].([]any)
	if pa == nil || pa["regenerated"] != "gen.txt" || pa["from"] != accepted || pa["to"] != prH || len(files) != 1 || files[0] != "gen.txt" {
		t.Errorf("post_accept: %v", pa)
	}
}

func TestShipRegeneratedMergeRefusesAnotherFile(t *testing.T) {
	mainDir, taskDir, _ := regenShipFixture(t, "")
	prH := mergeIn(t, mainDir, "trunk", map[string]string{"gen.txt": "regenerated\n", "pkg/evil.go": "package pkg\n"})
	setPRHead(t, prH, nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "(pkg/evil.go is outside Post-accept paths); the executor must claim completion again") {
		t.Errorf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("ship.json written on refusal")
	}
}

// A conflict beyond the Regenerable path still needs the executor.
func TestShipRegeneratedMergeRefusesAnotherConflict(t *testing.T) {
	mainDir, taskDir, _ := regenShipFixture(t, "pkg/shared.go")
	prH := mergeIn(t, mainDir, "trunk", map[string]string{"gen.txt": "regenerated\n", "pkg/shared.go": "both\n"})
	setPRHead(t, prH, nil)
	code, out := horde(t, "ship", taskDir, "7")
	want := "not accepted, nothing was run: the merge of trunk needed conflict resolution; the executor must claim completion again\n"
	if code != 1 || out != want {
		t.Errorf("got (%d, %q), want (1, %q)", code, out, want)
	}
}

// Without Regenerable a merge that conflicted in gen.txt is refused as before.
func TestShipRegenerableOffRefusesTheConflict(t *testing.T) {
	mainDir, taskDir, _ := regenShipFixture(t, "")
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "# p\n\n## Ship\n"+shipLabel+"echo DONE\nRegenerable: none\nPost-accept paths: docs/**\n")
	prH := mergeIn(t, mainDir, "trunk", map[string]string{"gen.txt": "regenerated\n"})
	setPRHead(t, prH, nil)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "needed conflict resolution") {
		t.Errorf("%d %s", code, out)
	}
}

func TestProfileSetRefusesRegenerable(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	before := testkit.Read(t, p)
	for _, key := range []string{"Regenerable", "- regenerable"} {
		if code, out := profileSet(main, key, "gen.txt -> make gen"); code != 1 || !strings.Contains(out, "refused") {
			t.Errorf("%s: exit %d: %s", key, code, out)
		}
	}
	if testkit.Read(t, p) != before {
		t.Error("profile changed")
	}
	if !strings.Contains(before, "\nRegenerable: none ") {
		t.Errorf("the template has no Regenerable line:\n%s", before)
	}
}
