package gate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// printedArgs parses the args object of the printed Workflow call.
func printedArgs(t *testing.T, call string) map[string]any {
	t.Helper()
	_, rest, ok := strings.Cut(call, `Workflow({name: "dev-review-gate", args: `)
	if !ok {
		t.Fatalf("no Workflow call in:\n%s", call)
	}
	var args map[string]any
	if err := json.NewDecoder(strings.NewReader(rest)).Decode(&args); err != nil {
		t.Fatalf("the printed args are not JSON (%v):\n%s", err, call)
	}
	return args
}

// fileArgs parses review-args.json in the task dir.
func fileArgs(t *testing.T, dir string) map[string]any {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(dir, "review-args.json"))), &args); err != nil {
		t.Fatal(err)
	}
	return args
}

// Feedback fb-b3f181f5dc: a REPL lead cannot eval a JavaScript literal; review-args.json holds exactly the printed args.
func TestReviewArgsFileEqualsPrintedCall(t *testing.T) {
	g, out, _ := proseRig(t, "session")
	testkit.Write(t, filepath.Join(g.dir, "brief.md"), devBrief("executor", "none"))
	if code := g.decide([]string{"dev-review-gate"}, nil, nil, 0); code != 3 {
		t.Fatalf("decide %d:\n%s", code, out)
	}
	path := filepath.Join(g.dir, "review-args.json")
	if !strings.Contains(out.String(), path) {
		t.Errorf("the printed line does not name %s:\n%s", path, out)
	}
	printed, file := printedArgs(t, out.String()), fileArgs(t, g.dir)
	if !reflect.DeepEqual(printed, file) {
		t.Errorf("file %v != printed %v", file, printed)
	}
	want := map[string]any{"tree": g.tree, "branch": testkit.Git(t, g.tree, "branch", "--show-current"), "head": g.head,
		"files": []any{"b.txt"}, "testsGreen": true, "smoke": map[string]any{"tier": "live", "result": "pending"}, "risks": "none: no risk list"}
	if !reflect.DeepEqual(file, want) {
		t.Errorf("args %v, want %v", file, want)
	}
}

// A detached head has no branch key in the file or the printed call.
func TestReviewArgsDetachedHasNoBranch(t *testing.T) {
	g, _, _ := proseRig(t, "session")
	testkit.Git(t, g.tree, "checkout", "-q", "--detach")
	printed, file := printedArgs(t, g.devReviewCall()), fileArgs(t, g.dir)
	if _, ok := printed["branch"]; ok {
		t.Errorf("printed args name a branch: %v", printed)
	}
	if !reflect.DeepEqual(printed, file) {
		t.Errorf("file %v != printed %v", file, printed)
	}
}

// An unwritable task dir is named in the hint, and the call is still printed.
func TestReviewArgsNotWritten(t *testing.T) {
	g, _, _ := proseRig(t, "session")
	if err := os.Chmod(g.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(g.dir, 0o755) })
	call := g.devReviewCall()
	if !strings.Contains(call, "review-args.json not written: ") {
		t.Errorf("no not-written text:\n%s", call)
	}
	printedArgs(t, call)
}
