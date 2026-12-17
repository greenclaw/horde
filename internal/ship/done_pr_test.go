package ship

import "testing"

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
