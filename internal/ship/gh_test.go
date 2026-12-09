package ship

import (
	"strconv"
	"strings"
	"testing"
)

// ghJSON takes the first whole JSON value that starts a line, whatever surrounds it, and names the call otherwise.
func TestGhJSONTakesTheDocument(t *testing.T) {
	hint := "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n" +
		"    gh event listen --resource https://github.com/o/r/pull/7 --event x\n  - It prints the first event as a JSON line on stdout and exits."
	for name, in := range map[string]string{
		"plain":            `{"a":1}`,
		"hint around":      hint + "\n" + `{"a":1}` + "\n" + hint + "\n",
		"notice line":      "[notice] gh is updating\n" + `{"a":1}` + "\n",
		"several lines":    "{\n  \"a\": 1\n}\n",
		"trailing garbage": `{"a":1}` + "\n[not json\n",
	} {
		var v struct{ A int }
		if err := ghJSON(in, &v, "pr", "view", "7"); err != nil || v.A != 1 {
			t.Errorf("%s: %v %+v", name, err, v)
		}
	}
	for name, in := range map[string]string{"empty": "", "hint only": hint, "cut": `{"a":`, "notice only": "[notice] x\n", "wrong type": `{"a":"x"}`} {
		var v struct{ A int }
		err := ghJSON(in, &v, "pr", "view", "7")
		if err == nil || !strings.Contains(err.Error(), "gh pr view 7: unreadable answer") || !strings.Contains(err.Error(), strconv.Quote(in[:min(len(in), 200)])) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
