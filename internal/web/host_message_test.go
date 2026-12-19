package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// Brine's own errors read as sentences after "Not done"; anything else, such as
// a message that starts with a file name, is shown as written.
func TestHostMessageShowsBrinesErrorsAsSentences(t *testing.T) {
	h := &Handler{}
	if n := h.hostMessage(hostdeploy.ErrConfirmStack); n.Title != "Not done" || n.Text == "" || strings.ToUpper(n.Text[:1]) != n.Text[:1] || !strings.HasSuffix(n.Text, ". Nothing was sent.") {
		t.Fatalf("%+v", n)
	}
	if n := h.hostMessage(fmt.Errorf("call: %w", errors.New("shared.pkl cannot be read"))); !strings.Contains(n.Text, "shared.pkl cannot be read") {
		t.Fatalf("%+v", n)
	}
	for in, want := range map[string]string{"": "", "already": "Already", "Ünicode": "Ünicode", "élan": "Élan"} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}
