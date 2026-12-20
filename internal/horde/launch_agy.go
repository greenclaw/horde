package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/greenclaw/horde/internal/repo"
)

// trustAgyWorkspace adds the paths to Antigravity's trustedWorkspaces, keeping every other key and entry, so agy opens
// the new worktree without its trust prompt; an entry already there is not added again. A settings file it cannot read
// as a JSON object with a string list there is an error, never overwritten.
// ponytail: agy may write the file between the read and the rename and lose that write; agy rewrites it rarely (a trust
// answer, a model change). Entries of removed worktrees stay, as agy's own answers do.
func trustAgyWorkspace(home string, paths ...string) error {
	path := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	keys := map[string]json.RawMessage{}
	var trusted []string
	mode := os.FileMode(0o600)
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := json.Unmarshal(data, &keys); err != nil || keys == nil {
			return fmt.Errorf("%s is not a JSON object: %v", path, err)
		}
		if raw, ok := keys["trustedWorkspaces"]; ok {
			if err := json.Unmarshal(raw, &trusted); err != nil {
				return fmt.Errorf("%s: trustedWorkspaces is not a list of paths: %v", path, err)
			}
		}
	}
	n := len(trusted)
	for _, p := range paths {
		if !slices.Contains(trusted, p) {
			trusted = append(trusted, p)
		}
	}
	if len(trusted) == n && data != nil {
		return nil
	}
	raw, err := json.Marshal(trusted)
	if err != nil {
		return err
	}
	keys["trustedWorkspaces"] = raw
	out, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return repo.WriteAtomicMode(path, append(out, '\n'), mode)
}

// agyTrustPaths are the forms of the worktree path agy may see as its cwd: as horde names it and with symlinks resolved.
func agyTrustPaths(main, wtPath string) []string {
	paths := []string{wtPath}
	if real, err := filepath.EvalSymlinks(main); err == nil {
		if rel, err := filepath.Rel(main, wtPath); err == nil && filepath.Join(real, rel) != wtPath {
			paths = append(paths, filepath.Join(real, rel))
		}
	}
	return paths
}
