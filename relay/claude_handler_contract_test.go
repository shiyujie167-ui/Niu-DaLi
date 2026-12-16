package relay

import "testing"

func TestClaudeBetaHeaderContains(t *testing.T) {
	const beta = "context-management-2025-06-27"
	if !claudeBetaHeaderContains("interleaved-thinking-2025-05-14, "+beta, beta) {
		t.Fatal("expected beta token in comma-separated header")
	}
	for _, header := range []string{"", "context-management-2025-06-2", "CONTEXT-MANAGEMENT-2025-06-27", "other-beta"} {
		if claudeBetaHeaderContains(header, beta) {
			t.Fatalf("unexpected match for %q", header)
		}
	}
}
