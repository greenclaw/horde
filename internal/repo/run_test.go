package repo

import (
	"strings"
	"testing"
	"time"
)

func TestDoneRunForTimeoutSaysTimedOut(t *testing.T) {
	if _, err := DoneRunFor(50*time.Millisecond, nil, ".", "sleep", "5"); err == nil || !strings.Contains(err.Error(), "timed out after 50ms") {
		t.Errorf("%v", err)
	}
}
