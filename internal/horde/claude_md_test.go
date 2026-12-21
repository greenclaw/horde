package horde

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/greenclaw/horde/internal/testkit"
)

const coreClaudeMDLimit = 8192

var packageMapBulletRe = regexp.MustCompile("^-[ \t]+`([^`]+)`")

func checkCoreClaudeMD(root string) []string {
	var errs []string
	raw, err := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if err != nil {
		return []string{fmt.Sprintf("read CLAUDE.md: %v", err)}
	}
	if n := utf8.RuneCount(raw); n > coreClaudeMDLimit {
		errs = append(errs, fmt.Sprintf(
			"CLAUDE.md has %d characters (limit %d): put the text into the CLAUDE.md of the package it is about, or into a Go doc comment",
			n, coreClaudeMDLimit,
		))
	}

	mapped, dupes, foundSection := parsePackageGuideMap(string(raw))
	if !foundSection {
		errs = append(errs, "CLAUDE.md is missing the `## Package guides` section")
	}
	for _, p := range dupes {
		errs = append(errs, fmt.Sprintf("CLAUDE.md map names %s more than once", p))
	}

	existing := make(map[string]bool)
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, fmt.Sprintf("walk %s: %v", p, err))
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", ".horde", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "CLAUDE.md" {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			errs = append(errs, fmt.Sprintf("rel %s: %v", p, err))
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "CLAUDE.md" {
			return nil
		}
		existing[rel] = true
		return nil
	})
	if walkErr != nil {
		errs = append(errs, fmt.Sprintf("walk %s: %v", root, walkErr))
	}

	var existingList []string
	for p := range existing {
		existingList = append(existingList, p)
	}
	sort.Strings(existingList)
	for _, p := range existingList {
		if !mapped[p] {
			errs = append(errs, fmt.Sprintf(
				"CLAUDE.md map does not name %s: add it under `## Package guides`, or move its notes into an existing package CLAUDE.md or Go doc comment",
				p,
			))
		}
	}

	var mappedList []string
	for p := range mapped {
		mappedList = append(mappedList, p)
	}
	sort.Strings(mappedList)
	for _, p := range mappedList {
		rel := filepath.FromSlash(p)
		info, err := os.Stat(filepath.Join(root, rel))
		if !filepath.IsLocal(rel) || err != nil || info.IsDir() {
			errs = append(errs, fmt.Sprintf(
				"CLAUDE.md map names %s, which does not exist: remove it from `## Package guides` or create the file",
				p,
			))
		}
	}
	return errs
}

func parsePackageGuideMap(content string) (mapped map[string]bool, dupes []string, foundSection bool) {
	mapped = make(map[string]bool)
	inSection := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if inSection {
				break
			}
			if trimmed == "## Package guides" {
				inSection = true
				foundSection = true
			}
			continue
		}
		if !inSection {
			continue
		}
		m := packageMapBulletRe.FindStringSubmatch(trimmed)
		if m == nil {
			continue
		}
		p := filepath.ToSlash(strings.TrimSpace(m[1]))
		if mapped[p] {
			dupes = append(dupes, p)
		}
		mapped[p] = true
	}
	sort.Strings(dupes)
	return mapped, dupes, foundSection
}

func TestCoreClaudeMD(t *testing.T) {
	t.Run("repo", func(t *testing.T) {
		root, err := filepath.Abs("../..")
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range checkCoreClaudeMD(root) {
			t.Error(msg)
		}
	})

	t.Run("over_limit", func(t *testing.T) {
		dir := t.TempDir()
		body := "## Package guides\n\n" + strings.Repeat("a", coreClaudeMDLimit)
		testkit.Write(t, filepath.Join(dir, "CLAUDE.md"), body)
		errs := checkCoreClaudeMD(dir)
		if len(errs) != 1 ||
			!strings.Contains(errs[0], "CLAUDE.md of the package it is about") ||
			!strings.Contains(errs[0], "Go doc comment") {
			t.Fatalf("got %v, want size-limit error telling where to put text", errs)
		}
	})

	t.Run("map_mismatch", func(t *testing.T) {
		dir := t.TempDir()
		for _, sub := range []string{"internal/alpha", "scripts/beta", "cmd/horde", "internal/alpha/deep"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		testkit.Write(t, filepath.Join(dir, "internal", "alpha", "CLAUDE.md"), "# alpha\n")
		testkit.Write(t, filepath.Join(dir, "scripts", "beta", "CLAUDE.md"), "# beta\n")
		testkit.Write(t, filepath.Join(dir, "cmd", "horde", "CLAUDE.md"), "# cmd\n")
		testkit.Write(t, filepath.Join(dir, "internal", "alpha", "deep", "CLAUDE.md"), "# deep\n")
		testkit.Write(t, filepath.Join(dir, "CLAUDE.md"),
			"## Package guides\n\n- `internal/alpha/CLAUDE.md`: ok.\n- `internal/missing/CLAUDE.md`: gone.\n")
		errs := checkCoreClaudeMD(dir)
		joined := strings.Join(errs, "\n")
		for _, want := range []string{
			"scripts/beta/CLAUDE.md",
			"cmd/horde/CLAUDE.md",
			"internal/alpha/deep/CLAUDE.md",
			"internal/missing/CLAUDE.md",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected error mentioning %s, got:\n%s", want, joined)
			}
		}
	})
}
