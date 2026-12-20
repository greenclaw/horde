package report

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestSplitSegments(t *testing.T) {
	cases := []struct {
		cmd  string
		want string // segments joined by " ## ", a trailing "|" marks a piped one
	}{
		{"go test ./...", "go test ./..."},
		{"  go   test\t./...  ", "go test ./..."},
		{"cd /x && go vet ./... ; go test ./...", "cd /x ## go vet ./... ## go test ./..."},
		{"a\nb", "a ## b"},
		{"FOO=1 BAR=2 go test ./...", "go test ./..."},
		{"go test ./... 2>&1", "go test ./..."},
		{"go test ./... > out.txt", "go test ./..."},
		{"go test ./... 2> err.txt >> out.txt", "go test ./..."},
		{`echo "a && go test ./..."`, `echo "a && go test ./..."`},
		{`echo 'x; y' && true`, `echo 'x; y' ## true`},
		{"go test ./... | tail -3", "go test ./... | tail -3|"},
		{"go test ./... || true", "go test ./... || true|"},
		{`echo "a|b"`, `echo "a|b"`},
		{"true && go test ./... | tail", "true ## go test ./... | tail|"},
		{"cat <<EOF\ngo test ./...\nEOF\nreal", "cat <<EOF ## real"},
		{"cat <<-'X' > f\n  a\n\tX\nb", "cat <<-'X' ## b"},
		{"go test \\\n  ./...", "go test ./..."},
		{"cat <<<x ; y", "cat <<<x ## y"},
		{"cat <<<x\ngo test ./...", "cat <<<x ## go test ./..."},
		{"echo $((1<<2))\ngo test ./...", "echo $((1<<2)) ## go test ./..."},
		{"echo $(( a << b ))\ngo test ./...", "echo $(( a << b )) ## go test ./..."},
		{"cat<<EOF\nx\nEOF\ngo test ./...", "cat<<EOF ## go test ./..."},
		{"cat << \"EOF\"\nx\nEOF\ngo test ./...", "cat << \"EOF\" ## go test ./..."},
	}
	for _, c := range cases {
		var parts []string
		for _, s := range splitSegments(c.cmd) {
			p := s.text
			if s.piped {
				p += "|"
			}
			parts = append(parts, p)
		}
		if got := strings.Join(parts, " ## "); got != c.want {
			t.Errorf("%q: got %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestConcurrentAppendsDoNotInterleave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.jsonl")
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			AppendLedger(path, Entry{TS: time.Now(), OK: true, Cmd: strings.Repeat(fmt.Sprint(i%10), 3900)})
		}()
	}
	wg.Wait()
	if l := testkit.ReadLedger(t, path); len(l) != 40 {
		t.Errorf("%d lines", len(l))
	}
}
