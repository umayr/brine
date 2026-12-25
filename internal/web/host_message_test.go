package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// Brine's own errors read as sentences after "Not done"; anything else, such as
// a message that starts with a file name, is shown as written.
func TestHostMessageShowsBrinesErrorsAsSentences(t *testing.T) {
	h := newHandler(t, Deps{})
	// It also refuses a restore, so it names no one action.
	if n := h.hostMessage(hostdeploy.ErrConfirmStack); strings.Contains(strings.ToLower(n.Text), "teardown") {
		t.Errorf("confirmation message names an action: %q", n.Text)
	}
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

// Pkl's refusal of a file outside the stack's folder names the folder and the
// import, never the path the host copied the folder to.
func TestStackMessageRewritesTheOutsideFolderRefusal(t *testing.T) {
	h := newHandler(t, Deps{})
	raw := "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`).\n\n1 | import \"../shared.pkl\"\n"
	err := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: raw, Diagnostics: []*agentapi.Diagnostic{
		{File: "compose.pkl", Line: 1, Message: "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`)."},
		{File: "compose.pkl", Line: 3, Message: "referenced from here"},
	}}}
	n := h.deploys.stackMessage(&store.Stack{Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, err)
	want := `Reason: evaluation_failed. The recipe reads a file outside its stack's folder, /data/stacks/web, in: import "../shared.pkl". Only that folder is evaluated, so move the file into it and import it from there.`
	if n.Text != want {
		t.Fatalf("text %q", n.Text)
	}
	if n.Detail != "" || len(n.Diagnostics) != 1 || strings.Contains(strings.Join(n.Diagnostics, " "), "9f00") {
		t.Fatalf("%+v", n)
	}
	// Any other refusal is shown as the host gave it.
	other := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: "Type mismatch"}}
	if n := h.deploys.stackMessage(&store.Stack{Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, other); n.Detail != "Type mismatch" {
		t.Fatalf("%+v", n)
	}
}

// A rootless or remapped engine's refusal of secret files says what it means,
// with the reason as reported beside it.
func TestHostMessageExplainsSecretFilesUnsupported(t *testing.T) {
	h := newHandler(t, Deps{})
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "secret_files_unsupported"}})
	want := "Secret files need a rootful engine without user-namespace remapping; this engine is rootless or remapped. Nothing was sent. Reason reported: secret_files_unsupported"
	if n.Title != "The host refused the request" || n.Text != want {
		t.Fatalf("%q: %q", n.Title, n.Text)
	}
	if n = h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "engine_changed"}}); n.Text != "Reason: engine_changed" {
		t.Fatalf("other reasons: %q", n.Text)
	}
}

// A conflict over files Dill would ship says nothing was changed and what to do,
// and shows the host's own list of paths.
func TestHostMessageForABindConflict(t *testing.T) {
	h := newHandler(t, Deps{})
	detail := "these paths in the stack's folder block the deploy, and nothing was changed: app/app.conf (differs). Move or delete them to let the deploy put its files there"
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "bind_conflict", Detail: detail}})
	if n.Title != "Files on the host would be overwritten" || !strings.Contains(n.Text, "Nothing was changed") || !strings.Contains(n.Text, "bind_conflict") || n.Detail != detail {
		t.Errorf("%+v", n)
	}
}

func TestHostMessageForABindThatWouldLeaveDataBehind(t *testing.T) {
	h := newHandler(t, Deps{})
	detail := "the bind mount of service web at /data would move from /srv/old/data to /srv/new/data, which is missing or empty: move the data first"
	// The code Dill v0.29.0 reports, and what an older agent reports for it.
	for _, reason := range []string{"data_left_behind", "invalid_config"} {
		n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: reason, Detail: detail}})
		if n.Title != "Data would be left behind" || !strings.Contains(n.Text, reason) || n.Detail != detail {
			t.Errorf("%s: %+v", reason, n)
		}
	}
	// The code decides: its detail need not carry the old wording.
	if n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "data_left_behind", Detail: "reworded"}}); n.Title != "Data would be left behind" {
		t.Errorf("by code: %+v", n)
	}
	other := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_config", Detail: "a port is invalid"}})
	if other.Title != "The host refused the request" {
		t.Errorf("another invalid_config kept its heading: %+v", other)
	}
}

func TestHostMessageForSecretConfigurationThatIsUnavailable(t *testing.T) {
	h := newHandler(t, Deps{})
	const detail = "Secret configuration or source unavailable."
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "secret_unavailable", Detail: detail}})
	if n.Title != "The host refused the request" || !strings.Contains(n.Text, "secret") || !strings.Contains(n.Text, "Reason reported: secret_unavailable") || n.Detail != detail {
		t.Errorf("%+v", n)
	}
	// What a request got wrong is only in the host's words, which are not folded.
	n = h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_request", Detail: "the recipe names another stack"}})
	if !strings.Contains(n.Text, "invalid_request. The recipe names another stack") || n.Detail != "" {
		t.Errorf("invalid_request: %+v", n)
	}
	// A code this build does not know is a refusal with its reason and detail.
	n = h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "a_code_from_the_future", Detail: "why"}})
	if n.Title != "The host refused the request" || !strings.Contains(n.Text, "a_code_from_the_future") || n.Detail != "why" {
		t.Errorf("unknown: %+v", n)
	}
}
