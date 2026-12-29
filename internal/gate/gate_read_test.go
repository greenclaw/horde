package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/testkit"
)

func TestReadsRange(t *testing.T) {
	from, head, tree := "aaaaaaa1111111", "bbbbbbb2222222", "/w/t"
	trees := []string{tree}
	const no, exact, wide = 0, 1, 2
	for cmd, want := range map[string]int{
		"git diff aaaaaaa..bbbbbbb":                exact,
		"git diff aaaaaaa...HEAD -- a.go":          exact,
		"git diff aaaaaaa bbbbbbb":                 exact,
		"git diff aaaaaaa..bbbbbbb 2>&1":           exact,
		`git diff "aaaaaaa..bbbbbbb"`:              exact,
		"git diff aaaaaaa..":                       exact,
		"git diff aaaaaaa..bbbbbbb 2>/dev/null":    no,
		"git diff aaaaaaa1111111":                  exact,
		"git diff -U5 aaaaaaa HEAD -- a.go":        exact,
		"git diff aaaaaaa ccccccc":                 no,
		"git diff HEAD":                            no,
		"git diff aaaaaaa bbbbbbb a.go":            wide,
		"git -C /w/t diff aaaaaaa..bbbbbbb2222222": exact,
		"git -C '/w/t' diff aaaaaaa..HEAD":         exact,
		"git show bbbbbbb":                         exact,
		"git log -p aaaaaaa..bbbbbbb":              exact,
		"git log --patch aaaaaaa..HEAD":            exact,
		"git diff aaaaaaa..bbbbbbb | head":         no,
		"git diff aaaaaaa..bbbbbbb; cat /dev/null": no,
		"git -C /other diff aaaaaaa..bbbbbbb":      no,
		"git diff ccccccc..bbbbbbb":                wide,
		"git diff aaaaaaa..ccccccc":                no,
		"git diff aaa..bbb":                        no,
		"git diff":                                 no,
		"git blame bbbbbbb a.go":                   no,
		"git diff bbbbbbb^2 bbbbbbb":               wide,
		"git diff HEAD^2 HEAD":                     wide,
		"git diff origin/main HEAD -- a.go":        wide,
		"git diff --stat origin/main...HEAD":       wide,
		"git diff origin/main..":                   wide,
		"git -C /w/t diff HEAD~3..bbbbbbb":         wide,
		"git -C /other diff HEAD~3..HEAD":          no,
		"git diff origin/main ccccccc":             no,
		"git diff origin/main..ccccccc":            no,
		"git diff ..HEAD":                          no,
		"git diff origin/main HEAD a.go":           wide,
		"git diff x..HEAD y..HEAD":                 no,
		"git diff HEAD~1 HEAD | cat":               no,
		"git diff HEAD~1 HEAD > /tmp/x":            no,
		"git diff origin/main..HEAD a.go b.go":     wide,
		"git diff a.go origin/main..HEAD":          no,
		"git diff --no-index a.go HEAD":            no,
		"git diff --output=x HEAD~1 HEAD":          no,
		"git diff --output x HEAD~1 HEAD":          no,
		"git diff origin/main HEAD x..y":           no,
		"git log HEAD~1..HEAD":                     no,
		"git show --remerge-diff bbbbbbb":          no, // what a merge's author decided, not the range
		"git show HEAD~1":                          no,
	} {
		e, w := readsRange(cmd, trees, from, head)
		if got := map[[2]bool]int{{true, false}: exact, {false, true}: wide}[[2]bool{e, w}]; got != want || e && w {
			t.Errorf("%q: exact %v wide %v, want %d", cmd, e, w, want)
		}
	}
}

func TestReadsRangeQuotedSpacePath(t *testing.T) {
	from, head := "aaaaaaa1111111", "bbbbbbb2222222"
	spaceTree, plainTree, quoteTree, aposTree, metaTree, aposMetaTree := "/w/my repo", "/w/t", `/w/my "repo"`, "/w/it's/repo", "/w/R&D;a|b<c>d`e$f/repo", "/w/it's&co/repo"
	trees := []string{spaceTree, plainTree, quoteTree, aposTree, metaTree, aposMetaTree}
	for name, tc := range map[string]struct {
		cmd   string
		exact bool
		graph bool
	}{
		"double-quoted space path":         {`git -C "` + spaceTree + `" diff ` + from + `..` + head, true, false},
		"single-quoted space path":         {`git -C '` + spaceTree + `' diff ` + from + `..` + head, true, false},
		"single-quoted apostrophe path":    {`git -C ` + repo.ShellWord(aposTree) + ` diff ` + from + `..` + head, true, false},
		"single-quoted apos graph log":     {`git -C ` + repo.ShellWord(aposTree) + ` log --graph -p ` + from + `..` + head, true, true},
		"single-quoted metachar path":      {`git -C ` + repo.ShellWord(metaTree) + ` diff ` + from + `..` + head, true, false},
		"single-quoted apos+meta path":     {`git -C ` + repo.ShellWord(aposMetaTree) + ` diff ` + from + `..` + head, true, false},
		"single-quoted meta then &&":       {`git -C ` + repo.ShellWord(metaTree) + ` diff ` + from + `..` + head + ` && echo x`, false, false},
		"single-quoted meta then pipe":     {`git -C ` + repo.ShellWord(metaTree) + ` diff ` + from + `..` + head + ` | head`, false, false},
		"unquoted path without space":      {`git -C ` + plainTree + ` diff ` + from + `..` + head, true, false},
		"double-quoted space graph log":    {`git -C "` + spaceTree + `" log --graph -p ` + from + `..` + head, true, true},
		"single-quoted space graph log":    {`git -C '` + spaceTree + `' log --graph -p ` + from + `..` + head, true, true},
		"unclosed double quote":            {`git -C "` + spaceTree + ` diff ` + from + `..` + head, false, false},
		"unclosed single quote":            {`git -C '` + spaceTree + ` diff ` + from + `..` + head, false, false},
		"separator semicolon":              {`git -C "` + spaceTree + `" diff ` + from + `..` + head + `; echo x`, false, false},
		"separator and-and":                {`git -C "` + spaceTree + `" diff ` + from + `..` + head + ` && echo x`, false, false},
		"separator pipe":                   {`git -C "` + spaceTree + `" diff ` + from + `..` + head + ` | head`, false, false},
		"separator newline":                {`git -C "` + spaceTree + `" diff ` + from + `..` + head + "\necho x", false, false},
		"separator carriage return":        {`git -C "` + spaceTree + `" diff ` + from + `..` + head + "\recho x", false, false},
		"command substitution bare":        {`git -C "` + spaceTree + `" diff $(echo ` + from + `..` + head + `)`, false, false},
		"command substitution dquoted":     {`git -C "` + spaceTree + `" diff "$(echo ` + from + `..` + head + `)"`, false, false},
		"backtick bare":                    {`git -C "` + spaceTree + `" diff ` + "`echo " + from + ".." + head + "`", false, false},
		"backtick dquoted":                 {`git -C "` + spaceTree + `" diff "` + "`echo " + from + ".." + head + "`" + `"`, false, false},
		"joined double-quoted and bare":    {`git -C "/w/my "repo diff ` + from + `..` + head, false, false},
		"joined bare and double-quoted":    {`git -C /w/"my repo" diff ` + from + `..` + head, false, false},
		"joined double and single quoted":  {`git -C "/w/my "'repo' diff ` + from + `..` + head, false, false},
		"joined bare and single-quoted":    {`git -C /w/'my repo' diff ` + from + `..` + head, false, false},
		"escaped closing double quote":     {`git -C "` + spaceTree + `\" diff ` + from + `..` + head, false, false},
		"unknown escape in double quote":   {`git -C "/w/my\trepo" diff ` + from + `..` + head, false, false},
		"backslash outside quotes":         {`git -C /w/my\ repo diff ` + from + `..` + head, false, false},
		"wrong tree with quotes":           {`git -C "/w/other repo" diff ` + from + `..` + head, false, false},
		"double-quoted space with 2>&1":    {`git -C "` + spaceTree + `" diff ` + from + `..` + head + ` 2>&1`, true, false},
		"unclosed double quote on range":   {`git -C "` + spaceTree + `" diff "` + from + `..` + head, false, false},
		"escaped quote inside path":        {`git -C "/w/my \"repo\"" diff ` + from + `..` + head, true, false},
		"long flag with double-quoted val": {`git log -p --format="%H" ` + from + `..` + head, true, false},
		"long flag with single-quoted val": {`git log -p --format='%h %s' --graph ` + from + `..` + head, true, true},
		"long flag quoted trailing junk":   {`git log -p --format="%H"x ` + from + `..` + head, false, false},
		"long flag quoted graph decoy":     {`git log -p --format="--graph" ` + from + `..` + head, true, false},
		"long flag quoted output denied":   {`git diff --output="x" HEAD~1 HEAD`, false, false},
		"empty double-dash flag quoted":    {`git log -p --="x" ` + from + `..` + head, false, false},
		"long flag sub-prefix dquoted":     {`git log -p --pretty=format:"%h %s" ` + from + `..` + head, true, false},
		"long flag sub-prefix squoted":     {`git log -p --format=format:'%H' ` + from + `..` + head, true, false},
		"long flag date format squoted":    {`git log -p --date=format:'%Y' ` + from + `..` + head, true, false},
		"short flag quoted value":          {`git log -p -S"foo" ` + from + `..` + head, true, false},
		"short flag -C joined rejected":    {`git -C"` + spaceTree + `" diff ` + from + `..` + head, false, false},
		"pathspec mixed quotes after --":   {`git diff ` + from + `..` + head + ` -- docs/"a b".md`, true, false},
		"pathspec unclosed after --":       {`git diff ` + from + `..` + head + ` -- docs/"unclosed.md`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			exact, wide := readsRange(tc.cmd, trees, from, head)
			if exact != tc.exact || wide {
				t.Errorf("readsRange(%q) = (exact=%v, wide=%v), want (exact=%v, wide=false)", tc.cmd, exact, wide, tc.exact)
			}
			if tc.exact && isGraphLog(tc.cmd, trees) != tc.graph {
				t.Errorf("isGraphLog(%q) = %v, want %v", tc.cmd, !tc.graph, tc.graph)
			}
		})
	}
}

func TestGitQuote(t *testing.T) {
	for p, want := range map[string]string{"b.txt": "b.txt", "ü.txt": `\303\274.txt`, "a\"b\\c": `a\"b\\c`, "a\tb\rc\x01": `a\tb\rc\001`} {
		if got := gitQuote(p); got != want {
			t.Errorf("%q: %q, want %q", p, got, want)
		}
	}
}

func TestRefusedSectionParses(t *testing.T) {
	answer, err := withRefused(testkit.GateClean, []string{"Bash " + strings.Repeat("x", 200), "Read /a"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := parseReview(answer); p.bad != "" {
		t.Errorf("unparsed: %s", p.bad)
	}
	if got := refusedNote(answer); got != " (2 refused: Bash "+strings.Repeat("x", 75)+")" {
		t.Errorf("%q", got)
	}
	if refusedNote(testkit.GateClean) != "" {
		t.Error("a note without a section")
	}
	own := testkit.GateClean + "\nRefused calls:\n- Bash a\n- Bash b\n- Bash c"
	for refused, want := range map[string]string{"Read /a": " (1 refused: Read /a)", "": ""} { // the answer's own section is not gate's
		var calls []string
		if refused != "" {
			calls = []string{refused}
		}
		if answer, _ := withRefused(own, calls, nil); refusedNote(answer) != want || parseReview(answer).bad != "" {
			t.Errorf("%q: %q", refused, answer)
		}
	}
}

func TestTranscriptFoundByIDAlone(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	p := filepath.Join(config, "projects", "a-hashed-name-123", "s-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, p, "")
	if got, err := transcriptPath(t.TempDir(), "s-1"); err != nil || got != p {
		t.Errorf("%q %v", got, err)
	}
}

func TestGateToolRules(t *testing.T) {
	tree := t.TempDir()
	allow, deny := toolRules(tree)
	for _, want := range []string{"Bash(git -C " + tree + " diff:*)", "Bash(git -C " + tree + " ls-files:*)", "Bash(git diff:*)"} {
		if !slices.Contains(allow, want) {
			t.Errorf("allow lacks %q: %q", want, allow)
		}
	}
	if !slices.Contains(deny, "Bash(git -C*--output*)") {
		t.Errorf("deny: %q", deny)
	}
}

// readRig is a worktree whose branch adds b.txt and ü.txt and renames a.txt to r.txt on the base, then merges a side
// branch that adds c.txt: from is the base, head the merge, and the change from..head touches b.txt, ü.txt, r.txt, c.txt.
func readRig(t *testing.T) (tree, from, head string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	_, tree = testkit.Repo(t)
	from = testkit.Git(t, tree, "rev-parse", "HEAD")
	testkit.Git(t, tree, "checkout", "-q", "-b", "side")
	testkit.Write(t, filepath.Join(tree, "c.txt"), "c\n")
	testkit.Git(t, tree, "add", "c.txt")
	testkit.Git(t, tree, "commit", "-q", "-m", "side")
	testkit.Git(t, tree, "checkout", "-q", "wt")
	testkit.Write(t, filepath.Join(tree, "b.txt"), "b\n")
	testkit.Write(t, filepath.Join(tree, "ü.txt"), "u\n")
	testkit.Git(t, tree, "add", "b.txt", "ü.txt")
	testkit.Git(t, tree, "mv", "a.txt", "r.txt")
	testkit.Git(t, tree, "commit", "-q", "-m", "b")
	testkit.Git(t, tree, "merge", "-q", "--no-edit", "side")
	return tree, from, testkit.Git(t, tree, "rev-parse", "HEAD")
}

// readCall is one successful call of a fake transcript: a Bash command or a Read path, its output and the file claude
// saved a large output to.
type readCall struct{ name, arg, out, saved string }

func writeReadTranscript(t *testing.T, tree, id string, calls ...readCall) {
	t.Helper()
	var b strings.Builder
	for i, c := range calls {
		tid := fmt.Sprintf("t%d", i)
		input := map[string]any{"command": c.arg}
		if c.name == "Read" {
			input = map[string]any{"file_path": c.arg}
		}
		result := map[string]any{}
		if c.saved != "" {
			result["persistedOutputPath"] = c.saved
		}
		b.WriteString(testkit.JsonLine(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "id": tid, "name": c.name, "input": input}}}}))
		b.WriteString(testkit.JsonLine(t, map[string]any{"type": "user", "toolUseResult": result, "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": tid, "is_error": false, "content": c.out}}}}))
	}
	p, err := transcriptPath(tree, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, p, b.String())
}

// numberedRead formats s as a Read tool output ("<n>\t" before each line).
func numberedRead(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range lines {
		lines[i] = fmt.Sprintf("%6d\t%s", i+1, lines[i])
	}
	return strings.Join(lines, "\n")
}

// Feedback 2026-12-10 (fb-21e8af7305): a reviewer that printed the merge's patch with git diff <merge>^2 <merge>, or a
// touched file's patch against another base, read the change; a diff to the head whose patch names no touched file did not.
func TestReadTheChangeWiderDiffToHead(t *testing.T) {
	tree, from, head := readRig(t)
	mergeSide := testkit.Git(t, tree, "diff", head+"^2", head)         // b.txt and ü.txt, as the merge brought them
	bOnly := testkit.Git(t, tree, "diff", from, "HEAD", "--", "b.txt") // b.txt only
	uOnly := testkit.Git(t, tree, "-c", "core.quotePath=true", "diff", from, "HEAD", "--", "ü.txt")
	renamed := testkit.Git(t, tree, "diff", "-M", from, "HEAD", "--", "a.txt", "r.txt")
	if !strings.HasPrefix(renamed, "diff --git a/a.txt b/r.txt\n") {
		t.Fatalf("not a rename patch: %s", renamed)
	}
	untouched := "diff --git a/z.txt b/z.txt\n--- a/z.txt\n+++ b/z.txt\n@@ -1 +1 @@\n-a\n+x\n"
	quoted := "diff --git a/x b/x\n+    diff --git a/b.txt b/b.txt\n" // a touched header inside a hunk is no header
	saved := "/c/tool-results/w.txt"
	for name, tc := range map[string]struct {
		calls []readCall
		read  bool
	}{
		"merge side, sha^2 sha":               {[]readCall{{"Bash", "git diff " + head + "^2 " + head, mergeSide, ""}}, true},
		"merge side, HEAD^2..HEAD":            {[]readCall{{"Bash", "git -C " + tree + " diff HEAD^2..HEAD", mergeSide, ""}}, true},
		"other base, one touched file":        {[]readCall{{"Bash", "git diff origin/main HEAD -- b.txt", bOnly, ""}}, true},
		"other base, three dots":              {[]readCall{{"Bash", "git diff -U5 origin/main..." + head[:7], bOnly, ""}}, true},
		"other base, a quoted non-ASCII path": {[]readCall{{"Bash", "git diff HEAD~1 HEAD", uOnly, ""}}, true},
		"other base, paths without --":        {[]readCall{{"Bash", "git diff origin/main HEAD b.txt", bOnly, ""}}, true},
		"other base, range and a path":        {[]readCall{{"Bash", "git diff origin/main..HEAD b.txt", bOnly, ""}}, true},
		"a renamed touched file":              {[]readCall{{"Bash", "git diff HEAD~1 HEAD -- a.txt r.txt", renamed, ""}}, true},
		"no-index of a file named HEAD":       {[]readCall{{"Bash", "git diff --no-index b.txt HEAD", bOnly, ""}}, false},
		"only an untouched file":              {[]readCall{{"Bash", "git diff " + head + "^2 " + head, untouched, ""}}, false},
		"touched header inside a hunk":        {[]readCall{{"Bash", "git diff HEAD~1 HEAD", quoted, ""}}, false},
		"right side is not the head":          {[]readCall{{"Bash", "git diff origin/main " + from, bOnly, ""}}, false},
		"wide diff cut by a pipe":             {[]readCall{{"Bash", "git diff HEAD^2 HEAD | head", mergeSide, ""}}, false},
		"wide diff of another tree":           {[]readCall{{"Bash", "git -C /elsewhere diff HEAD^2 HEAD", mergeSide, ""}}, false},
		"saved wide diff, file read": {[]readCall{{"Bash", "git diff HEAD^2 HEAD", "<persisted-output>\nPreview (first 2KB):\n", saved},
			{"Read", saved, numberedRead(mergeSide), ""}}, true},
		"saved wide diff, file shows no touched file": {[]readCall{{"Bash", "git diff HEAD^2 HEAD", "<persisted-output>\nPreview (first 2KB):\n" + bOnly, saved},
			{"Read", saved, numberedRead(untouched), ""}}, false},
		"saved wide diff, never read":            {[]readCall{{"Bash", "git diff HEAD^2 HEAD", "<persisted-output>\nPreview (first 2KB):\n" + bOnly, saved}}, false},
		"exact range, any patch counts as today": {[]readCall{{"Bash", "git diff " + from[:7] + ".." + head, untouched, ""}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			id := "s-" + strings.NewReplacer(" ", "-", ",", "", "^", "", ".", "", "-", "").Replace(name)
			writeReadTranscript(t, tree, id, tc.calls...)
			err := readTheChange(tree, id, from, head, nil)
			if tc.read && err != nil {
				t.Errorf("not read: %v", err)
			}
			want := "the run did not read the change: no successful git diff, show or log of " + from[:7] + ".." + head[:7]
			if !tc.read && (err == nil || !strings.HasPrefix(err.Error(), want)) {
				t.Errorf("got %v, want %q...", err, want)
			}
		})
	}
}

// Issue #47: a transcript whose only read is git log --graph -p of the range, or a patch with ANSI colour codes,
// counts as reading the change; commit messages, stats and unrelated text still fail.
func TestReadTheChangeGraphAndColour(t *testing.T) {
	tree, from, head := readRig(t)
	one := testkit.Git(t, tree, "rev-parse", head+"^1") // single-commit range from..one
	graphMerge := testkit.Git(t, tree, "log", "--graph", "-p", from+".."+head)
	graphMergeM := testkit.Git(t, tree, "log", "--graph", "-p", "-m", from+".."+head)
	graphSingle := testkit.Git(t, tree, "log", "--graph", "-p", from+".."+one)
	if !strings.Contains(graphSingle, "\n  diff --git ") || strings.Contains(graphSingle, "\n|") {
		t.Fatalf("unexpected single-commit graph output: %q", graphSingle)
	}
	graphColour := testkit.Git(t, tree, "log", "--graph", "--color=always", "-p", from+".."+head)
	diffColour := testkit.Git(t, tree, "diff", "--color=always", from+".."+head)
	showColour := testkit.Git(t, tree, "show", "--color=always", one)
	wideColour := testkit.Git(t, tree, "diff", "--color=always", head+"^2", head)
	wideQuotedColour := testkit.Git(t, tree, "-c", "core.quotePath=true", "diff", "--color=always", from, "HEAD", "--", "ü.txt")
	wideRenamedColour := testkit.Git(t, tree, "diff", "--color=always", "-M", from, "HEAD", "--", "a.txt", "r.txt")
	statColour := testkit.Git(t, tree, "diff", "--stat", "--color=always", from+".."+head)
	saved := "/c/tool-results/gc.txt"

	for name, tc := range map[string]struct {
		target string // defaults to head
		calls  []readCall
		read   bool
	}{
		"log --graph -p merge range": {
			calls: []readCall{{"Bash", "git log --graph -p " + from[:7] + ".." + head, graphMerge, ""}},
			read:  true,
		},
		"log --graph -p -m multi-column": {
			calls: []readCall{{"Bash", "git log --graph -p -m " + from[:7] + ".." + head, graphMergeM, ""}},
			read:  true,
		},
		"log --graph -p single commit": {
			target: one,
			calls:  []readCall{{"Bash", "git log --graph -p " + from[:7] + ".." + one, graphSingle, ""}},
			read:   true,
		},
		"log --graph --color=always -p": {
			calls: []readCall{{"Bash", "git log --graph --color=always -p " + from[:7] + ".." + head, graphColour, ""}},
			read:  true,
		},
		"diff --color=always exact": {
			calls: []readCall{{"Bash", "git diff --color=always " + from[:7] + ".." + head, diffColour, ""}},
			read:  true,
		},
		"show --color=always exact": {
			target: one,
			calls:  []readCall{{"Bash", "git show --color=always " + one[:7], showColour, ""}},
			read:   true,
		},
		"diff --color=always wide": {
			calls: []readCall{{"Bash", "git diff --color=always " + head + "^2 " + head, wideColour, ""}},
			read:  true,
		},
		"diff --color=always wide quoted non-ASCII": {
			calls: []readCall{{"Bash", "git diff --color=always HEAD~1 HEAD", wideQuotedColour, ""}},
			read:  true,
		},
		"diff --color=always wide renamed": {
			calls: []readCall{{"Bash", "git diff --color=always HEAD~1 HEAD -- a.txt r.txt", wideRenamedColour, ""}},
			read:  true,
		},
		"saved log --graph --color=always -p read": {
			calls: []readCall{
				{"Bash", "git log --graph --color=always -p " + from[:7] + ".." + head, "<persisted-output>\nPreview (first 2KB):\n", saved},
				{"Read", saved, numberedRead(graphColour), ""},
			},
			read: true,
		},
		"saved wide diff --color=always read": {
			calls: []readCall{
				{"Bash", "git diff --color=always HEAD^2 HEAD", "<persisted-output>\nPreview (first 2KB):\n", saved},
				{"Read", saved, numberedRead(wideColour), ""},
			},
			read: true,
		},
		"multi-column graph with truecolour and CSI K": {
			calls: []readCall{{"Bash", "git log --graph -p " + from[:7] + ".." + head,
				"\x1b[35m|\x1b[m \x1b[36m|\x1b[m \x1b[38;2;255;0;0mdiff --git a/b.txt b/b.txt\x1b[m\x1b[K\n", ""}},
			read: true,
		},
		"isolated single pipe column header": {
			calls: []readCall{{"Bash", "git -C " + tree + " log --graph -p " + from[:7] + ".." + head,
				"| diff --git a/b.txt b/b.txt\n", ""}},
			read: true,
		},
		"isolated three pipe columns header": {
			calls: []readCall{{"Bash", "git log --graph -p " + from[:7] + ".." + head,
				"| | | diff --git a/b.txt b/b.txt\n", ""}},
			read: true,
		},
		"isolated pipe column with boundary padding": {
			calls: []readCall{{"Bash", "git log --graph -p " + from[:7] + ".." + head,
				"| |   diff --git a/b.txt b/b.txt\n", ""}},
			read: true,
		},
		"OSC 8 BEL-terminated hyperlink exact": {
			calls: []readCall{{"Bash", "git diff " + from[:7] + ".." + head,
				"\x1b]8;;file:///a/b.txt\x07\x1b[1mdiff --git a/b.txt b/b.txt\x1b[m\x1b]8;;\x07\n", ""}},
			read: true,
		},
		"OSC 8 ST-terminated hyperlink wide": {
			calls: []readCall{{"Bash", "git diff " + head + "^2 " + head,
				"\x1b[1mdiff --git \x1b]8;;file:///a/b.txt\x1b\\a/b.txt\x1b]8;;\x1b\\ \x1b]8;;file:///b/b.txt\x1b\\b/b.txt\x1b]8;;\x1b\\\x1b[m\n", ""}},
			read: true,
		},
		"non-graph diff context line with two leading spaces": {
			calls: []readCall{{"Bash", "git diff " + from[:7] + ".." + head,
				"@@ -1 +1 @@\n  diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"saved non-graph diff read mid-hunk with two leading spaces": {
			calls: []readCall{
				{"Bash", "git diff " + from[:7] + ".." + head, "<persisted-output>\nPreview (first 2KB):\n", saved},
				{"Read", saved, numberedRead("@@ -10,3 +10,3 @@\n  diff --git a/b.txt b/b.txt\n"), ""},
			},
			read: false,
		},
		"non-graph log with --graph after -- path separator": {
			calls: []readCall{{"Bash", "git log " + from[:7] + ".." + head + " -- --graph",
				"| diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"unrelated OSC-wrapped text": {
			calls: []readCall{{"Bash", "git diff " + from[:7] + ".." + head,
				"\x1b]8;;https://example.test\x07hello\x1b]8;;\x07\n", ""}},
			read: false,
		},
		"unrelated coloured text": {
			calls: []readCall{{"Bash", "git diff " + from[:7] + ".." + head, "\x1b[32mhello world\x1b[m\n", ""}},
			read:  false,
		},
		"diff --stat --color=always": {
			calls: []readCall{{"Bash", "git diff --stat --color=always " + from[:7] + ".." + head, statColour, ""}},
			read:  false,
		},
		"log --graph commit message without -p": {
			calls: []readCall{{"Bash", "git log --graph " + from[:7] + ".." + head,
				"* commit 1234567\n|     diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"log --graph boundary commit message col 1": {
			calls: []readCall{{"Bash", "git log --graph " + from[:7] + ".." + head,
				"| * commit 1234567\n|       diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"log --graph boundary commit message col 0": {
			calls: []readCall{{"Bash", "git log --graph " + from[:7] + ".." + head,
				"* commit 1234567\n      diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"log --graph coloured commit message": {
			calls: []readCall{{"Bash", "git log --graph --color=always " + from[:7] + ".." + head,
				"\x1b[35m|\x1b[m     \x1b[1mdiff --git a/b.txt b/b.txt\x1b[m\n", ""}},
			read: false,
		},
		"plain log coloured commit message": {
			calls: []readCall{{"Bash", "git log --color=always " + from[:7] + ".." + head,
				"    \x1b[1mdiff --git a/b.txt b/b.txt\x1b[m\n", ""}},
			read: false,
		},
		"graph-prefixed hunk context line": {
			calls: []readCall{{"Bash", "git log --graph " + from[:7] + ".." + head,
				"|  diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"graph-prefixed added line": {
			calls: []readCall{{"Bash", "git log --graph " + from[:7] + ".." + head,
				"| +diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"wide diff --color=always untouched file": {
			calls: []readCall{{"Bash", "git diff --color=always " + head + "^2 " + head,
				"\x1b[1mdiff --git a/z.txt b/z.txt\x1b[m\n--- a/z.txt\n+++ b/z.txt\n", ""}},
			read: false,
		},
		"wide diff context line with two leading spaces": {
			calls: []readCall{{"Bash", "git diff HEAD~1 HEAD",
				"diff --git a/z.txt b/z.txt\n  diff --git a/b.txt b/b.txt\n", ""}},
			read: false,
		},
		"saved log --graph commit message only": {
			calls: []readCall{
				{"Bash", "git log --graph " + from[:7] + ".." + head, "<persisted-output>\nPreview (first 2KB):\n", saved},
				{"Read", saved, numberedRead("* commit 1234567\n|     diff --git a/b.txt b/b.txt\n"), ""},
			},
			read: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			target := tc.target
			if target == "" {
				target = head
			}
			id := "gc-" + strings.NewReplacer(" ", "-", "=", "", ",", "", "^", "", ".", "", "-", "").Replace(name)
			writeReadTranscript(t, tree, id, tc.calls...)
			err := readTheChange(tree, id, from, target, nil)
			if tc.read && err != nil {
				t.Errorf("not read: %v", err)
			}
			want := "the run did not read the change: no successful git diff, show or log of " + from[:7] + ".." + target[:7]
			if !tc.read && (err == nil || !strings.HasPrefix(err.Error(), want)) {
				t.Errorf("got %v, want %q...", err, want)
			}
		})
	}
}

// A named merge is read by its git show --remerge-diff without a path, beside the change itself; neither stands for the
// other, also when the merge is the head.
func TestReadTheChangeNeedsEachNamedMerge(t *testing.T) {
	tree, from, head := readRig(t)
	patch := "diff --git a/z.txt b/z.txt\n--- a/z.txt\n+++ b/z.txt\n@@ -1 +1 @@\n-a\n+x\n"
	usual := readCall{"Bash", "git diff " + from + ".." + head, patch, ""}
	show := "git show --remerge-diff " + head
	const noMerge, noChange = "the run did not read what a merge dropped", "the run did not read the change"
	saved := "/c/tool-results/m.txt"
	for name, tc := range map[string]struct {
		calls []readCall
		want  string
	}{
		"both":                    {[]readCall{usual, {"Bash", show, patch, ""}}, ""},
		"both, the merge first":   {[]readCall{{"Bash", "git -C " + tree + " show --format= --remerge-diff " + head[:8], patch, ""}, usual}, ""},
		"both, HEAD":              {[]readCall{usual, {"Bash", "git show --remerge-diff HEAD --", patch, ""}}, ""},
		"both, saved":             {[]readCall{usual, {"Bash", show, "Preview", saved}, {"Read", saved, numberedRead(patch), ""}}, ""},
		"saved, never read":       {[]readCall{usual, {"Bash", show, patch, saved}}, noMerge},
		"only the change":         {[]readCall{usual}, noMerge},
		"only the merge":          {[]readCall{{"Bash", show, patch, ""}}, noChange},
		"the merge behind a path": {[]readCall{usual, {"Bash", show + " -- z.txt", patch, ""}}, noMerge},
		"a path without --":       {[]readCall{usual, {"Bash", show + " z.txt", patch, ""}}, noMerge},
		"no patch":                {[]readCall{usual, {"Bash", show + " --stat", " z.txt | 1 +\n", ""}}, noMerge},
		"another merge":           {[]readCall{usual, {"Bash", "git show --remerge-diff " + from, patch, ""}}, noMerge},
		"without --remerge-diff":  {[]readCall{usual, {"Bash", "git show " + head, patch, ""}}, noMerge},
		"cut by a pipe":           {[]readCall{usual, {"Bash", show + " | head", patch, ""}}, noMerge},
	} {
		t.Run(name, func(t *testing.T) {
			id := "m-" + strings.NewReplacer(" ", "-", ",", "", "-", "").Replace(name)
			writeReadTranscript(t, tree, id, tc.calls...)
			err := readTheChange(tree, id, from, head, []string{head})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.want)) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}
