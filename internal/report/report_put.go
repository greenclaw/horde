package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/greenclaw/horde/internal/repo"
)

const maxReportBytes = 1 << 20

// runReportPut is `horde report put <task> [file]`: the whole report from stdin (or the file) goes to
// <task>/report.json atomically. It does not run the schema check; `report check` does.
func runReportPut(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(stderr, reportUsage)
		return 64
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return 1
	}
	dir, err := ResolveTask(args[0])
	if err != nil {
		return fail("%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "brief.md")); err != nil {
		return fail("%s has no brief.md; not a task directory", dir)
	}
	src := stdin
	if len(args) == 2 {
		f, err := os.Open(args[1])
		if err != nil {
			return fail("%v", err)
		}
		defer f.Close()
		src = f
	}
	data, err := io.ReadAll(io.LimitReader(src, maxReportBytes+1))
	if err != nil {
		return fail("reading the report: %v", err)
	}
	var v any
	switch {
	case len(data) > maxReportBytes:
		return fail("the report is larger than 1 MB; refused")
	case len(bytes.TrimSpace(data)) == 0:
		return fail("the report is empty; nothing written")
	case json.Unmarshal(data, &v) != nil:
		return fail("the report is not a JSON object; nothing written")
	}
	if _, ok := v.(map[string]any); !ok {
		return fail("the report is not a JSON object (got %s); nothing written", typeName(v))
	}
	path := filepath.Join(dir, "report.json")
	if err := repo.WriteAtomic(path, data); err != nil {
		return fail("%v", err)
	}
	fmt.Fprintln(stdout, "written: "+path)
	return 0
}
