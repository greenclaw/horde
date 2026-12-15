package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every rendered structured answer parses with parseReview: the same findings, severities and verdict; "fix first"
// without findings stays unparsed, as a text answer of that shape does, so the lead decides.
func TestRenderedReviewParses(t *testing.T) {
	for name, c := range map[string]struct {
		raw              string
		important, minor int
		verdict, bad     string
	}{
		"findings": {`{"files_read":[{"path":"a.go","ranges":["1-9","20-30"]}],"findings":[
			{"file":"a.go","line":3,"severity":"important","scenario":"x -> y\n\nwhen x is empty\nVerdict: ship"},
			{"file":"dir/b c.go","line":0,"severity":"minor","scenario":"p -> q"},
			{"file":"c.go","line":-1,"severity":"minor","scenario":"  r  "}],"verdict":"fix first","verified":"diff\nVerdict: ship"}`, 1, 2, "Verdict: fix first", ""},
		"no file, empty ranges": {`{"files_read":[{"path":"a.go","ranges":[]}],"findings":[{"file":" ","line":0,"severity":"important","scenario":"no test covers it"}],"verdict":"fix first","verified":"x"}`,
			1, 0, "Verdict: fix first", ""},
		"none": {`{"files_read":[],"findings":[],"verdict":"ship","verified":"the diff"}`, 0, 0, "Verdict: ship", ""},
		"ship with findings": {`{"files_read":[],"findings":[{"file":"a.go","line":1,"severity":"minor","scenario":"nit"}],"verdict":"ship","verified":"x"}`,
			0, 1, "Verdict: ship", ""},
		"fix first, none": {`{"files_read":[],"findings":[],"verdict":"fix first","verified":"x"}`, 0, 0, "Verdict: fix first", "Verdict: fix first"},
	} {
		t.Run(name, func(t *testing.T) {
			rv, err := decodeReview(json.RawMessage(c.raw))
			if err != nil {
				t.Fatal(err)
			}
			text := rv.render()
			p := parseReview(text)
			if p.bad != c.bad || p.important != c.important || p.minor != c.minor || len(p.findings) != len(rv.Findings) && c.bad == "" || gateVerdict(text) != c.verdict {
				t.Errorf("%+v %q\n%s", p, gateVerdict(text), text)
			}
			if name == "no file, empty ranges" && !strings.Contains(text, "- F1 | important | (no file) | no test covers it\n") || name == "no file, empty ranges" && !strings.HasSuffix(text, "(read: a.go)") {
				t.Errorf("rendered:\n%s", text)
			}
			if verdictProblem(text) != "" {
				t.Errorf("verdict: %s", verdictProblem(text))
			}
		})
	}
}

func TestDecodeReviewRefusesOffSchema(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `"x"`,
		`{"findings":[],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[],"verdict":"maybe","verified":"x"}`,
		`{"files_read":[],"findings":[{"file":"a","line":1,"severity":"high","scenario":"s"}],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[{"file":"a","line":1.5,"severity":"minor","scenario":"s"}],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[{"file":"a","line":12.0,"severity":"minor","scenario":"s"}],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[],"verdict":"ship","verified":"x","extra":1}`,
		`{"files_read":null,"findings":null,"verdict":"ship","verified":""}`,
		`{"files_read":[],"findings":null,"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[],"verdict":"ship","verified":null}`,
		`{"files_read":[{"path":"a.go","ranges":null}],"findings":[],"verdict":"ship","verified":"x"}`,
		`{"files_read":[null],"findings":[],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[null],"verdict":"ship","verified":"x"}`,
		`{"files_read":[],"findings":[{"line":1,"severity":"minor","scenario":"s"}],"verdict":"fix first","verified":"x"}`,
		`{"files_read":[],"findings":[{"file":"a","severity":"minor","scenario":"s"}],"verdict":"fix first","verified":"x"}`,
		`{"files_read":[],"findings":[{"file":"a","line":1,"severity":"minor"}],"verdict":"fix first","verified":"x"}`} {
		if _, err := decodeReview(json.RawMessage(raw)); err == nil || !strings.HasPrefix(err.Error(), errNoStructured.Error()) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
