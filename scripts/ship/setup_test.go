package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestMain(m *testing.M) {
	root := testkit.Setup()
	code := m.Run()
	os.RemoveAll(root)
	os.Exit(code)
}

// The tree this program tests and installs is the one GitHub holds, not what git replace shows for its commit.
func TestExecRunIgnoresReplaceObjects(t *testing.T) {
	dir, _ := testkit.Repo(t)
	head := testkit.Git(t, dir, "rev-parse", "HEAD")
	testkit.Git(t, dir, "commit", "-q", "--allow-empty", "-m", "stand-in")
	testkit.Git(t, dir, "replace", head, testkit.Git(t, dir, "rev-parse", "HEAD"))
	if out, _, code := execRun(context.Background(), "git", "-C", dir, "log", "-1", "--format=%s", head); code != 0 || strings.Contains(out, "stand-in") {
		t.Errorf("exit %d: %s", code, out)
	}
}
