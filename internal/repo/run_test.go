package repo

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDoneRunForTimeoutSaysTimedOut(t *testing.T) {
	if _, err := DoneRunFor(50*time.Millisecond, nil, ".", "sleep", "5"); err == nil || !strings.Contains(err.Error(), "timed out after 50ms") {
		t.Errorf("%v", err)
	}
}

func TestShellWord(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", "''"},
		{"/tmp/repo/.horde/tasks/T1", "/tmp/repo/.horde/tasks/T1"},
		{"a_b-c+d@e:f,g.h/i", "a_b-c+d@e:f,g.h/i"},
		{"/tmp/a=b/horde", "'/tmp/a=b/horde'"},
		{"/tmp/my repo/.horde/tasks/T1", "'/tmp/my repo/.horde/tasks/T1'"},
		{"/tmp/it's here", `'/tmp/it'\''s here'`},
		{"/tmp/$HOME/`id`", "'/tmp/$HOME/`id`'"},
		{"/tmp/a\"b", `'/tmp/a"b'`},
		{"/tmp/a\nb", "'/tmp/a\nb'"},
	}
	for _, tc := range cases {
		if got := ShellWord(tc.in); got != tc.want {
			t.Errorf("ShellWord(%q) = %q, want %q", tc.in, got, tc.want)
			continue
		}
		out, err := exec.Command("sh", "-c", "printf '%s' "+tc.want).Output()
		if err != nil {
			t.Errorf("sh round-trip %q failed: %v", tc.want, err)
		} else if string(out) != tc.in {
			t.Errorf("sh round-trip %q = %q, want %q", tc.want, string(out), tc.in)
		}
	}
}
