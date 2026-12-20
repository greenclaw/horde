package watch

// Handover: a read-only successor list built from live sources only (unfinished tasks, open reminders, held or
// unclaimed feedback rows, open questions of the ledger, and open owner-labelled GitHub issues).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/ship"
)

const handoverUsage = "usage: horde handover [dir]"

// handoverNow is the clock for claim lease checks; tests move it.
var handoverNow = time.Now

// RunHandover prints the five live handover sections for dir's repository. It writes nothing to disk. A source that
// fails prints its single-line error in its own section and the remaining sections still print; exit is 1 when any
// source failed, 0 when all five succeeded, 64 on bad usage.
func RunHandover(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		fmt.Fprintln(stderr, handoverUsage)
		return 64
	}
	dir := "."
	if len(args) == 1 {
		dir = args[0]
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	main := filepath.Dir(common)
	dataDir, dataErr := repo.DataDir()

	hadErr := false
	writeSection := func(i int, heading, body string, err error) {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "%s:\n", heading)
		if err != nil {
			hadErr = true
			fmt.Fprintf(stdout, "error: %s\n", repo.CollapseSpace(err.Error()))
			return
		}
		if body == "" {
			fmt.Fprintln(stdout, "(none)")
			return
		}
		fmt.Fprint(stdout, body)
		if !strings.HasSuffix(body, "\n") {
			fmt.Fprintln(stdout)
		}
	}

	tasksBody, tasksErr := handoverTasks(main, stderr)
	writeSection(0, "Unfinished tasks", tasksBody, tasksErr)

	remBody, remErr := handoverReminders(dataDir, dataErr)
	writeSection(1, "Reminders", remBody, remErr)

	fbBody, fbErr := handoverFeedback(dataDir, dataErr)
	writeSection(2, "Feedback (held or unclaimed)", fbBody, fbErr)

	qBody, qErr := handoverQuestions(dataDir, dataErr, main)
	writeSection(3, "Open owner questions", qBody, qErr)

	ownerHead, ownerBody, ownerErr := handoverOwnerIssues(main)
	writeSection(4, ownerHead, ownerBody, ownerErr)

	if hadErr {
		return 1
	}
	return 0
}

func handoverTasks(main string, stderr io.Writer) (string, error) {
	var out, errb bytes.Buffer
	if code := ship.RunTasks([]string{main}, &out, &errb); code != 0 {
		msg := strings.TrimPrefix(strings.TrimSpace(errb.String()), "horde: ")
		if msg == "" {
			msg = fmt.Sprintf("tasks exited %d", code)
		}
		return "", errors.New(msg)
	}
	if errb.Len() > 0 {
		_, _ = io.Copy(stderr, &errb)
	}
	return out.String(), nil
}

func handoverReminders(dataDir string, dataErr error) (string, error) {
	if dataErr != nil {
		return "", dataErr
	}
	rows, err := readReminders(dataDir)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	unlock, err := lockClaimsRead(dataDir)
	if err != nil {
		return "", err
	}
	defer unlock()
	var b strings.Builder
	for _, r := range rows {
		id := reminderID(r)
		c, _, readable, err := readClaim(claimPath(dataDir, id))
		if err != nil {
			return "", err
		}
		if readable && c.DoneAt != nil {
			continue
		}
		repoName := ""
		if r.Repo != "" {
			repoName = filepath.Base(r.Repo)
		}
		first, _, _ := strings.Cut(r.Text, "\n")
		first = strings.TrimRight(first, "\r")
		fmt.Fprintf(&b, "%s  %s  %s  %s\n", id, reminderWhen(r), repoName, capRunes(first, 120))
	}
	return b.String(), nil
}

func handoverFeedback(dataDir string, dataErr error) (string, error) {
	if dataErr != nil {
		return "", dataErr
	}
	state, err := loadWatchState(filepath.Join(dataDir, "watch.json"))
	if err != nil {
		return "", err
	}
	events, err := feedbackEvents(dataDir)
	if err != nil || len(events) == 0 {
		return "", err
	}
	unlock, err := lockClaimsRead(dataDir)
	if err != nil {
		return "", err
	}
	defer unlock()
	now := handoverNow()
	var b strings.Builder
	for _, e := range events {
		c, found, readable, err := readClaim(claimPath(dataDir, e.id))
		if err != nil {
			return "", err
		}
		if readable && c.DoneAt != nil {
			continue
		}
		activeLease := readable && now.Before(c.LeaseUntil)
		if slices.Contains(state.Seeded, e.id) && !activeLease {
			continue
		}
		status := "unclaimed"
		switch {
		case activeLease:
			status = fmt.Sprintf("held by %s until %s (liveness not checked)", repo.CollapseSpace(c.Session), c.LeaseUntil.Local().Format("2006-01-02"))
		case readable:
			status = "unclaimed (expired " + c.LeaseUntil.Local().Format("2006-01-02") + ")"
		case found && !readable:
			status = "unclaimed (corrupt claim)"
		}
		first, _, _ := strings.Cut(e.text, "\n")
		first = strings.TrimRight(first, "\r")
		fmt.Fprintf(&b, "%s  %s  %s  %s\n", e.id, status, e.repo, capRunes(first, 120))
	}
	return b.String(), nil
}

// handoverQuestions is the open questions of the ledger, every repository, main's first.
func handoverQuestions(dataDir string, dataErr error, main string) (string, error) {
	if dataErr != nil {
		return "", dataErr
	}
	qs, err := openQuestions(dataDir, repo.Canon(main))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	now := handoverNow()
	for _, q := range qs {
		fmt.Fprintln(&b, q.line(now))
	}
	return b.String(), nil
}

func handoverOwnerIssues(main string) (heading, body string, err error) {
	slug := githubSlug(main)
	if slug == "" {
		return "Owner issues", "(none: no GitHub origin)\n", nil
	}
	heading = fmt.Sprintf("Owner issues (%s)", slug)
	issues, err := listOwnerIssues(context.Background(), slug)
	if err != nil {
		return heading, "", err
	}
	var b strings.Builder
	for _, is := range issues {
		fmt.Fprintf(&b, "%s#%d  %s\n", slug, is.Number, repo.CollapseSpace(is.Title))
	}
	if len(issues) >= ownerLimit {
		fmt.Fprintf(&b, "(truncated at %d issues: gh issue list -R %s --label owner)\n", ownerLimit, slug)
	}
	return heading, b.String(), nil
}

// lockClaimsRead takes a shared flock on an existing claims/.lock without creating directories or files, serializing
// against take.go's exclusive lockClaims while keeping handover strictly read-only.
func lockClaimsRead(dir string) (func(), error) {
	path := filepath.Join(dir, "claims", ".lock")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}
