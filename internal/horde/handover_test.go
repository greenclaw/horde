package horde

import (
	"bytes"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestHandoverDispatchAndHelp(t *testing.T) {
	t.Setenv("HORDE_HOME", t.TempDir())
	mainDir, _ := testkit.Repo(t)

	var out, errb bytes.Buffer
	if code := run([]string{"handover", mainDir}, &out, &errb); code != 0 || errb.Len() != 0 {
		t.Fatalf("handover: exit %d stderr=%q\nstdout:\n%s", code, errb.String(), out.String())
	}
	for _, heading := range []string{
		"Unfinished tasks:",
		"Reminders:",
		"Feedback (held or unclaimed):",
		"Owner issues:",
	} {
		if !strings.Contains(out.String(), heading) {
			t.Errorf("missing %q in:\n%s", heading, out.String())
		}
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"handover", "--help"}, &out, &errb); code != 0 || errb.Len() != 0 {
		t.Fatalf("handover --help: exit %d stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), "horde handover [dir]") {
		t.Errorf("usage missing handover:\n%s", out.String())
	}
}
