package ship

import (
	"os/exec"
	"testing"
)

func TestGithubURLRe(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:o/r.git":          "github.com/o/r o",
		"https://github.com/o/r":          "github.com/o/r o",
		"https://github.com/o/r.git/":     "github.com/o/r o",
		"ssh://git@github.com:22/o/r.git": "github.com/o/r o",
		"ssh://ghe.example.com/team/x":    "ghe.example.com/team/x team",
		"/tmp/origin.git":                 "",
		"https://github.com/o":            "",
	} {
		got := ""
		if m := githubURLRe.FindStringSubmatch(url); m != nil {
			got = m[1] + m[2] + "/" + m[3] + "/" + m[4] + " " + m[3]
		}
		if got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

func TestOriginGitHubResolvesAnSSHAlias(t *testing.T) {
	old := sshHostname
	defer func() { sshHostname = old }()
	sshHostname = func(h string) string {
		switch h {
		case "github-work":
			return "github.com"
		case "github-443", "github.com":
			return "ssh.github.com"
		}
		return h
	}
	main := t.TempDir()
	for url, want := range map[string]string{
		"git@github-work:o/r.git":   "github.com/o/r",
		"https://github-work/o/r":   "github-work/o/r",
		"ssh://git@github-work/o/r": "github.com/o/r",
		"git@github-443:o/r.git":    "github.com/o/r",
		"git@github.com:o/r.git":    "github.com/o/r",
	} {
		if out, err := exec.Command("git", "init", "-q", main).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		exec.Command("git", "-C", main, "remote", "remove", "origin").Run()
		if out, err := exec.Command("git", "-C", main, "remote", "add", "origin", url).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		name, owner, err := leftover{main: main}.originGitHub()
		if err != nil || name != want || owner != "o" {
			t.Errorf("%s: %q %q %v, want %q", url, name, owner, err, want)
		}
	}
}
