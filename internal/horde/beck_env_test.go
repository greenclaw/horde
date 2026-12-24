package horde

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const shipNoneSentence = "open the pull request with gh pr create --head <branch>"

func TestBeckCacheEnv(t *testing.T) {
	main := beckRepo(t, beckOn)
	p, err := beckPrepare(main, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	readJSON(t, p.settings, &s)
	env, _ := s["env"].(map[string]any)
	base := "/private/tmp/claude/horde-dispatcher-" + beckID(main)
	if env["UV_CACHE_DIR"] != filepath.Join(base, "uv") || env["GOCACHE"] != filepath.Join(base, "go-build") {
		t.Fatalf("env = %v, want caches under %s", env, base)
	}
}

func TestBeckRoleShipNone(t *testing.T) {
	for profile, want := range map[string]bool{
		beckOn + "Ship command: none\n":      true,
		beckOn + "Ship command: merge\n":     false,
		beckOn + "Ship command: make ship\n": false,
		beckOn:                               false,
		beckOn + "Ship command (the lead runs it): none <!-- c -->\n": true,
		beckOn + "Ship command: \"none\"\n":                           true,
		beckOn + "Ship command: TODO\n":                               false,
	} {
		main := beckRepo(t, profile)
		p, err := beckPrepare(main, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(testkit.Read(t, p.role), shipNoneSentence); got != want {
			t.Errorf("profile %q: sentence present = %v, want %v", profile, got, want)
		}
	}
}

func TestBeckRoleShipPRMerge(t *testing.T) {
	for value, want := range map[string]bool{"pr-merge": true, "merge": false, "none": false, "make pr-merge": false} {
		p, err := beckPrepare(beckRepo(t, beckOn+"Ship command: "+value+"\n"), false, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(testkit.Read(t, p.role), "horde ship itself waits for the checks, up to an hour"); got != want {
			t.Errorf("%s: sentence present = %v, want %v", value, got, want)
		}
	}
}
