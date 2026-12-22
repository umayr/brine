package git

import (
	"strings"
	"testing"
)

// Output split across writes is redacted all the same.
func TestRedactingWriter(t *testing.T) {
	var out strings.Builder
	w := &redactingWriter{w: &out}
	for _, part := range []string{"To https://user:synthe", "tic-secret@example.invalid/r.git\nfatal: https://synthetic-", "token@example.invalid"} {
		_, _ = w.Write([]byte(part))
	}
	w.flush()
	if want := "To https://example.invalid/r.git\nfatal: https://example.invalid"; out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}
