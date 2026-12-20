package watch

// Questions: the machine-wide ledger of open owner questions in <data dir>/questions.jsonl. A question is asked once
// (horde ask) and stays open until a later row answers, rejects or withdraws it: no lease, no expiry. horde handover and
// the daily owner notice of horde watch read it. horde never writes project memory: answer and reject print the note
// line for the session to write itself.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
)

const questionsUsage = "usage: horde ask [--repo <dir>] [--task <task dir>] [--issue owner/repo/N] [--] <text...> | --file <file>\n" +
	"       horde answer <id> <text...> | --file <file>\n" +
	"       horde reject <id> <option> - <reason>\n" +
	"       horde withdraw <id> <reason...>\n" +
	"       horde questions [--open] [--all] [--repo <dir>]"

const questionRunes = 100

var (
	questionIDRe = regexp.MustCompile(`^q-[0-9a-f]{10}$`)
	// issueRe takes owner/repo#N, owner/repo/N or the issue's URL (a dispatcher's line with # stays sandboxed);
	// groups 1+3 are owner/repo, 2+4 the number.
	issueRe = regexp.MustCompile(`^(?:([\w.-]+/[\w.-]+)[#/]([0-9]+)|https://github\.com/([\w.-]+/[\w.-]+)/issues/([0-9]+)/?)$`)
)

// questionRow is one ledger row; ID is the question's id on every kind (ask, answer, reject, withdraw).
type questionRow struct {
	ID      string `json:"id"`
	TS      string `json:"ts"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Repo    string `json:"repo"`
	Task    string `json:"task"`
	Issue   string `json:"issue"`
	Text    string `json:"text"`
}

// question is an asked question and the latest row that closed it (nil while open).
type question struct {
	ask   questionRow
	close *questionRow
}

// RunQuestions runs horde ask, answer, reject, withdraw and questions (cmd).
func RunQuestions(cmd string, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, questionsUsage)
		return 0
	}
	var err error
	switch cmd {
	case "ask":
		err = runAsk(args, stdout, stderr)
	case "answer", "reject", "withdraw":
		err = runCloseQuestion(cmd, args, stdout)
	case "questions":
		err = runListQuestions(args, stdout)
	default:
		err = errUsage
	}
	if errors.Is(err, errUsage) {
		fmt.Fprintln(stderr, questionsUsage)
		return 64
	}
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	return 0
}

var errUsage = errors.New("usage")

// takeFlags takes the named flags (each with one value) from the front of args, up to the first other word or "--";
// the rest is the text, so a flag-like word inside the text stays text.
func takeFlags(args []string, names ...string) (map[string]string, []string, error) {
	vals := map[string]string{}
	i := 0
	for ; i < len(args) && slices.Contains(names, args[i]); i += 2 {
		if i+1 >= len(args) {
			return nil, nil, errUsage
		}
		vals[args[i]] = args[i+1]
	}
	if i < len(args) && args[i] == "--" {
		i++
	}
	return vals, args[i:], nil
}

// questionText is the text of the words, or of --file (never both).
func questionText(vals map[string]string, words []string) (string, error) {
	if f, ok := vals["--file"]; ok {
		if len(words) > 0 {
			return "", errUsage
		}
		text, err := feedbackFile(f)
		if err != nil {
			return "", fmt.Errorf("refused %v", err)
		}
		return strings.TrimSpace(text), nil
	}
	return strings.TrimSpace(strings.Join(words, " ")), nil
}

// mainOf is the canonical main checkout of dir's repository.
func mainOf(dir string) (string, error) {
	common, err := repo.CommonDir(dir)
	if err != nil {
		return "", err
	}
	return repo.Canon(filepath.Dir(common)), nil
}

func runAsk(args []string, stdout, stderr io.Writer) error {
	vals, words, err := takeFlags(args, "--file", "--repo", "--task", "--issue")
	if err != nil {
		return err
	}
	text, err := questionText(vals, words)
	if err != nil {
		return err
	}
	if text == "" {
		return errUsage
	}
	row := questionRow{Kind: "ask", Text: text, Issue: vals["--issue"]}
	if d, ok := vals["--repo"]; ok {
		if row.Repo, err = mainOf(d); err != nil {
			return fmt.Errorf("--repo %s: %v", d, err)
		}
	}
	var cwdErr error
	if _, ok := vals["--repo"]; !ok {
		row.Repo, cwdErr = mainOf(".")
	}
	if t, ok := vals["--task"]; ok {
		abs, err := filepath.Abs(t)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			return fmt.Errorf("--task %s: not a directory", t)
		}
		row.Task = abs
	}
	if row.Issue != "" {
		m := issueRe.FindStringSubmatch(row.Issue)
		if m == nil {
			return fmt.Errorf("--issue %q: want owner/repo#N, owner/repo/N or https://github.com/owner/repo/issues/N", row.Issue)
		}
		row.Issue = m[1] + m[3] + "#" + m[2] + m[4]
	}
	id, err := recordQuestion(row)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, id)
	if why := unnoticed(row.Repo, cwdErr); why != "" {
		fmt.Fprintf(stderr, "horde: note: %s %s: no daily owner notice carries it (horde questions and handover still list it)\n", id, why)
	}
	return nil
}

// unnoticed says why horde watch's owner notice, which reads only registered repositories, never carries a question of
// repoMain; "" when it does.
func unnoticed(repoMain string, cwdErr error) string {
	if repoMain == "" {
		return fmt.Sprintf("names no repository (the cwd's: %s); ask again with --repo <dir> if it belongs to one", repo.CollapseSpace(cwdErr.Error()))
	}
	repos, err := repo.ReadRepos()
	if err != nil {
		return fmt.Sprintf("may not reach it: the repos registry cannot be read (%v)", err)
	}
	for _, r := range repos {
		if repo.Canon(r) == repoMain {
			return ""
		}
	}
	return "names " + repoMain + ", which is not registered (run horde init there)"
}

func runCloseQuestion(kind string, args []string, stdout io.Writer) error {
	if len(args) < 1 {
		return errUsage
	}
	id, rest := args[0], args[1:]
	if !questionIDRe.MatchString(id) {
		return fmt.Errorf("%q is not a question id (q-<10 hex>)", id)
	}
	vals := map[string]string{}
	if kind == "answer" {
		var err error
		if vals, rest, err = takeFlags(rest, "--file"); err != nil {
			return err
		}
	}
	text, err := questionText(vals, rest)
	if err != nil {
		return err
	}
	option, reason, cut := strings.Cut(text, " - ")
	switch {
	case text == "":
		return errUsage
	case kind == "reject" && (!cut || strings.TrimSpace(option) == "" || strings.TrimSpace(reason) == ""):
		return fmt.Errorf("reject needs \"<option> - <reason>\" (with \" - \" between them): %q", text)
	}
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	var asked questionRow
	_, err = appendQuestion(dir, questionRow{ID: id, Kind: kind, Text: text}, func(qs map[string]*question) error {
		q := qs[id]
		if q == nil {
			return fmt.Errorf("no question %s (horde questions --all)", id)
		}
		if q.close != nil {
			return fmt.Errorf("%s is already %s: %s", id, closedWord(q.close.Kind), q.close.Text)
		}
		asked = q.ask
		return nil
	})
	if err != nil {
		return err
	}
	day := time.Now().Format("2006-01-02")
	switch kind {
	case "answer":
		fmt.Fprintf(stdout, "answered %s; write this line to the project's memory with your own Write tool (horde writes no memory):\nDecision (%s): %s -> %s\n",
			id, day, repo.CollapseSpace(asked.Text), repo.CollapseSpace(text))
	case "reject":
		fmt.Fprintf(stdout, "rejected %s; write this line to the project's memory with your own Write tool (horde writes no memory):\nRejected (%s): %s - %s\n",
			id, day, repo.CollapseSpace(option), repo.CollapseSpace(reason))
	default:
		fmt.Fprintf(stdout, "withdrew %s\n", id)
	}
	return nil
}

func closedWord(kind string) string {
	switch kind {
	case "answer":
		return "answered"
	case "reject":
		return "rejected"
	}
	return "withdrawn"
}

// recordQuestion appends an ask row with a new id.
func recordQuestion(row questionRow) (string, error) {
	dir, err := repo.DataDir()
	if err != nil {
		return "", err
	}
	row.Kind = "ask"
	return appendQuestion(dir, row, nil)
}

// appendQuestion appends row under the ledger's lock after check (given the ledger) passes; an ask gets its new id,
// every row the caller's session title.
func appendQuestion(dir string, row questionRow, check func(map[string]*question) error) (string, error) {
	row.Session = callerTitle() // before the lock: agent-deck may be slow
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	unlock, err := lockFile(filepath.Join(dir, "questions.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	rows, err := readQuestions(dir)
	if err != nil {
		return "", err
	}
	qs := ledger(rows)
	if check != nil {
		if err := check(qs); err != nil {
			return "", err
		}
	}
	now := time.Now()
	row.TS = now.Format(time.RFC3339)
	if row.Kind == "ask" {
		for n := 0; row.ID == "" || qs[row.ID] != nil; n++ {
			row.ID = "q-" + repo.Sum(fmt.Sprintf("%d\n%d\n%s", now.UnixNano(), n, row.Text))[:10]
		}
	}
	line, err := json.Marshal(row)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(dir, "questions.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return row.ID, err
}

// callerTitle is the agent-deck title of the calling session, "" outside one; its id when the listing fails.
func callerTitle() string {
	id := os.Getenv("AGENTDECK_INSTANCE_ID")
	if id == "" {
		return ""
	}
	var rows []struct{ ID, Title string }
	if deck.ListAll(&rows) == nil {
		for _, r := range rows {
			if r.ID == id && r.Title != "" {
				return r.Title
			}
		}
	}
	return id // ponytail: the id still names the asker when agent-deck cannot be read
}

// readQuestions reads the complete rows of the ledger in file order; a missing file is no rows. It creates nothing.
func readQuestions(dir string) ([]questionRow, error) {
	data, err := os.ReadFile(filepath.Join(dir, "questions.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []questionRow
	for _, line := range strings.SplitAfter(string(data), "\n") {
		var r questionRow
		if !strings.HasSuffix(line, "\n") || json.Unmarshal([]byte(line), &r) != nil || r.ID == "" {
			continue
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// ledger folds rows into questions by id: the first ask makes a question, the latest other row closes it.
func ledger(rows []questionRow) map[string]*question {
	qs := map[string]*question{}
	for _, r := range rows {
		switch q := qs[r.ID]; {
		case r.Kind == "ask" && q == nil:
			qs[r.ID] = &question{ask: r}
		case r.Kind != "ask" && q != nil:
			q.close = &r
		}
	}
	return qs
}

// questionList is the ledger's questions newest first (all, or only the open ones); repo, when set, keeps only that
// repository's.
func questionList(rows []questionRow, all bool, repoMain string) []*question {
	qs := ledger(rows)
	var out []*question
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		q := qs[r.ID]
		if r.Kind != "ask" || q == nil || q.ask.TS != r.TS || !all && q.close != nil || repoMain != "" && q.ask.Repo != repoMain {
			continue
		}
		out = append(out, q)
	}
	return out
}

// line is the one-line form: id, age, repository short name, text (and, once closed, how).
func (q *question) line(now time.Time) string {
	name := "-"
	if q.ask.Repo != "" {
		name = filepath.Base(q.ask.Repo)
	}
	text := capRunes(repo.CollapseSpace(q.ask.Text), questionRunes)
	if q.close != nil {
		text = closedWord(q.close.Kind) + ": " + text + " -> " + capRunes(repo.CollapseSpace(q.close.Text), questionRunes)
	}
	return fmt.Sprintf("%s  %s  %s  %s", q.ask.ID, age(q.ask.TS, now), name, text)
}

func age(ts string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return "?"
	}
	switch d := now.Sub(t); {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func runListQuestions(args []string, stdout io.Writer) error {
	all, repoMain := false, ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--open":
		case "--all":
			all = true
		case "--repo":
			if i+1 >= len(args) {
				return errUsage
			}
			i++
			m, err := mainOf(args[i])
			if err != nil {
				return fmt.Errorf("--repo %s: %v", args[i], err)
			}
			repoMain = m
		default:
			return errUsage
		}
	}
	dir, err := repo.DataDir()
	if err != nil {
		return err
	}
	rows, err := readQuestions(dir)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, q := range questionList(rows, all, repoMain) {
		fmt.Fprintln(stdout, q.line(now))
	}
	return nil
}

// openQuestions is the open questions of every repository, newest first, those of first (a main checkout) leading.
func openQuestions(dir, first string) ([]*question, error) {
	rows, err := readQuestions(dir)
	if err != nil {
		return nil, err
	}
	qs := questionList(rows, false, "")
	slices.SortStableFunc(qs, func(a, b *question) int {
		ai, bi := a.ask.Repo == first, b.ask.Repo == first
		switch {
		case ai && !bi:
			return -1
		case bi && !ai:
			return 1
		}
		return 0
	})
	return qs, nil
}
