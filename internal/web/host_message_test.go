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

// A broker_managed refusal names each labelled container and its labels.
func TestHostMessageNamesTheLabelledContainers(t *testing.T) {
	h := &Handler{}
	err := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: hostdeploy.ReasonBrokerManaged}, Labelled: []string{"web-app (dill.secret-enabled)"}}
	n := h.hostMessage(err)
	if !strings.Contains(n.Text, "Reason: broker_managed") || !strings.Contains(n.Text, "secret-enabled labels: web-app (dill.secret-enabled)") {
		t.Fatalf("%+v", n)
	}
}

// Pkl's refusal of a file outside the stack's folder names the folder and the
// import, never the path the host copied the folder to.
func TestStackMessageRewritesTheOutsideFolderRefusal(t *testing.T) {
	h := &Handler{}
	raw := "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`).\n\n1 | import \"../shared.pkl\"\n"
	err := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: raw, Diagnostics: []*agentapi.Diagnostic{
		{File: "compose.pkl", Line: 1, Message: "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`)."},
		{File: "compose.pkl", Line: 3, Message: "referenced from here"},
	}}}
	n := h.stackMessage(&store.Stack{Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, err)
	want := `Reason: evaluation_failed. The recipe reads a file outside its stack's folder, /data/stacks/web, in: import "../shared.pkl". Only that folder is evaluated, so move the file into it and import it from there.`
	if n.Text != want {
		t.Fatalf("text %q", n.Text)
	}
	if n.Detail != "" || len(n.Diagnostics) != 1 || strings.Contains(strings.Join(n.Diagnostics, " "), "9f00") {
		t.Fatalf("%+v", n)
	}
	// Any other refusal is shown as the host gave it.
	other := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: "Type mismatch"}}
	if n := h.stackMessage(&store.Stack{Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, other); n.Detail != "Type mismatch" {
		t.Fatalf("%+v", n)
	}
}

// A rootless or remapped engine's refusal of secret files says what it means,
// with the reason as reported beside it.
func TestHostMessageExplainsSecretFilesUnsupported(t *testing.T) {
	h := &Handler{}
	n := h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "secret_files_unsupported"}})
	want := "Secret files need a rootful engine without user-namespace remapping; this engine is rootless or remapped. Nothing was sent. Reason reported: secret_files_unsupported"
	if n.Title != "The host refused the request" || n.Text != want {
		t.Fatalf("%q: %q", n.Title, n.Text)
	}
	if n = h.hostMessage(&hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "engine_changed"}}); n.Text != "Reason: engine_changed" {
		t.Fatalf("other reasons: %q", n.Text)
	}
}
