package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DoneTimeout bounds one subprocess: ship waits for the cleanup before it prints DONE.
const DoneTimeout = 2 * time.Minute

// DoneRun starts every program of the cleanup, found on PATH. It returns stdout; the error carries stderr.
func DoneRun(dir, name string, args ...string) (string, error) {
	return DoneRunEnv(nil, dir, name, args...)
}

// DoneRunEnv is DoneRun with the program's environment replaced; nil inherits this process's.
func DoneRunEnv(env []string, dir, name string, args ...string) (string, error) {
	return DoneRunFor(DoneTimeout, env, dir, name, args...)
}

// DoneRunFor is DoneRunEnv under its own timeout; an expired one reads "timed out after <timeout>", not "signal: killed".
func DoneRunFor(timeout time.Duration, env []string, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- every caller passes a literal program name; no shell
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 5*time.Second
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if ctx.Err() != nil {
			err = fmt.Errorf("timed out after %s", timeout)
		} else if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		err = fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), err
}

// SamePath reports whether two paths name the same place; a path that no longer exists is resolved through its parent.
func SamePath(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(x, y)
	}
	return RealPath(a) == RealPath(b)
}

func RealPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(RealPath(parent), filepath.Base(p))
	}
	return p
}
