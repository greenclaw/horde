package horde

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

var workflowNames = []string{"dev-review-gate.js", "plan-review-gate.js"}

// stamped is body as horde install writes a workflow: its checksum in a last comment line.
func stamped(body string) string {
	return body + "// horde install: sha256 " + repo.Sum(body) + " of the lines above\n"
}

// workflowInstall is a finished install outside a clone, with a file of the user's own beside the workflows.
func workflowInstall(t *testing.T) (binDir, claudeDir, dst string) {
	t.Helper()
	t.Setenv("HORDE_HOME", t.TempDir())
	binDir, claudeDir = outsideClone(t)
	dir := filepath.Join(claudeDir, "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "mine.js"), "my workflow\n")
	installOK(t, binDir, claudeDir)
	return binDir, claudeDir, filepath.Join(dir, "plan-review-gate.js")
}

// wantCurrentWorkflows checks that both workflows are this version's and that nothing else in their directory changed.
func wantCurrentWorkflows(t *testing.T, claudeDir string) {
	t.Helper()
	dir := filepath.Join(claudeDir, "workflows")
	for _, name := range workflowNames {
		p := filepath.Join(dir, name)
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("%s is not a file: %v %v", p, fi, err)
		}
		if testkit.Read(t, p) != stamped(testkit.Read(t, filepath.Join(repoRoot(t), "workflows", name))) {
			t.Errorf("%s is not this version's", name)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != len(workflowNames)+1 || testkit.Read(t, filepath.Join(dir, "mine.js")) != "my workflow\n" {
		t.Errorf("the workflows directory holds %v", entries)
	}
}

func workflowBackups(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "workflow-backup", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestInstallCopiesTheWorkflows(t *testing.T) {
	binDir, claudeDir, dst := workflowInstall(t)
	wantCurrentWorkflows(t, claudeDir)
	before, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	out := installOK(t, binDir, claudeDir) // a second run changes nothing
	after, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || !strings.Contains(out, "workflow up to date: "+dst+"\n") || strings.Contains(out, "mine.js") {
		t.Errorf("the second run wrote the workflow again, or names a file of the user's:\n%s", out)
	}
	// an older version's copy nobody edited, and this version's text without the checksum line, are no edits
	for _, old := range []string{stamped("old version\n"), testkit.Read(t, filepath.Join(repoRoot(t), "workflows", "plan-review-gate.js"))} {
		testkit.Write(t, dst, old)
		if out := installOK(t, binDir, claudeDir); !strings.Contains(out, "workflow installed:  "+dst+"\n") {
			t.Errorf("stdout does not name %s:\n%s", dst, out)
		}
		wantCurrentWorkflows(t, claudeDir)
	}
	if b := workflowBackups(t); len(b) != 0 {
		t.Errorf("horde's own files were backed up as an edit: %v", b)
	}
}

func TestInstallMovesAnEditedWorkflowToABackup(t *testing.T) {
	for name, text := range map[string]string{
		"an edited copy":           strings.Replace(stamped("old version\n"), "old", "my", 1),
		"a line below the stamp":   stamped("old version\n") + "my line\n",
		"not written by horde":     "my own gate\n",
		"an empty file":            "",
		"only a line like a stamp": "// horde install: sha256 of the lines above\n",
	} {
		t.Run(name, func(t *testing.T) {
			binDir, claudeDir, dst := workflowInstall(t)
			testkit.Write(t, dst, text)
			out := installOK(t, binDir, claudeDir)
			wantCurrentWorkflows(t, claudeDir)
			b := workflowBackups(t)
			if len(b) != 1 || strings.Count(out, b[0]) != 1 {
				t.Fatalf("backups %v, stdout:\n%s", b, out)
			}
			if got := testkit.Read(t, filepath.Join(b[0], "plan-review-gate.js")); got != text {
				t.Errorf("the backup holds %q, want %q", got, text)
			}
		})
	}
}

// A foreign or dead link stays; one to the same file of a horde clone gives way to the copy.
func TestInstallAndALinkInAWorkflowsPlace(t *testing.T) {
	for _, c := range []struct {
		name, module, file string
		stays              bool
		says               string
	}{
		{"a horde clone", "github.com/greenclaw/horde", "plan-review-gate.js", false, "workflow installed:  "},
		{"another file of the clone", "github.com/greenclaw/horde", "other.js", true, " is a link to "},
		{"another repository", "example.com/other", "plan-review-gate.js", true, " is a link to "},
		{"a dead link", "", "plan-review-gate.js", true, " is a dead link to "},
	} {
		t.Run(c.name, func(t *testing.T) {
			binDir, claudeDir, dst := workflowInstall(t)
			root := t.TempDir()
			target := filepath.Join(root, "workflows", c.file)
			if c.module != "" {
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				testkit.Write(t, filepath.Join(root, "go.mod"), "module "+c.module+"\n")
				testkit.Write(t, target, "linked\n")
			}
			if err := os.Remove(dst); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dst); err != nil {
				t.Fatal(err)
			}
			out := installOK(t, binDir, claudeDir)
			now, _ := os.Readlink(dst)
			if (now == target) != c.stays || !strings.Contains(out, c.says) || strings.Contains(out, "workflow not updated: "+dst) != c.stays {
				t.Errorf("link %q, stdout:\n%s", now, out)
			}
			if !c.stays {
				wantCurrentWorkflows(t, claudeDir)
			}
			if c.module != "" && testkit.Read(t, target) != "linked\n" {
				t.Error("the link's target changed")
			}
			if b := workflowBackups(t); len(b) != 0 {
				t.Errorf("backups: %v", b)
			}
		})
	}
}

// A linked directory: one of a horde clone, or a dead one, stays as it is with a line; any other is the user's own place.
func TestInstallThroughALinkedDirectory(t *testing.T) {
	for _, c := range []struct{ name, module, says string }{
		{"a horde clone", "github.com/greenclaw/horde", " lies in a horde clone"},
		{"another repository", "example.com/dotfiles", ""},
		{"a dead link", "", " is a dead link to "},
	} {
		for label, path := range map[string]string{"skill": "skills/delegate/SKILL.md", "workflow": "workflows/plan-review-gate.js"} {
			t.Run(c.name+" "+label, func(t *testing.T) {
				t.Setenv("HORDE_HOME", t.TempDir())
				binDir, claudeDir := outsideClone(t)
				root := t.TempDir()
				sub, _, _ := strings.Cut(path, "/")
				if c.module != "" {
					testkit.Write(t, filepath.Join(root, "go.mod"), "module "+c.module+"\n")
					if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
						t.Fatal(err)
					}
					testkit.Write(t, filepath.Join(root, path), "tracked\n")
				}
				if err := os.MkdirAll(claudeDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, sub), filepath.Join(claudeDir, sub)); err != nil {
					t.Fatal(err)
				}
				out := installOK(t, binDir, claudeDir)
				stays := c.says != ""
				if strings.Contains(out, label+" not updated: ") != stays || !strings.Contains(out, c.says) {
					t.Errorf("stdout:\n%s", out)
				}
				if c.module != "" && (testkit.Read(t, filepath.Join(root, path)) == "tracked\n") != stays {
					t.Errorf("the linked directory's %s: want unchanged %v", path, stays)
				}
				if !repo.FileExists(filepath.Join(binDir, "horde")) {
					t.Error("the binary was not installed")
				}
			})
		}
	}
}

// A link to something that exists is never called dead.
func TestInstallNamesALinkToADirectory(t *testing.T) {
	binDir, claudeDir, dst := workflowInstall(t)
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, dst); err != nil {
		t.Fatal(err)
	}
	if out := installOK(t, binDir, claudeDir); !strings.Contains(out, "workflow not updated: "+dst+" is a link to "+target) {
		t.Errorf("stdout:\n%s", out)
	}
}

// A link that cannot be followed for another reason than a missing target is not called dead, and stops nothing: it stays
// with a line that names the reason, in an item's place and in its directory's.
func TestInstallNamesALinkItCannotFollow(t *testing.T) {
	for _, place := range []struct{ label, path string }{
		{"skill", "skills/delegate"}, {"skill", "skills"},
		{"workflow", "workflows/plan-review-gate.js"}, {"workflow", "workflows"},
	} {
		for name, c := range map[string]struct{ target, says string }{
			"a loop":         {"", "too many links"},
			"through a file": {"file/x", "not a directory"},
		} {
			t.Run(place.path+" "+name, func(t *testing.T) {
				t.Setenv("HORDE_HOME", t.TempDir())
				binDir, claudeDir := outsideClone(t)
				root := t.TempDir()
				testkit.Write(t, filepath.Join(root, "file"), "")
				link := filepath.Join(claudeDir, filepath.FromSlash(place.path))
				target := link
				if c.target != "" {
					target = filepath.Join(root, c.target)
				}
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				out := installOK(t, binDir, claudeDir)
				if !strings.Contains(out, place.label+" not updated: "+link+" is a link to "+target+" that cannot be followed (") ||
					!strings.Contains(out, c.says) || strings.Contains(out, "dead link") {
					t.Errorf("stdout:\n%s", out)
				}
				if now, _ := os.Readlink(link); now != target {
					t.Errorf("the link leads to %q now", now)
				}
				if !repo.FileExists(filepath.Join(binDir, "horde")) {
					t.Error("the binary was not installed")
				}
			})
		}
	}
}

// An install killed at any point leaves nothing the next one, of a newer version, takes for an edit.
func TestInstallAfterAnInterruptedWorkflowCopy(t *testing.T) {
	for name, interrupt := range map[string]func(t *testing.T, dst, next, old string){
		"while it wrote the copy": func(t *testing.T, dst, next, old string) { testkit.Write(t, next, "half of a ver") },
		"between the two renames": func(t *testing.T, dst, next, old string) {
			if err := os.Rename(dst, old); err != nil {
				t.Fatal(err)
			}
		},
		"before it removed the old copy": func(t *testing.T, dst, next, old string) { testkit.Write(t, old, stamped("older\n")) },
	} {
		t.Run(name, func(t *testing.T) {
			binDir, claudeDir, dst := workflowInstall(t)
			testkit.Write(t, dst, stamped("old version\n"))
			hidden := filepath.Join(filepath.Dir(dst), ".plan-review-gate.js")
			interrupt(t, dst, hidden+"-new", hidden+"-old")
			installOK(t, binDir, claudeDir)
			wantCurrentWorkflows(t, claudeDir)
			if b := workflowBackups(t); len(b) != 0 {
				t.Errorf("horde's own file was backed up as an edit: %v", b)
			}
		})
	}
}

// horde critique and the call horde gate prints know the workflows by these names.
func TestWorkflowNamesMatchTheirFiles(t *testing.T) {
	for _, name := range workflowNames {
		m := regexp.MustCompile(`(?m)\Aexport const meta = \{\n  name: '([^']+)',$`).FindStringSubmatch(testkit.Read(t, filepath.Join(repoRoot(t), "workflows", name)))
		if m == nil || m[1]+".js" != name {
			t.Errorf("%s: meta name %q", name, m)
		}
	}
}
