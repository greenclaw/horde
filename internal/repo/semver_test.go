package repo

import "testing"

func TestSemverOrder(t *testing.T) {
	if got := HighestSemver("v0.1.37\nv0.1.100\nv0.1.9\nlatest\nv1.0\n"); got != "v0.1.100" {
		t.Fatalf("got %q", got)
	}
	a, _ := ParseSemver("v0.1.100")
	b, _ := ParseSemver("v0.1.37")
	if !a.Greater(b) || b.Greater(a) {
		t.Fatal("v0.1.100 must be above v0.1.37")
	}
	if _, ok := ParseSemver("v1.2"); ok {
		t.Fatal("v1.2 parsed")
	}
	if HighestSemver("") != "" {
		t.Fatal("empty")
	}
}
