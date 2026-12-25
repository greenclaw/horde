package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/mail"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

var taskBranchRe = regexp.MustCompile(`^(?:feature/)?task/([A-Za-z0-9][A-Za-z0-9._-]*)$`)

// taskBlock is the text a session-start event after a compaction or resume adds in a task worktree: the task id and brief,
// the branch head, the newest fix round and whether a later claim answered it, the report state. Empty when cwd is not a
// task worktree; a read error drops only its own line. One git call, no network.
func taskBlock(cwd, main string) string {
	out, err := repo.GitOut("-C", cwd, "rev-parse", "--show-toplevel", "HEAD", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	// rev-parse prints one line per argument, in argument order.
	parts := strings.Split(strings.TrimSpace(out), "\n")
	if len(parts) != 3 {
		return ""
	}
	top, head, branch := parts[0], parts[1], parts[2]
	m := taskBranchRe.FindStringSubmatch(branch)
	if m == nil || repo.SamePath(top, main) {
		return ""
	}
	id := m[1]
	dir := filepath.Join(main, ".horde", "tasks", id)
	brief := filepath.Join(dir, "brief.md")
	if fi, err := os.Stat(brief); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	lines := []string{"Task " + id + ". Brief: " + brief + ". Branch " + branch + " at " + short(head) + "."}
	if l := roundLine(dir); l != "" {
		lines = append(lines, l)
	}
	if l := reportLine(dir); l != "" {
		lines = append(lines, l)
	}
	lines = append(lines, "Re-read the brief and the open fix round before going on.")
	return strings.Join(lines, "\n")
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// roundLine names the newest fix-round-<N>.md and whether a passing claim came after it was sent (the newest
// message or fix-round row of sends.jsonl for that file, else the file's mtime). A claim on the head an unproven message
// was sent on answers nothing: the round may never have arrived, and horde gate gives it to the lead.
func roundLine(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	best, name := -1, ""
	for _, e := range entries {
		if m := executor.FixRoundFile.FindStringSubmatch(e.Name()); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > best {
				best, name = n, e.Name()
			}
		}
	}
	if name == "" {
		return ""
	}
	path := filepath.Join(dir, name)
	row, sent, ok, err := lastSent(dir, name)
	if err != nil {
		return "" // an unreadable sends.jsonl drops the line rather than date the round wrongly
	}
	if !ok {
		fi, err := os.Stat(path)
		if err != nil {
			return ""
		}
		sent = fi.ModTime()
	}
	var sc report.StopCheck
	b, err := os.ReadFile(filepath.Join(dir, "stop-check.json"))
	if err != nil && !os.IsNotExist(err) || err == nil && json.Unmarshal(b, &sc) != nil {
		return "" // an unreadable stop check drops the line: open or answered is unknown
	}
	if sc.OK {
		at, err := time.Parse(time.RFC3339Nano, sc.CheckedAt)
		if err != nil {
			return ""
		}
		// sends.jsonl rows have whole seconds: a claim in the send's own second may precede it and does not count
		// (watch's staleClaim reads them the same way).
		unseen := row.Kind == "message" && ((mail.IsMailID(row.SendID) && mail.IsUntaken(row.SendID)) || (!row.Proven() && (row.Head == "" || row.Head == sc.Head)))
		if at.Truncate(time.Second).After(sent.Truncate(time.Second)) && !unseen {
			if sc.Head == "" {
				return "Fix round: " + path + ", answered by a later claim."
			}
			return "Fix round: " + path + ", answered by the claim at " + short(sc.Head) + "."
		}
	}
	return "Fix round: " + path + ", open."
}

// lastSent is the newest message or fix-round row of sends.jsonl whose file is name, and its time; a refused or failed
// attempt sent nothing and does not count.
// A missing file is no row; an unreadable file, a row that is not JSON or a matching row without a valid time is an error.
func lastSent(dir, name string) (last executor.SendRow, lastAt time.Time, found bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "sends.jsonl"))
	if os.IsNotExist(err) {
		return last, lastAt, false, nil
	} else if err != nil {
		return last, lastAt, false, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var row executor.SendRow
		if err := json.Unmarshal([]byte(l), &row); err != nil {
			return last, lastAt, false, err
		}
		if (row.Kind != "message" && row.Kind != "fix-round") || filepath.Base(row.File) != name {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, row.At)
		if err != nil {
			return last, lastAt, false, err
		}
		untaken := mail.IsMailID(row.SendID) && mail.IsUntaken(row.SendID)
		row.Result, at = mail.ResolveRow(row.SendID, row.Result, at)
		if !untaken && (strings.HasPrefix(row.Result, "refused") || strings.HasPrefix(row.Result, "failed")) {
			continue
		}
		if !found || !at.Before(lastAt) {
			last, lastAt, found = row, at, true
		}
	}
	return last, lastAt, found, nil
}

func reportLine(dir string) string {
	path := filepath.Join(dir, "report.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "Report: no report yet."
	}
	var r struct {
		Status string `json:"status"`
	}
	if err != nil || json.Unmarshal(b, &r) != nil {
		return "" // unreadable: the line is dropped, as any read error drops its own line
	}
	if r.Status == "" {
		return "Report: " + path + ", status not set yet."
	}
	return "Report: " + path + ", status " + r.Status + "."
}
