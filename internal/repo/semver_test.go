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

func TestSemverPrefix(t *testing.T) {
	if v, ok := ParseSemverPrefix("backend-v1.2.3", "backend-v"); !ok || v != (Semver{1, 2, 3}) {
		t.Fatalf("got %+v, %v", v, ok)
	}
	if v, ok := ParseSemverPrefix("app.v1.0.0", "app.v"); !ok || v != (Semver{1, 0, 0}) {
		t.Fatalf("dot prefix: %+v, %v", v, ok)
	}
	if v, ok := ParseSemverPrefix("rel/v2.3.4", "rel/v"); !ok || v != (Semver{2, 3, 4}) {
		t.Fatalf("slash prefix: %+v, %v", v, ok)
	}
	if v, ok := ParseSemverPrefix("release.1.2.3", "release."); !ok || v != (Semver{1, 2, 3}) {
		t.Fatalf("letter-dot prefix: %+v, %v", v, ok)
	}
	for _, tc := range []struct{ tag, prefix string }{
		{"backend-v1.2.3-beta.4", "backend-v"},
		{"backend-v1.2.3+meta", "backend-v"},
		{"frontend-v9.9.9", "backend-v"},
		{"v1.2.3", "backend-v"},
		{"appXv1.0.0", "app.v"},
		{"v1.2.3", ""},
		{"1.2.3", ""},
		{"backend-v1.2", "backend-v"},
		{"backend-v 1.2.3", "backend-v"},
		{"v11.2.3", "v1"},
		{"v1.2.3.4", "v1."},
		{"app.1.2.3.4", "app."},
		{"app.1.2.3.4", "app.1."},
	} {
		if v, ok := ParseSemverPrefix(tc.tag, tc.prefix); ok {
			t.Errorf("ParseSemverPrefix(%q, %q) = %+v, want false", tc.tag, tc.prefix, v)
		}
	}
	lines := "frontend-v9.9.9\nv9.9.9\nbackend-v0.1.37\nbackend-v0.1.100\nbackend-v0.1.101-beta.1\n"
	if got := HighestSemverPrefix(lines, "backend-v"); got != "backend-v0.1.100" {
		t.Fatalf("HighestSemverPrefix = %q, want backend-v0.1.100", got)
	}
	if got := HighestSemverPrefix("frontend-v1.0.0\nv1.0.0\n", "backend-v"); got != "" {
		t.Fatalf("no matching prefix: got %q", got)
	}
}
