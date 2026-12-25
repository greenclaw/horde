package executor

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestAgyTitleMatches(t *testing.T) {
	for title, want := range map[string]bool{
		"Implement Task PARSER-12":             true,
		"PARSER-12 Fix Round 2":                true,
		"Task PARSER-12: implement. Brief: /x": true,
		"PARSER-123 x":                         false,
		"Implement Task XPARSER-12":            false,
		"PARSER-12_b":                          false,
		"(untitled)":                           false,
		"fix (PARSER-12)":                      true,
		"PARSER-123 then PARSER-12 later":      true,
	} {
		if got := agyTitleMatches(title, "PARSER-12"); got != want {
			t.Errorf("agyTitleMatches(%q) = %v, want %v", title, got, want)
		}
	}
}

func TestAgyWorkspaceConvsFormatChangeIsAnError(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	cli := t.TempDir()
	db := filepath.Join(cli, "conversation_summaries.db")
	sql := "create table conversation_summaries (conversation_id text, title text, workspace_uris text, nesting_depth integer not null default 0); insert into conversation_summaries values ('a','','not json',0);"
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := agyWorkspaceConvs(filepath.Join(cli, "conversations"), "/x"); err == nil || !strings.Contains(err.Error(), "none with readable workspace_uris") {
		t.Errorf("want a format error, got %v", err)
	}
}

func TestNewestAgyConvReportsWhyNoneUsable(t *testing.T) {
	_, err := newestAgyConv(t.TempDir(), []string{"gone-1", "gone-2"})
	if err == nil || !strings.Contains(err.Error(), "no activity time for 2 conversations") {
		t.Errorf("got %v", err)
	}
	if id, err := newestAgyConv(t.TempDir(), nil); id != "" || err != nil {
		t.Errorf("empty list: got %q, %v", id, err)
	}
}

func TestAgyWorkspaceURIForms(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	tree := filepath.Join(t.TempDir(), "my tree é")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	cli := t.TempDir()
	conv := filepath.Join(cli, "conversations")
	testkit.AgySummariesDB(t, cli, [][4]string{
		{"enc", "0", (&url.URL{Scheme: "file", Path: tree}).String(), ""},
		{"localhost", "0", (&url.URL{Scheme: "file", Host: "localhost", Path: tree}).String(), ""},
		{"other-host", "0", (&url.URL{Scheme: "file", Host: "box", Path: tree}).String(), ""},
		{"sub", "2", (&url.URL{Scheme: "file", Path: tree}).String(), ""},
	})
	convs, err := agyWorkspaceConvs(conv, tree)
	var ids []string
	for _, c := range convs {
		ids = append(ids, c.id)
	}
	if err != nil || strings.Join(ids, ",") != "enc,localhost" {
		t.Errorf("got %v, %v; want enc,localhost", ids, err)
	}
}
