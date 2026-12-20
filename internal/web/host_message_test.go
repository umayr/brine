package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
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

// A conflict over files Dill would ship says nothing was changed and what to do,
// and shows the host's own list of paths.
func TestHostMessageForABindConflict(t *testing.T) {
	h := &Handler{}
	detail := "these paths in the stack's folder block the deploy, and nothing was changed: app/app.conf (differs). Move or delete them to let the deploy put its files there"
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "bind_conflict", Detail: detail}})
	if n.Title != "Files on the host would be overwritten" || !strings.Contains(n.Text, "Nothing was changed") || !strings.Contains(n.Text, "bind_conflict") || n.Detail != detail {
		t.Errorf("%+v", n)
	}
}

func TestHostMessageForABindThatWouldLeaveDataBehind(t *testing.T) {
	h := &Handler{}
	detail := "the bind mount of service web at /data would move from /srv/old/data to /srv/new/data, which is missing or empty: move the data first"
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_config", Detail: detail}})
	if n.Title != "Data would be left behind" || !strings.Contains(n.Text, "invalid_config") || n.Detail != detail {
		t.Errorf("%+v", n)
	}
	other := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_config", Detail: "a port is invalid"}})
	if other.Title != "The host refused the request" {
		t.Errorf("another invalid_config kept its heading: %+v", other)
	}
}
