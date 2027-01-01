package web

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Brine's own errors read as sentences after "Not done"; anything else, such as
// a message that starts with a file name, is shown as written.
func TestHostMessageShowsBrinesErrorsAsSentences(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	// It also refuses a restore, so it names no one action.
	if n := h.hostMessage(context.Background(), hostdeploy.ErrConfirmStack); strings.Contains(strings.ToLower(n.Text), "teardown") {
		t.Errorf("confirmation message names an action: %q", n.Text)
	}
	if n := h.hostMessage(context.Background(), hostdeploy.ErrConfirmStack); n.Title != "Not done" || n.Text == "" || strings.ToUpper(n.Text[:1]) != n.Text[:1] || !strings.HasSuffix(n.Text, ". Nothing was sent.") {
		t.Fatalf("%+v", n)
	}
	if n := h.hostMessage(context.Background(), fmt.Errorf("call: %w", errors.New("shared.pkl cannot be read"))); !strings.Contains(n.Text, "shared.pkl cannot be read") {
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
	t.Parallel()
	h := newHandler(t, Deps{})
	raw := "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`).\n\n1 | import \"../shared.pkl\"\n"
	err := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: raw, Diagnostics: []*agentapi.Diagnostic{
		{File: "compose.pkl", Line: 1, Message: "Refusing to load module `file:///var/lib/brine-agent/projects/9f00/shared.pkl` because it is not within the root directory (`--root-dir`)."},
		{File: "compose.pkl", Line: 3, Message: "referenced from here"},
	}}}
	n := h.deploys.stackMessage(context.Background(), &store.Stack{ID: "web", Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, err)
	want := `The recipe reads a file outside its stack's folder, /data/stacks/web, in: import "../shared.pkl". Move the file into that folder and import it from there; a stack from Git can also import the .pkl files of its repository.`
	if n.Text != want || n.Code != "evaluation_failed" {
		t.Fatalf("%q: text %q", n.Code, n.Text)
	}
	if n.Detail != "" || len(n.Diagnostics) != 1 || strings.Contains(strings.Join(n.Diagnostics, " "), "9f00") {
		t.Fatalf("%+v", n)
	}
	// Any other refusal is shown as the host gave it.
	other := &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "evaluation_failed", Detail: "Type mismatch"}}
	if n := h.deploys.stackMessage(context.Background(), &store.Stack{ID: "web", Name: "web", PklPath: "/data/stacks/web/compose.pkl"}, other); n.Detail != "Type mismatch" {
		t.Fatalf("%+v", n)
	}
}

// A rootless or remapped engine's refusal of secret files says what it means,
// with the reason as reported beside it.
func TestHostMessageExplainsSecretFilesUnsupported(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	n := h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "secret_files_unsupported"}})
	want := "Secret files need a rootful engine without user-namespace remapping; this engine is rootless or remapped. Nothing was sent"
	if n.Title != "The host refused the request" || n.Text != want || n.Code != "secret_files_unsupported" {
		t.Fatalf("%q: %q", n.Title, n.Text)
	}
	if n = h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "engine_changed"}}); n.Text != "Reason: engine changed" || n.Code != "engine_changed" {
		t.Fatalf("other reasons: %q", n.Text)
	}
}

// A conflict over files Dill would ship says nothing was changed and what to do,
// and shows the host's own list of paths.
func TestHostMessageForABindConflict(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	detail := "these paths in the stack's folder block the deploy, and nothing was changed: app/app.conf (differs). Move or delete them to let the deploy put its files there"
	n := h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "bind_conflict", Detail: detail}})
	if n.Title != "Files on the host would be overwritten" || !strings.Contains(n.Text, "Nothing was changed") || n.Code != "bind_conflict" || n.Detail != detail {
		t.Errorf("%+v", n)
	}
}

func TestHostMessageForABindThatWouldLeaveDataBehind(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	detail := "the bind mount of service web at /data would move from /srv/old/data to /srv/new/data, which is missing or empty: move the data first"
	n := h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "data_left_behind", Detail: detail}})
	if n.Title != "Data would be left behind" || n.Code != "data_left_behind" || n.Detail != detail {
		t.Errorf("%+v", n)
	}
	other := h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_config", Detail: "a port is invalid"}})
	if other.Title != "The host refused the request" {
		t.Errorf("another refusal: %+v", other)
	}
}

func TestHostMessageForSecretConfigurationThatIsUnavailable(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	const detail = "Secret configuration or source unavailable."
	n := h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "secret_unavailable", Detail: detail}})
	if n.Title != "The host refused the request" || !strings.Contains(n.Text, "secret") || n.Code != "secret_unavailable" || n.Detail != detail {
		t.Errorf("%+v", n)
	}
	// What a request got wrong is only in the host's words, which are not folded.
	n = h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "invalid_request", Detail: "the recipe names another stack"}})
	if !strings.Contains(n.Text, "invalid request. The recipe names another stack") || n.Detail != "" {
		t.Errorf("invalid_request: %+v", n)
	}
	// So is what holds a container's name.
	n = h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "ownership_conflict", Detail: `"systemd-web" is run by systemd unit "web.service"`}})
	if !strings.Contains(n.Text, `systemd unit "web.service"`) || n.Detail != "" {
		t.Errorf("ownership_conflict: %+v", n)
	}
	// A code this build does not know is a refusal with its reason and detail.
	n = h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "a_code_from_the_future", Detail: "why"}})
	if n.Title != "The host refused the request" || n.Code != "a_code_from_the_future" || n.Detail != "why" {
		t.Errorf("unknown: %+v", n)
	}
}

// Every error hostdeploy declares, as the pages and the API word it, says what
// is so: a refusal made before anything was sent does not read as a call whose
// outcome nobody knows. A new error has to be added here.
func TestNoRefusalReadsAsAnUnknownOutcome(t *testing.T) {
	declared := map[string]error{
		"ErrActionUnavailable":     hostdeploy.ErrActionUnavailable,
		"ErrAgentSource":           hostdeploy.ErrAgentSource,
		"ErrAgentSourceUnknown":    hostdeploy.ErrAgentSourceUnknown,
		"ErrApprovalOff":           hostdeploy.ErrApprovalOff,
		"ErrAutoCannot":            hostdeploy.ErrAutoCannot,
		"ErrBackupWaits":           hostdeploy.ErrBackupWaits,
		"ErrDeployedChanged":       hostdeploy.ErrDeployedChanged,
		"ErrBindingsChanged":       hostdeploy.ErrBindingsChanged,
		"ErrConfirmStack":          hostdeploy.ErrConfirmStack,
		"ErrDataRequest":           hostdeploy.ErrDataRequest,
		"ErrDeleteDataRequest":     hostdeploy.ErrDeleteDataRequest,
		"ErrEngineChanged":         hostdeploy.ErrEngineChanged,
		"ErrFileSettings":          hostdeploy.ErrFileSettings,
		"ErrLimitSettings":         hostdeploy.ErrLimitSettings,
		"ErrFileTooLarge":          hostdeploy.ErrFileTooLarge,
		"ErrFilesChanged":          hostdeploy.ErrFilesChanged,
		"ErrForeignSnapshot":       hostdeploy.ErrForeignSnapshot,
		"ErrHostBusy":              hostdeploy.ErrHostBusy,
		"ErrImageMissing":          hostdeploy.ErrImageMissing,
		"ErrImageName":             hostdeploy.ErrImageName,
		"ErrImageSelection":        hostdeploy.ErrImageSelection,
		"ErrJobName":               hostdeploy.ErrJobName,
		"ErrMoveUnread":            hostdeploy.ErrMoveUnread,
		"ErrMovedSource":           hostdeploy.ErrMovedSource,
		"ErrNeedsApproval":         hostdeploy.ErrNeedsApproval,
		"ErrNeedsTakeOver":         hostdeploy.ErrNeedsTakeOver,
		"ErrNoImages":              hostdeploy.ErrNoImages,
		"ErrNoPlanner":             hostdeploy.ErrNoPlanner,
		"ErrNoTakeOver":            hostdeploy.ErrNoTakeOver,
		"ErrNotDeployable":         hostdeploy.ErrNotDeployable,
		"ErrNotDeployedByBrine":    hostdeploy.ErrNotDeployedByBrine,
		"ErrNoSnapshotBlock":       hostdeploy.ErrNoSnapshotBlock,
		"ErrNothingRunning":        hostdeploy.ErrNothingRunning,
		"ErrSaveDeployFailed":      hostdeploy.ErrSaveDeployFailed,
		"ErrSaveRecovered":         hostdeploy.ErrSaveRecovered,
		"ErrSaveFilesGone":         hostdeploy.ErrSaveFilesGone,
		"ErrSaveNeverDeployed":     hostdeploy.ErrSaveNeverDeployed,
		"ErrSaveSecrets":           hostdeploy.ErrSaveSecrets,
		"ErrSaveVariables":         hostdeploy.ErrSaveVariables,
		"ErrNotFound":              hostdeploy.ErrNotFound,
		"ErrNotReady":              hostdeploy.ErrNotReady,
		"ErrNotReviewed":           hostdeploy.ErrNotReviewed,
		"ErrNotUnknown":            hostdeploy.ErrNotUnknown,
		"ErrNothingToRecover":      hostdeploy.ErrNothingToRecover,
		"ErrNothingToUpdate":       hostdeploy.ErrNothingToUpdate,
		"ErrOwnPlan":               hostdeploy.ErrOwnPlan,
		"ErrOwnSource":             hostdeploy.ErrOwnSource,
		"ErrOwnerOnly":             hostdeploy.ErrOwnerOnly,
		"ErrPlanExpired":           hostdeploy.ErrPlanExpired,
		"ErrReadOnlyHost":          hostdeploy.ErrReadOnlyHost,
		"ErrRecoverChoice":         hostdeploy.ErrRecoverChoice,
		"ErrRecreateRequest":       hostdeploy.ErrRecreateRequest,
		"ErrRemovalRequest":        hostdeploy.ErrRemovalRequest,
		"ErrRemoveServicesRequest": hostdeploy.ErrRemoveServicesRequest,
		"ErrReplaceByPerson":       hostdeploy.ErrReplaceByPerson,
		"ErrProposedSource":        hostdeploy.ErrProposedSource,
		"ErrReplaceRequest":        hostdeploy.ErrReplaceRequest,
		"ErrRestoreBase":           hostdeploy.ErrRestoreBase,
		"ErrRestoredSource":        hostdeploy.ErrRestoredSource,
		"ErrReviewGone":            hostdeploy.ErrReviewGone,
		"ErrReviewReplaced":        hostdeploy.ErrReviewReplaced,
		"ErrPlanChanged":           hostdeploy.ErrPlanChanged,
		"ErrRollbackAction":        hostdeploy.ErrRollbackAction,
		"ErrRollbackRefused":       hostdeploy.ErrRollbackRefused,
		"ErrServices":              hostdeploy.ErrServices,
		"ErrSnapshotGone":          hostdeploy.ErrSnapshotGone,
		"ErrStackGone":             hostdeploy.ErrStackGone,
		"ErrStackMoving":           hostdeploy.ErrStackMoving,
		"ErrNothingToWaitFor":      hostdeploy.ErrNothingToWaitFor,
		"ErrStackOnHost":           hostdeploy.ErrStackOnHost,
		"ErrTakeOverLabel":         hostdeploy.ErrTakeOverLabel,
		"ErrTokenCannot":           hostdeploy.ErrTokenCannot,
		"ErrUnreadable":            hostdeploy.ErrUnreadable,
		"ErrUnrecordedSnapshot":    hostdeploy.ErrUnrecordedSnapshot,
		"ErrVariables":             hostdeploy.ErrVariables,
	}
	files, err := filepath.Glob("../hostdeploy/*.go")
	testutil.OK(t, err)
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		testutil.OK(t, err)
		for _, decl := range parsed.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.VAR {
				continue
			}
			for _, spec := range group.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					if !strings.HasPrefix(name.Name, "Err") {
						continue
					}
					found++
					if declared[name.Name] == nil {
						t.Errorf("%s of %s is not in this test", name.Name, filepath.Base(file))
					}
				}
			}
		}
	}
	if found != len(declared) {
		t.Errorf("found %d errors, and this test has %d", found, len(declared))
	}
	// The refusals that are types, and those of deploys that the API words.
	declared["TakeOverError"] = &hostdeploy.TakeOverError{Volumes: []string{"web_data"}}
	declared["FallbackError"] = &hostdeploy.FallbackError{Fallback: hostdeploy.FallbackSource}
	declared["GoBackError"] = &hostdeploy.GoBackError{Missing: "its files are gone"}
	declared["TimeoutError"] = &hostdeploy.TimeoutError{Phase: hostdeploy.PhaseStack, Err: context.DeadlineExceeded}
	declared["deploys.ErrEngine"] = deploys.ErrEngine
	declared["deploys.ErrVariables"] = deploys.ErrVariables
	declared["deploys.ErrSource"] = fmt.Errorf("%w: gone", deploys.ErrSource)
	declared["deploys.ErrRegistryLogin"] = deploys.ErrRegistryLogin
	declared["deploys.ErrMayBeWriting"] = deploys.ErrMayBeWriting
	declared["deploys.ErrPauseAutoDeploy"] = deploys.ErrPauseAutoDeploy

	h := &Handler{}
	for name, err := range declared {
		for _, err := range []error{err, fmt.Errorf("plan: %w", err)} {
			n := h.hostMessage(context.Background(), err)
			text := n.Title + ". " + n.Text
			if strings.Contains(text, "The call to the host failed") || strings.Contains(text, "Nothing is known") || strings.Count(strings.ToLower(text), "nothing was sent") > 1 {
				t.Errorf("%s: %s", name, text)
			}
		}
	}
	// A call that failed is still one whose outcome is not known, whatever the
	// host's words, and so is a host that went away.
	for _, err := range []error{errors.New("nothing was sent"), context.DeadlineExceeded, hosts.ErrNotConnected} {
		if n := h.hostMessage(context.Background(), err); !strings.Contains(n.Text, "Nothing is known") {
			t.Errorf("%v: %s", err, n.Text)
		}
	}
}
