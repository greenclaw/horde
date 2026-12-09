package horde

// The registry of repositories that use horde: `<data dir>/repos`, one main-checkout path per line.
// `horde init` adds its repository; `horde init --all` refreshes every one.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"horde/internal/repo"
)

func reposFile() (string, error) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "repos"), nil
}

func readRepos() ([]string, error) {
	path, err := reposFile()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			repos = append(repos, l)
		}
	}
	return repos, nil
}

// canon is the cleaned path with symlinks resolved; a path that cannot be resolved (gone) stays cleaned.
func canon(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// register adds the main checkout of the repository that holds dir, unless it is already listed.
func register(dir string) error {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return err
	}
	main := canon(filepath.Dir(common))
	repos, err := readRepos()
	if err != nil {
		return err
	}
	for _, r := range repos {
		if canon(r) == main {
			return nil
		}
	}
	path, err := reposFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	line := main + "\n"
	last := make([]byte, 1)
	st, err := f.Stat()
	if err == nil && st.Size() > 0 {
		if _, err = f.ReadAt(last, st.Size()-1); err == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	if err == nil { // an unread last byte could glue two paths
		_, err = f.WriteString(line)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func printActions(actions []string, stdout io.Writer) {
	if len(actions) == 0 {
		fmt.Fprintln(stdout, "up to date")
	}
	for _, a := range actions {
		fmt.Fprintln(stdout, a)
	}
}

// runInit handles `init [dir]` and `init --all`.
func runInit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--all" {
		return initAll(stdout, stderr)
	}
	if len(args) > 1 {
		return 64
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	actions, err := initRepo(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if err := register(dir); err != nil {
		fmt.Fprintln(stderr, "horde: warning: cannot record the repository in the registry:", err)
	}
	printActions(actions, stdout)
	return 0
}

// initAll refreshes every registered repository; a path that is gone or has no .horde/ is skipped and stays listed.
func initAll(stdout, stderr io.Writer) int {
	repos, err := readRepos()
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	if len(repos) == 0 {
		fmt.Fprintln(stdout, "no repositories registered; run horde init in each one once")
		return 0
	}
	code := 0
	for _, r := range repos {
		fmt.Fprintln(stdout, r)
		if st, err := os.Stat(filepath.Join(r, ".horde")); err != nil || !st.IsDir() {
			fmt.Fprintf(stdout, "skipped: %s: no .horde/ there\n", r)
			continue
		}
		common, err := repo.CommonDir(r)
		if err != nil {
			fmt.Fprintf(stderr, "horde: %s: %v\n", r, err) // exit code stays: one broken entry must not fail every ship
		}
		if err != nil || canon(filepath.Dir(common)) != canon(r) {
			fmt.Fprintf(stdout, "skipped: %s: not the main checkout of a git repository\n", r)
			continue
		}
		actions, err := initRepo(r)
		if err != nil {
			fmt.Fprintf(stderr, "horde: %s: %v\n", r, err)
			code = 1
			continue
		}
		printActions(actions, stdout)
	}
	return code
}
