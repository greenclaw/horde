package executor

import (
	"bytes"
	"testing"
)

func TestStatusMissingBrief(t *testing.T) {
	dir := t.TempDir()
	var out, errBuf bytes.Buffer
	code := RunStatus([]string{dir}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("got exit %d, want 1 (stderr: %s)", code, errBuf.String())
	}
}
