package version

import (
	"strings"
	"testing"
)

func TestStringHasPrefix(t *testing.T) {
	s := String()
	if !strings.HasPrefix(s, "redline ") {
		t.Fatalf("expected prefix 'redline ', got %q", s)
	}
	if !strings.Contains(s, Version) {
		t.Fatalf("expected version %q in %q", Version, s)
	}
}
