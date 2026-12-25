package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// FakeMailMark returns a POSIX shell snippet for a fake agent-deck `session send` arm.
// It reads the message text from stdin into variable _hm_in (so the caller can also write it to a log file),
// extracts any mailbox letter id `hm-<12 hex>`, and when markCond (a shell test, e.g. `true` or
// `[ "$(cat "$FAKE/state")" = landed ]`) succeeds, stamps "taken" on the letter file with the current UTC RFC3339 time.
// Callers write stdin onward with `printf '%s' "$_hm_in"`.
func FakeMailMark(markCond string) string {
	return `_hm_in=$(cat; printf x); _hm_in=${_hm_in%x}; ` +
		`_hm_id=$(printf '%s\n' "$_hm_in" | sed -n 's/.*horde mail \(hm-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]\) .*/\1/p' | head -n1); ` +
		`if [ -n "$_hm_id" ] && [ -n "$HORDE_HOME" ] && ` + markCond + `; then ` +
		`for _mf in "$HORDE_HOME"/mail/*/"$_hm_id.json"; do ` +
		`[ -f "$_mf" ] && ! grep -q '"taken"' "$_mf" && { _ts=$(date -u +%Y-%m-%dT%H:%M:%SZ); sed "1s/^{/{\"taken\":\"$_ts\",/" "$_mf" > "$_mf.tmp" && mv "$_mf.tmp" "$_mf"; }; ` +
		`done; fi; `
}

// ReadMailTexts returns the concatenated letter texts stored for sessionID under dataDir/mail/<sessionID>/,
// ordered by created timestamp then letter id.
func ReadMailTexts(t *testing.T, dataDir, sessionID string) string {
	t.Helper()
	type letter struct {
		ID      string `json:"id"`
		Created string `json:"created"`
		Text    string `json:"text"`
		Rung    []any  `json:"rung"`
	}
	dir := filepath.Join(dataDir, "mail", sessionID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var ls []letter
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var l letter
		if json.Unmarshal(data, &l) == nil && len(l.Rung) > 0 {
			ls = append(ls, l)
		}
	}
	sort.SliceStable(ls, func(i, j int) bool {
		if ls[i].Created != ls[j].Created {
			return ls[i].Created < ls[j].Created
		}
		return ls[i].ID < ls[j].ID
	})
	var b strings.Builder
	for _, l := range ls {
		b.WriteString(l.Text)
	}
	return b.String()
}

// ReadMailCount returns the number of letter files stored for sessionID under dataDir/mail/<sessionID>/.
func ReadMailCount(t *testing.T, dataDir, sessionID string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, "mail", sessionID))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}
