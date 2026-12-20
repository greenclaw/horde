package report

import (
	"strings"
	"testing"
	"time"
)

func TestExitUnknownNeverProvesCheck(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	zero, one := 0, 1
	tree := "/repo"
	pass := func(at time.Time, id string) Entry {
		return Entry{TS: at, OK: true, Cmd: "go test ./...", ID: id, Tree: tree}
	}
	fail := func(at time.Time, id string, code int) Entry {
		return Entry{TS: at, OK: false, Exit: &code, Cmd: "go test ./...", ID: id, Tree: tree}
	}
	unk := func(at time.Time, id string) Entry {
		return Entry{TS: at, OK: false, ExitUnknown: true, Cmd: "go test ./...", ID: id, Tree: tree}
	}

	cases := []struct {
		name     string
		entries  []Entry
		expected int
		wantPass bool
		wantWhy  string
	}{
		{
			name:     "unknown alone refuses expected 0",
			entries:  []Entry{unk(t0, "c1")},
			expected: 0,
			wantWhy:  "exit code is unknown",
		},
		{
			name:     "unknown alone refuses expected 1",
			entries:  []Entry{unk(t0, "c1")},
			expected: 1,
			wantWhy:  "exit code is unknown (expected 1)",
		},
		{
			name:     "tampered ok=true exit=0 with ExitUnknown still refused",
			entries:  []Entry{{TS: t0, OK: true, Exit: &zero, ExitUnknown: true, Cmd: "go test ./...", ID: "c1", Tree: tree}},
			expected: 0,
			wantWhy:  "exit code is unknown",
		},
		{
			name:     "pass then unknown invalidates pass",
			entries:  []Entry{pass(t0, "c1"), unk(t0.Add(time.Second), "c2")},
			expected: 0,
			wantWhy:  "its last run had an unknown exit code",
		},
		{
			name:     "pass then unknown with non-zero expected",
			entries:  []Entry{fail(t0, "c1", 1), unk(t0.Add(time.Second), "c2")},
			expected: 1,
			wantWhy:  "its last run had an unknown exit code (expected 1)",
		},
		{
			name:     "unknown then pass succeeds",
			entries:  []Entry{unk(t0, "c1"), pass(t0.Add(time.Second), "c2")},
			expected: 0,
			wantPass: true,
		},
		{
			name:     "unknown then known failure reports failure",
			entries:  []Entry{unk(t0, "c1"), fail(t0.Add(time.Second), "c2", 1)},
			expected: 0,
			wantWhy:  "ran only and failed",
		},
		{
			name:     "known failure then unknown reports last run unknown",
			entries:  []Entry{fail(t0, "c1", 1), unk(t0.Add(time.Second), "c2")},
			expected: 0,
			wantWhy:  "its last run had an unknown exit code",
		},
		{
			name:     "same id ok and unknown cancels pass",
			entries:  []Entry{pass(t0, "dup"), unk(t0, "dup")},
			expected: 0,
			wantWhy:  "exit code is unknown",
		},
		{
			name:     "unknown with same id before ok cancels pass",
			entries:  []Entry{unk(t0, "dup"), pass(t0, "dup")},
			expected: 0,
			wantWhy:  "exit code is unknown",
		},
		{
			name:     "Claude Code failed row without ExitUnknown keeps existing message",
			entries:  []Entry{{TS: t0, OK: false, Exit: &one, Cmd: "go test ./...", ID: "cc1", Tree: tree}},
			expected: 0,
			wantWhy:  "ran only and failed",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr := proofOf(c.entries, "go test ./...", tree, c.expected, false, "")
			if c.wantPass {
				if pr.passedAt.IsZero() {
					t.Errorf("want pass, got refusal %q", proofProblem(pr, 0, "go test ./...", c.expected))
				}
				return
			}
			if !pr.passedAt.IsZero() {
				t.Fatalf("want refusal, got passedAt=%v", pr.passedAt)
			}
			got := proofProblem(pr, 0, "go test ./...", c.expected)
			if !strings.Contains(got, c.wantWhy) {
				t.Errorf("got %q, want substring %q", got, c.wantWhy)
			}
		})
	}
}
