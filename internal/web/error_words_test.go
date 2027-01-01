package web

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
	_ "unsafe" // for the errors no other package can name

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

//go:linkname errApprovalUnread github.com/umayr/brine/internal/hostdeploy.errApprovalUnread
var errApprovalUnread error

//go:linkname errNeverDeployed github.com/umayr/brine/internal/deploys.errNeverDeployed
var errNeverDeployed error

//go:linkname errUnresolved github.com/umayr/brine/internal/deploys.errUnresolved
var errUnresolved error

// errorCases are the errors of hostdeploy and deploys, each as it is returned,
// under the name it is declared with, and some that wrap one another.
func errorCases() map[string]error {
	// packed is err as a failure to read the stack's files.
	packed := func(err error) error {
		_, err = hostdeploy.ArchiveDigest(hostdeploy.Source{Archive: func() (io.ReadCloser, error) { return nil, err }})
		return err
	}
	refused := func(reason string) *hostdeploy.Refused {
		return &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: reason, Detail: "the detail"}}
	}
	wrap := func(outer, inner error) error { return fmt.Errorf("%w: %w", outer, inner) }
	unread := errors.New("disk gone")
	return map[string]error{
		"hostdeploy.ErrActionUnavailable":     hostdeploy.ErrActionUnavailable,
		"hostdeploy.ErrAgentSource":           hostdeploy.ErrAgentSource,
		"hostdeploy.ErrAgentSourceUnknown":    hostdeploy.ErrAgentSourceUnknown,
		"hostdeploy.ErrApprovalOff":           hostdeploy.ErrApprovalOff,
		"hostdeploy.ErrAutoCannot":            hostdeploy.ErrAutoCannot,
		"hostdeploy.ErrBackupWaits":           hostdeploy.ErrBackupWaits,
		"hostdeploy.ErrDeployedChanged":       hostdeploy.ErrDeployedChanged,
		"hostdeploy.ErrBindingsChanged":       hostdeploy.ErrBindingsChanged,
		"hostdeploy.ErrConfirmStack":          hostdeploy.ErrConfirmStack,
		"hostdeploy.ErrDataRequest":           hostdeploy.ErrDataRequest,
		"hostdeploy.ErrDeleteDataRequest":     hostdeploy.ErrDeleteDataRequest,
		"hostdeploy.ErrEngineChanged":         hostdeploy.ErrEngineChanged,
		"hostdeploy.ErrFileSettings":          hostdeploy.ErrFileSettings,
		"hostdeploy.ErrLimitSettings":         hostdeploy.ErrLimitSettings,
		"hostdeploy.ErrFileTooLarge":          hostdeploy.ErrFileTooLarge,
		"hostdeploy.ErrFilesChanged":          hostdeploy.ErrFilesChanged,
		"hostdeploy.ErrForeignSnapshot":       hostdeploy.ErrForeignSnapshot,
		"hostdeploy.ErrHostBusy":              hostdeploy.ErrHostBusy,
		"hostdeploy.ErrImageMissing":          hostdeploy.ErrImageMissing,
		"hostdeploy.ErrImageName":             hostdeploy.ErrImageName,
		"hostdeploy.ErrImageSelection":        hostdeploy.ErrImageSelection,
		"hostdeploy.ErrJobName":               hostdeploy.ErrJobName,
		"hostdeploy.ErrMoveUnread":            hostdeploy.ErrMoveUnread,
		"hostdeploy.ErrMovedSource":           hostdeploy.ErrMovedSource,
		"hostdeploy.ErrNeedsApproval":         hostdeploy.ErrNeedsApproval,
		"hostdeploy.ErrNeedsTakeOver":         hostdeploy.ErrNeedsTakeOver,
		"hostdeploy.ErrNoImages":              hostdeploy.ErrNoImages,
		"hostdeploy.ErrNoPlanner":             hostdeploy.ErrNoPlanner,
		"hostdeploy.ErrNoSnapshotBlock":       hostdeploy.ErrNoSnapshotBlock,
		"hostdeploy.ErrNothingRunning":        hostdeploy.ErrNothingRunning,
		"hostdeploy.ErrSaveDeployFailed":      hostdeploy.ErrSaveDeployFailed,
		"hostdeploy.ErrSaveRecovered":         hostdeploy.ErrSaveRecovered,
		"hostdeploy.ErrSaveFilesGone":         hostdeploy.ErrSaveFilesGone,
		"hostdeploy.ErrSaveNeverDeployed":     hostdeploy.ErrSaveNeverDeployed,
		"hostdeploy.ErrSaveSecrets":           hostdeploy.ErrSaveSecrets,
		"hostdeploy.ErrSaveVariables":         hostdeploy.ErrSaveVariables,
		"hostdeploy.ErrNoTakeOver":            hostdeploy.ErrNoTakeOver,
		"hostdeploy.ErrNotDeployable":         hostdeploy.ErrNotDeployable,
		"hostdeploy.ErrNotDeployedByBrine":    hostdeploy.ErrNotDeployedByBrine,
		"hostdeploy.ErrNotFound":              hostdeploy.ErrNotFound,
		"hostdeploy.ErrNotReady":              hostdeploy.ErrNotReady,
		"hostdeploy.ErrNotReviewed":           hostdeploy.ErrNotReviewed,
		"hostdeploy.ErrPlanChanged":           hostdeploy.ErrPlanChanged,
		"hostdeploy.ErrNotUnknown":            hostdeploy.ErrNotUnknown,
		"hostdeploy.ErrNothingToRecover":      hostdeploy.ErrNothingToRecover,
		"hostdeploy.ErrNothingToUpdate":       hostdeploy.ErrNothingToUpdate,
		"hostdeploy.ErrOwnPlan":               hostdeploy.ErrOwnPlan,
		"hostdeploy.ErrOwnSource":             hostdeploy.ErrOwnSource,
		"hostdeploy.ErrOwnerOnly":             hostdeploy.ErrOwnerOnly,
		"hostdeploy.ErrPlanExpired":           hostdeploy.ErrPlanExpired,
		"hostdeploy.ErrReadOnlyHost":          hostdeploy.ErrReadOnlyHost,
		"hostdeploy.ErrRecoverChoice":         hostdeploy.ErrRecoverChoice,
		"hostdeploy.ErrRecreateRequest":       hostdeploy.ErrRecreateRequest,
		"hostdeploy.ErrRemovalRequest":        hostdeploy.ErrRemovalRequest,
		"hostdeploy.ErrRemoveServicesRequest": hostdeploy.ErrRemoveServicesRequest,
		"hostdeploy.ErrReplaceByPerson":       hostdeploy.ErrReplaceByPerson,
		"hostdeploy.ErrProposedSource":        hostdeploy.ErrProposedSource,
		"hostdeploy.ErrReplaceRequest":        hostdeploy.ErrReplaceRequest,
		"hostdeploy.ErrRestoreBase":           hostdeploy.ErrRestoreBase,
		"hostdeploy.ErrRestoredSource":        hostdeploy.ErrRestoredSource,
		"hostdeploy.ErrReviewGone":            hostdeploy.ErrReviewGone,
		"hostdeploy.ErrReviewReplaced":        hostdeploy.ErrReviewReplaced,
		"hostdeploy.ErrRollbackAction":        hostdeploy.ErrRollbackAction,
		"hostdeploy.ErrRollbackRefused":       hostdeploy.ErrRollbackRefused,
		"hostdeploy.ErrServices":              hostdeploy.ErrServices,
		"hostdeploy.ErrSnapshotGone":          hostdeploy.ErrSnapshotGone,
		"hostdeploy.ErrStackGone":             hostdeploy.ErrStackGone,
		"hostdeploy.ErrStackMoving":           hostdeploy.ErrStackMoving,
		"hostdeploy.ErrStackOnHost":           hostdeploy.ErrStackOnHost,
		"hostdeploy.ErrTakeOverLabel":         hostdeploy.ErrTakeOverLabel,
		"hostdeploy.ErrTokenCannot":           hostdeploy.ErrTokenCannot,
		"hostdeploy.ErrUnreadable":            hostdeploy.ErrUnreadable,
		"hostdeploy.ErrUnrecordedSnapshot":    hostdeploy.ErrUnrecordedSnapshot,
		"hostdeploy.ErrVariables":             hostdeploy.ErrVariables,
		"hostdeploy.errApprovalUnread":        errApprovalUnread,
		// Never leaves hostdeploy, which says only its words.
		"hostdeploy.strayRecords":        nil,
		"deploys.ErrPauseAutoDeploy":     deploys.ErrPauseAutoDeploy,
		"deploys.ErrAutoDeployOff":       deploys.ErrAutoDeployOff,
		"deploys.ErrGitPull":             deploys.ErrGitPull,
		"deploys.ErrGitBusy":             deploys.ErrGitBusy,
		"deploys.ErrMaintained":          deploys.ErrMaintained,
		"deploys.ErrGitRevision":         deploys.ErrGitRevision,
		"deploys.ErrMayBeWriting":        deploys.ErrMayBeWriting,
		"deploys.ErrEngine":              deploys.ErrEngine,
		"deploys.ErrVariables":           deploys.ErrVariables,
		"deploys.ErrSource":              deploys.ErrSource,
		"deploys.ErrRegistryLogin":       deploys.ErrRegistryLogin,
		"deploys.ErrRecords":             deploys.ErrRecords,
		"deploys.ErrHasContainers":       deploys.ErrHasContainers,
		"deploys.ErrContainersUnread":    deploys.ErrContainersUnread,
		"deploys.ErrHostUnreached":       deploys.ErrHostUnreached,
		"deploys.ErrNoHost":              deploys.ErrNoHost,
		"deploys.ErrHostConnected":       deploys.ErrHostConnected,
		"deploys.ErrConfirmName":         deploys.ErrConfirmName,
		"deploys.ErrStoppedByPerson":     deploys.ErrStoppedByPerson,
		"deploys.ErrHostSilent":          deploys.ErrHostSilent,
		"deploys.ErrNoRun":               deploys.ErrNoRun,
		"deploys.ErrNoSchedule":          deploys.ErrNoSchedule,
		"deploys.ErrNoSaveSchedule":      deploys.ErrNoSaveSchedule,
		"deploys.ErrSchedulesUnread":     deploys.ErrSchedulesUnread,
		"deploys.ErrJobRunning":          deploys.ErrJobRunning,
		"deploys.ErrNothingWaits":        deploys.ErrNothingWaits,
		"deploys.ErrNoStanding":          deploys.ErrNoStanding,
		"deploys.ErrReplacedWait":        deploys.ErrReplacedWait,
		"deploys.ErrWaitsUnread":         deploys.ErrWaitsUnread,
		"deploys.ErrStartNotConfirmed":   deploys.ErrStartNotConfirmed,
		"hostdeploy.ErrNothingToWaitFor": hostdeploy.ErrNothingToWaitFor,
		"hostdeploy.HeldError":           &hostdeploy.HeldError{Runs: []hostdeploy.HeldRun{{Job: "backup"}}},
		"deploys.ErrRunUnreadable":       deploys.ErrRunUnreadable,
		"deploys.errNeverDeployed":       errNeverDeployed,
		"deploys.errUnresolved":          errUnresolved,

		"hostdeploy.NotSent":                    hostdeploy.NewNotSent("a refusal of no name"),
		"hostdeploy.alsoError":                  hostdeploy.ErrNotReady,
		"hostdeploy.BlockedError":               &hostdeploy.BlockedError{Record: &hostdeploy.Record{Stack: "web", StackID: "web", RequestID: "0123456789abcdef"}},
		"hostdeploy.Refused":                    refused(""),
		"hostdeploy.Refused/data_unknown":       refused("data_unknown"),
		"hostdeploy.Refused/update_interrupted": refused("update_interrupted"),
		"hostdeploy.Refused/unsupported":        refused("unsupported"),
		"hostdeploy.Refused/image_unavailable":  refused("image_unavailable"),
		"hostdeploy.Refused/bind_conflict":      refused("bind_conflict"),
		"hostdeploy.NotCheckedError":            &hostdeploy.NotCheckedError{Why: "variables changed"},
		"hostdeploy.UnreadableError":            &hostdeploy.UnreadableError{Files: []string{"a.json"}},
		"hostdeploy.TakeOverError/volumes":      &hostdeploy.TakeOverError{Volumes: []string{"a", "b"}, Containers: true},
		"hostdeploy.TakeOverError/unknown":      &hostdeploy.TakeOverError{Unknown: true},
		"hostdeploy.TakeOverError":              &hostdeploy.TakeOverError{},
		"hostdeploy.SourceError":                packed(unread),
		"hostdeploy.FallbackError":              &hostdeploy.FallbackError{Fallback: hostdeploy.FallbackSource},
		"hostdeploy.FallbackError/evaluate":     &hostdeploy.FallbackError{Fallback: hostdeploy.FallbackEvaluate},
		"hostdeploy.FallbackError/held":         &hostdeploy.FallbackError{Fallback: hostdeploy.FallbackHeld},
		"hostdeploy.GoBackError":                &hostdeploy.GoBackError{Missing: "its files are gone"},
		"hostdeploy.TimeoutError":               &hostdeploy.TimeoutError{Phase: hostdeploy.PhaseStack, Err: context.DeadlineExceeded},
		"deploys.RuleStop":                      &deploys.RuleStop{Reason: "from_git"},
		"deploys.PullError":                     &deploys.PullError{Image: "example.com/a:1"},
		"deploys.PullError/unknown":             &deploys.PullError{Image: "example.com/a:1", Unknown: true},
		"deploys.PullError/login":               &deploys.PullError{Image: "example.com/a:1", Login: true, Registry: "example.com"},
		"deploys.PullError/saved":               &deploys.PullError{Image: "example.com/a:1", Login: true, Registry: "example.com", Saved: true},
		"deploys.PullError/not sent":            &deploys.PullError{Image: "example.com/a:1", NotSent: unread},

		// Those of other packages.
		"other/git sign in":        git.ErrSignIn,
		"other/git diverged":       git.ErrDiverged,
		"other/git branch changed": git.ErrBranchChanged,
		"other/git no branch":      git.ErrNoBranch,
		"other/secrets":            &secretfiles.Error{Reason: "no source"},
		"other/secret":             &secretfiles.Error{Name: "token", Reason: "no source"},
		"other/host refused":       &hosts.RefusedError{Reason: "Agent runs v0.9.0; upgrade the agent."},
		"other/host checking":      hosts.ErrChecking,
		"other/host not connected": hosts.ErrNotConnected,
		"other/registry logins":    registrylogin.ErrUnreadable,
		"other/stack not found":    store.ErrStackNotFound,
		"other/canceled":           context.Canceled,
		"other/deadline":           context.DeadlineExceeded,
		"other/unknown":            unread,

		// One that wraps another says what it did before.
		"wrap/pull, sign in":             wrap(deploys.ErrGitPull, git.ErrSignIn),
		"wrap/pull, canceled":            wrap(deploys.ErrGitPull, context.Canceled),
		"wrap/auto deploy off, moving":   wrap(deploys.ErrAutoDeployOff, hostdeploy.ErrStackMoving),
		"wrap/rollback, refused":         wrap(hostdeploy.ErrRollbackRefused, refused("unsupported")),
		"wrap/restore base, go back":     wrap(hostdeploy.ErrRestoreBase, &hostdeploy.GoBackError{Missing: "its files are gone"}),
		"wrap/restore base, refused":     wrap(hostdeploy.ErrRestoreBase, refused("")),
		"wrap/restore base, not ready":   wrap(hostdeploy.ErrRestoreBase, hostdeploy.ErrNotReady),
		"wrap/approval unread, canceled": wrap(errApprovalUnread, context.Canceled),
		"wrap/agent unknown, canceled":   wrap(hostdeploy.ErrAgentSourceUnknown, context.Canceled),
		"wrap/unreadable, cause":         wrap(hostdeploy.ErrUnreadable, unread),
		"wrap/source, cause":             fmt.Errorf("%w: %v", deploys.ErrSource, unread),
		"wrap/packed, moved":             packed(hostdeploy.ErrMovedSource),
		"wrap/packed, sign in":           packed(git.ErrSignIn),
		"wrap/packed, canceled":          packed(context.Canceled),
		"wrap/timeout, variables":        &hostdeploy.TimeoutError{Phase: hostdeploy.PhaseStack, Err: hostdeploy.ErrVariables},
		"wrap/timeout, refusal":          &hostdeploy.TimeoutError{Phase: hostdeploy.PhaseStack, Err: hostdeploy.ErrEngineChanged},
	}
}

// The words of an error: what journals say of it, what the API says where that
// is more, and what the page says.
type errorWords struct {
	word, inFull string
	notice       hostNoticeData
}

var wordsByError = map[string]errorWords{
	"deploys.ErrNothingWaits":               {"nothing_waits", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Nothing waits for this stack. Nothing was sent."}},
	"deploys.ErrNoStanding":                 {"cannot_wait", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a signed-in person can wait for a job. Nothing was sent."}},
	"deploys.ErrReplacedWait":               {"replaced", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Newer work waits for the stack's jobs. Nothing was sent."}},
	"deploys.ErrWaitsUnread":                {"state_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "What waits for jobs cannot be read. Nothing was sent."}},
	"deploys.ErrStartNotConfirmed":          {"start_not_confirmed", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the start has no answer. Nothing is known about it from here."}},
	"hostdeploy.ErrNothingToWaitFor":        {"nothing_to_wait_for", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "No job holds this up. Nothing was sent."}},
	"hostdeploy.HeldError":                  {"job_running", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Job backup is running. Try again once its run has ended. Nothing was sent."}},
	"deploys.ErrHostSilent":                 {"host_no_answer", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the host did not answer. Nothing is known about it from here."}},
	"deploys.ErrNoRun":                      {"no_such_run", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "There is no such run. Nothing was sent."}},
	"deploys.ErrNoSchedule":                 {"no_schedule", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The job has no schedule. Nothing was sent."}},
	"deploys.ErrNoSaveSchedule":             {"no_schedule", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The save has no schedule. Nothing was sent."}},
	"deploys.ErrSchedulesUnread":            {"schedule_state_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "What Brine knows of the job schedules cannot be read. Nothing was sent."}},
	"deploys.ErrJobRunning":                 {"job_running", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The job already runs or waits to. Nothing was sent."}},
	"deploys.ErrRunUnreadable":              {"run_unreadable", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the host's answer about a run cannot be read. Nothing is known about it from here."}},
	"deploys.ErrAutoDeployOff":              {"auto_deploy_off", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Git auto-deploy does not run for this stack. Nothing was sent."}},
	"deploys.ErrConfirmName":                {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack's name was not typed. Nothing is known about it from here."}},
	"deploys.ErrContainersUnread":           {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the containers on the stack's target cannot be read. Nothing is known about it from here."}},
	"deploys.ErrEngine":                     {"engine_mismatch", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The recipe's engine does not match the host's engine. Nothing was sent."}},
	"deploys.ErrMaintained":                 {"stopped_for_maintenance", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack is stopped for maintenance. Nothing was sent."}},
	"deploys.ErrGitBusy":                    {"stack_busy", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack stayed busy. Nothing is known about it from here."}},
	"deploys.ErrGitPull":                    {"git_pull_failed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The checkout could not be pulled. Nothing was sent."}},
	"deploys.ErrGitRevision":                {"revision_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The checkout's revision is unavailable. Nothing was sent."}},
	"deploys.ErrHasContainers":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack has containers on its target. Nothing is known about it from here."}},
	"deploys.ErrHostConnected":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack's host is connected. Nothing is known about it from here."}},
	"deploys.ErrHostUnreached":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack's host is not connected. Nothing is known about it from here."}},
	"deploys.ErrMayBeWriting":               {"deploy_refused", "restore_may_still_be_writing", hostNoticeData{Tone: "err", Title: "Not done", Text: "The restore command may still be writing; check the host, then send may_be_writing. Nothing was sent."}},
	"deploys.ErrNoHost":                     {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack is on no paired host. Nothing is known about it from here."}},
	"deploys.ErrPauseAutoDeploy":            {"deploy_refused", "auto_deploy_not_paused", hostNoticeData{Tone: "err", Title: "Nothing was sent", Text: "Git auto-deploy could not be paused. Turn it off in the stack's Git settings, or untick Pause Git auto-deploy."}},
	"deploys.ErrRecords":                    {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: deploy records could not be read. Nothing is known about it from here."}},
	"deploys.ErrRegistryLogin":              {"deploy_refused", "registry_credentials_unused", hostNoticeData{Tone: "err", Title: "Not done", Text: "Registry credentials need a registry named by one of the images, a username and a password or token; Docker Hub is not accepted. Nothing was sent."}},
	"deploys.ErrSource":                     {"source_unavailable", "", hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: "The stack's source cannot be read. Nothing was sent."}},
	"deploys.ErrStoppedByPerson":            {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the stack was stopped. Nothing is known about it from here."}},
	"deploys.ErrVariables":                  {"variables_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack's variables are unavailable. Nothing was sent."}},
	"deploys.PullError":                     {"deploy_refused", "pull_failed: example.com/a:1", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the pull of example.com/a:1 failed. Nothing is known about it from here."}},
	"deploys.PullError/login":               {"deploy_refused", "pull_login_required: example.com/a:1 (example.com refused it, and no saved login was used)", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the pull of example.com/a:1 was refused: example.com refused it, and no saved login was used. Nothing is known about it from here."}},
	"deploys.PullError/not sent":            {"deploy_refused", "pull_failed: example.com/a:1", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the login for the registry of example.com/a:1 was not sent: disk gone. Nothing is known about it from here."}},
	"deploys.PullError/saved":               {"deploy_refused", "pull_login_required: example.com/a:1 (example.com refused the saved login, or it has no access to this image)", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the pull of example.com/a:1 was refused: example.com refused the saved login, or it has no access to this image. Nothing is known about it from here."}},
	"deploys.PullError/unknown":             {"deploy_refused", "pull_unknown: example.com/a:1", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the pull of example.com/a:1 could not be confirmed. Nothing is known about it from here."}},
	"deploys.RuleStop":                      {"from_git", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the update is left to a person: from_git. Nothing is known about it from here."}},
	"deploys.errNeverDeployed":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: Brine has no record of deploying the stack. Nothing is known about it from here."}},
	"deploys.errUnresolved":                 {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the outcome of an earlier request is not known or not settled. Nothing is known about it from here."}},
	"hostdeploy.BlockedError":               {"unresolved_request", "", hostNoticeData{Tone: "err", Title: "Blocked by an earlier request", Text: "Request 01234567 has no final answer yet. Settle it on the stack's Overview first."}},
	"hostdeploy.ErrActionUnavailable":       {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "There is no such action. Nothing was sent."}},
	"hostdeploy.ErrAgentSource":             {"agent_source_not_planned", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "An agent wrote this stack's source, and nobody has applied a plan of it yet; open the stack and press Plan. Nothing was sent."}},
	"hostdeploy.ErrAgentSourceUnknown":      {"agent_source_unknown", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Whether an agent wrote this stack's source cannot be read, so nothing deploys it on its own. Nothing was sent."}},
	"hostdeploy.ErrApprovalOff":             {"approval_turned_off", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Needing a second person was turned off after this was planned; plan again. Nothing was sent."}},
	"hostdeploy.ErrAutoCannot":              {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "A person has to approve it. Nothing was sent."}},
	"hostdeploy.ErrBackupWaits":             {"backup_source_not_approved", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The backup was skipped: the stack's files or variables are not those last approved and deployed. Nothing was sent."}},
	"hostdeploy.ErrDeployedChanged":         {"deployed_source_changed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The last deploy changed since this was planned, or nobody approved it; deploy the stack. Nothing was sent."}},
	"hostdeploy.ErrBindingsChanged":         {"deploy_refused", "bindings_changed", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack's secret bindings changed since this was planned; plan again. Nothing was sent."}},
	"hostdeploy.ErrConfirmStack":            {"confirmation_mismatch", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack's exact name must be typed to confirm this. Nothing was sent."}},
	"hostdeploy.ErrDataRequest":             {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "A restore, accepted data or a skipped save cannot go with this action. Nothing was sent."}},
	"hostdeploy.ErrDeleteDataRequest":       {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "A stack's data is deleted only by a teardown that a person reviews. Nothing was sent."}},
	"hostdeploy.ErrEngineChanged":           {"engine_changed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host's engine is not the one that was reviewed. Nothing was sent."}},
	"hostdeploy.ErrFileSettings":            {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Files.json is damaged or unreadable, so no stack's data can be opened. Nothing was sent."}},
	"hostdeploy.ErrLimitSettings":           {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Limits.json is damaged or unreadable, so nothing is planned: save Settings, Reliability again. Nothing was sent."}},
	"hostdeploy.ErrFileTooLarge":            {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host sent more of the file than the limit allows, so it was not read."}},
	"hostdeploy.ErrFilesChanged":            {"deploy_refused", "files_changed", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack's files changed since this was planned; plan again. Nothing was sent."}},
	"hostdeploy.ErrForeignSnapshot":         {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "A go back restores only snapshots that Brine recorded this stack saving. Nothing was sent."}},
	"hostdeploy.ErrHostBusy":                {"host_busy", "host_busy: the host is busy with other uploads; try again", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host is busy with other uploads; try again. Nothing was sent."}},
	"hostdeploy.ErrImageMissing":            {"deploy_refused", "image_unavailable: the host does not have the image", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host does not have the image. Nothing was sent."}},
	"hostdeploy.ErrImageName":               {"deploy_refused", "project_images_unavailable", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host's plan has an image with no valid image name. Nothing was sent."}},
	"hostdeploy.ErrImageSelection":          {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Choose between 1 and 500 images. Nothing was sent."}},
	"hostdeploy.ErrJobName":                 {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Running a job needs the job's name, which no other action takes. Nothing was sent."}},
	"hostdeploy.ErrMoveUnread":              {"move_unreadable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Whether the stack is being moved cannot be read, so nothing is done with it. Nothing was sent."}},
	"hostdeploy.ErrMovedSource":             {"repository_moved", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since; open the stack and press Plan. Nothing was sent."}},
	"hostdeploy.ErrNeedsApproval":           {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "Waiting for approval. Nothing was sent."}},
	"hostdeploy.ErrNeedsTakeOver":           {"take_over_needs_review", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack was not deployed by Brine; confirm taking it over. Nothing was sent."}},
	"hostdeploy.ErrNoImages":                {"deploy_refused", "project_images_unavailable", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host's plan does not say which images the stack runs. Nothing was sent."}},
	"hostdeploy.ErrNoPlanner":               {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "This plan does not say who made it; plan again. Nothing was sent."}},
	"hostdeploy.ErrNoTakeOver":              {"deploy_refused", "take_over_not_needed", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host has no existing volumes to take over now. Nothing was sent."}},
	"hostdeploy.ErrNoSnapshotBlock":         {"no_snapshot_block", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "No service of the deployed stack has a snapshot block; add one and deploy the stack. Nothing was sent."}},
	"hostdeploy.ErrNothingRunning":          {"nothing_running", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "None of the services to save is running. Nothing was sent."}},
	"hostdeploy.ErrSaveDeployFailed":        {"last_deploy_unsuccessful", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The last deploy did not succeed; deploy the stack again. Nothing was sent."}},
	"hostdeploy.ErrSaveRecovered":           {"recovered_since_deploy", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack was recovered since the last deploy; deploy the stack. Nothing was sent."}},
	"hostdeploy.ErrSaveFilesGone":           {"deployed_files_gone", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host no longer has the files of the last deploy; deploy the stack again. Nothing was sent."}},
	"hostdeploy.ErrSaveNeverDeployed":       {"never_deployed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack has no deploy on this host; deploy it first. Nothing was sent."}},
	"hostdeploy.ErrSaveSecrets":             {"secrets_changed_since_deploy", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The secrets changed since the last deploy; deploy the stack. Nothing was sent."}},
	"hostdeploy.ErrSaveVariables":           {"variables_changed_since_deploy", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The variables changed since the last deploy; deploy the stack. Nothing was sent."}},
	"hostdeploy.ErrNotDeployable":           {"host_not_deployable", "", hostNoticeData{Tone: "err", Title: "This host cannot deploy right now", Text: "It has read-only access or its engine is unreachable."}},
	"hostdeploy.ErrNotDeployedByBrine":      {"not_deployed_by_brine", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack was not deployed by Brine; removing it needs a person to review it. Nothing was sent."}},
	"hostdeploy.ErrNotFound":                {"deploy_refused", "review_replaced", hostNoticeData{Tone: "err", Title: "The review changed", Text: "This review was replaced by a newer one or no longer exists, so nothing was sent. Plan again to review the current state."}},
	"hostdeploy.ErrNotReady":                {"host_not_ready", "host_not_ready: try again", hostNoticeData{Tone: "unknown", Title: "This host is not ready to deploy yet", Text: "Its agent has not yet said that it can. It may still be starting, or its engine did not answer in time. Nothing was sent; try again."}},
	"hostdeploy.ErrPlanChanged":             {"review_changed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The plan has changed since the review. Nothing was sent."}},
	"hostdeploy.ErrNotReviewed":             {"deploy_refused", "review_replaced", hostNoticeData{Tone: "err", Title: "Not done", Text: "The request was already sent or no longer exists. Nothing was sent now."}},
	"hostdeploy.ErrNotUnknown":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Brine has no record that this service's data is unknown. Nothing was sent."}},
	"hostdeploy.ErrNothingToRecover":        {"nothing_to_recover", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "No interrupted update left anything to settle. Nothing was sent."}},
	"hostdeploy.ErrNothingToUpdate":         {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Nothing newer to update. Nothing was sent."}},
	"hostdeploy.ErrOwnPlan":                 {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "You planned this, so another person has to approve it. Nothing was sent."}},
	"hostdeploy.ErrOwnSource":               {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "You changed this stack since its last approved deploy, so another person has to approve it. Nothing was sent."}},
	"hostdeploy.ErrOwnerOnly":               {"deploy_refused", "owner_only", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only an owner may tear down, delete, restore or accept data, skip a save or take over. Nothing was sent."}},
	"hostdeploy.ErrPlanExpired":             {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "This plan waited more than 7 days; plan again. Nothing was sent."}},
	"hostdeploy.ErrReadOnlyHost":            {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This host's agent is read-only. Nothing was sent."}},
	"hostdeploy.ErrRecoverChoice":           {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Recovery needs a choice of the previous or the current containers, which no other action takes. Nothing was sent."}},
	"hostdeploy.ErrRecreateRequest":         {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a person's deploy of the whole stack recreates every container. Nothing was sent."}},
	"hostdeploy.ErrRemovalRequest":          {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Expired snapshots are deleted only by a deploy, update or backup, never together with going back, a restore or accepted data. Nothing was sent."}},
	"hostdeploy.ErrRemoveServicesRequest":   {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a deploy of the whole stack removes what left the stack file. Nothing was sent."}},
	"hostdeploy.ErrReplaceByPerson":         {"deploy_refused", "take_over_needs_person", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a person, in the browser, takes over running containers. Nothing was sent."}},
	"hostdeploy.ErrProposedSource":          {"source_proposed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "A proposed change to this stack's files was accepted, and nobody has applied a plan of it yet; open the stack and press Plan. Nothing was sent."}},
	"hostdeploy.ErrReplaceRequest":          {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a deploy of the stack that removes no service and restores no data takes over containers. Nothing was sent."}},
	"hostdeploy.ErrRestoreBase":             {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The deploy to restore onto cannot be run again. Nothing was sent."}},
	"hostdeploy.ErrRestoredSource":          {"source_restored", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "An earlier version of this stack's files was restored, and nobody has applied a plan of it yet; open the stack and press Plan. Nothing was sent."}},
	"hostdeploy.ErrReviewGone":              {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "That list is no longer current; look at the disk usage again. Nothing was sent."}},
	"hostdeploy.ErrReviewReplaced":          {"review_replaced", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The review was replaced before it was sent. Nothing was sent."}},
	"hostdeploy.ErrRollbackAction":          {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only a deploy or an update can roll back. Nothing was sent."}},
	"hostdeploy.ErrRollbackRefused":         {"rollback_unsupported", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host cannot roll back this deploy. Nothing was sent."}},
	"hostdeploy.ErrServices":                {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Only start, stop and restart can be limited to services. Nothing was sent."}},
	"hostdeploy.ErrSnapshotGone":            {"deploy_refused", "no_such_snapshot", hostNoticeData{Tone: "err", Title: "Not done", Text: "The host has no saved or expired snapshot of that service with that ID. Nothing was sent."}},
	"hostdeploy.ErrStackGone":               {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack is no longer in Brine. Nothing was sent."}},
	"hostdeploy.ErrStackMoving":             {"stack_moving", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack is being moved to another host, and nothing else is done with it until that has ended; open its move. Nothing was sent."}},
	"hostdeploy.ErrStackOnHost":             {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Containers of a stack with this name are already on the host; choose another name. Nothing was sent."}},
	"hostdeploy.ErrTakeOverLabel":           {"broker_stack", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The running containers use Dill's secret broker or secret-enabled labels; taking them over is not supported. Nothing was sent."}},
	"hostdeploy.ErrTokenCannot":             {"waiting_for_approval", "", hostNoticeData{Tone: "err", Title: "Waiting for approval", Text: "A token cannot approve; a person has to, signed in. Nothing was sent."}},
	"hostdeploy.ErrUnreadable":              {"deploy_state_unreadable", "", hostNoticeData{Tone: "err", Title: "Saved deploy state is unreadable", Text: "Nothing was changed. Brine will not deploy this stack until the state under host-deploys can be read."}},
	"hostdeploy.ErrUnrecordedSnapshot":      {"deploy_refused", "unrecorded_snapshot_not_confirmed", hostNoticeData{Tone: "err", Title: "Not done", Text: "Brine has no record of this stack saving a snapshot being restored; confirm that snapshot separately. Nothing was sent."}},
	"hostdeploy.ErrVariables":               {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The variables changed since the review. Nothing was sent."}},
	"hostdeploy.FallbackError":              {"source_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The project could not be used (source_unreadable), so the request would run by labels; it needs a person to review it. Nothing was sent."}},
	"hostdeploy.FallbackError/evaluate":     {"project_does_not_evaluate", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The project could not be used (project_does_not_evaluate), so the request would run by labels; it needs a person to review it. Nothing was sent."}},
	"hostdeploy.FallbackError/held":         {"agent_source_not_planned", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The project could not be used (agent_source_not_planned), so the request would run by labels; it needs a person to review it. Nothing was sent."}},
	"hostdeploy.GoBackError":                {"deploy_refused", "cannot_go_back: its files are gone", hostNoticeData{Tone: "err", Title: "Cannot go back to this version", Text: "Its files are gone. Nothing was sent."}},
	"hostdeploy.NotCheckedError":            {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: variables changed. Nothing is known about it from here."}},
	"hostdeploy.NotSent":                    {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "A refusal of no name. Nothing was sent."}},
	"hostdeploy.alsoError":                  {"host_not_ready", "host_not_ready: try again", hostNoticeData{Tone: "unknown", Title: "This host is not ready to deploy yet", Text: "Its agent has not yet said that it can. It may still be starting, or its engine did not answer in time. Nothing was sent; try again."}},
	"hostdeploy.Refused":                    {"plan_refused", "", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "Reason: ", Detail: "the detail"}},
	"hostdeploy.Refused/bind_conflict":      {"plan_refused", "", hostNoticeData{Tone: "err", Title: "Files on the host would be overwritten", Text: "Nothing was changed. Move or delete the files the host names, then try again", Code: "bind_conflict", Detail: "the detail"}},
	"hostdeploy.Refused/data_unknown":       {"plan_refused", "data_unknown", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "A restore left the data of a service unknown, so it is not started. Choose a way on, here or at the top of the stack page. Nothing was sent", Code: "data_unknown", Detail: "the detail"}},
	"hostdeploy.Refused/image_unavailable":  {"plan_refused", "image_unavailable: the detail", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "Reason: image unavailable. The detail", Code: "image_unavailable"}},
	"hostdeploy.Refused/unsupported":        {"plan_refused", "unsupported", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "Reason: unsupported", Code: "unsupported", Detail: "the detail"}},
	"hostdeploy.Refused/update_interrupted": {"plan_refused", "update_interrupted", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "An update of this stack was interrupted before it could put the previous containers back or remove them. Recover it by choosing which containers to keep. Nothing was sent", Code: "update_interrupted", Detail: "the detail", Recover: true}},
	"hostdeploy.SourceError":                {"source_unavailable", "", hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: "disk gone. Nothing was sent."}},
	"hostdeploy.TakeOverError":              {"take_over_needs_review", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack was not deployed by Brine; confirm taking it over. Nothing was sent."}},
	"hostdeploy.TakeOverError/unknown":      {"take_over_needs_review", "take_over_needs_review: volumes unknown", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack was not deployed by Brine; confirm taking it over; the volumes on the host could not be read. Nothing was sent."}},
	"hostdeploy.TakeOverError/volumes":      {"take_over_needs_review", "take_over_needs_review: existing volumes a, b; the host also has containers of this stack, which confirming takes over", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack was not deployed by Brine; confirm taking it over; volumes with existing data: a, b. Nothing was sent."}},
	"hostdeploy.TimeoutError":               {"host_unavailable", "", hostNoticeData{Tone: "err", Title: "Another request on this stack didn't finish in time", Text: "Nothing was planned; try again."}},
	"hostdeploy.UnreadableError":            {"deploy_state_unreadable", "", hostNoticeData{Tone: "err", Title: "Saved deploy state is unreadable", Text: "Cannot read a.json. It may be a request that is not resolved, so Brine will not deploy this stack until it can be read or is removed."}},
	"hostdeploy.errApprovalUnread":          {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Whether this stack needs a second person cannot be read. Nothing was sent."}},
	"other/canceled":                        {"host_unavailable", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: context canceled. Nothing is known about it from here."}},
	"other/deadline":                        {"host_unavailable", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: context deadline exceeded. Nothing is known about it from here."}},
	"other/git branch changed":              {"git_branch_changed", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the checkout is not on the branch set in Git settings. Nothing is known about it from here."}},
	"other/git diverged":                    {"git_history_rewritten", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the remote's history no longer holds this checkout's commit: it was rewritten, or the checkout has commits that were never pushed. Nothing is known about it from here."}},
	"other/git no branch":                   {"git_branch_missing", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: the remote has no such branch: it was deleted or renamed, or the repository is empty. Nothing is known about it from here."}},
	"other/git sign in":                     {"git_sign_in_failed", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: signing in to the Git server failed; check the token or key for this host in Settings → Git. Nothing is known about it from here."}},
	"other/host checking":                   {"host_unavailable", "host_not_ready: try again", hostNoticeData{Tone: "unknown", Title: "This host is not ready yet", Text: "It has connected and is still being checked. Nothing was sent; try again."}},
	"other/host not connected":              {"host_unavailable", "", hostNoticeData{Tone: "unknown", Title: "Host unavailable", Text: "The host is not connected right now. Nothing is known about it from here."}},
	"other/host refused":                    {"host_unavailable", "host_refused: Agent runs v0.9.0; upgrade the agent.", hostNoticeData{Tone: "err", Title: "Host refused", Text: "Agent runs v0.9.0; upgrade the agent. Nothing was sent."}},
	"other/registry logins":                 {"registry_logins_unreadable", "", hostNoticeData{Tone: "err", Title: "Saved registry logins are unreadable", Text: "Brine cannot tell whether this pull has a login. Nothing was sent."}},
	"other/secret":                          {"secrets_unavailable", "secrets_unavailable: token (no source)", hostNoticeData{Tone: "err", Title: "Secret files were not delivered", Text: "Secrets unavailable: token (no source). No operation was started."}},
	"other/secrets":                         {"secrets_unavailable", "secrets_unavailable: no source", hostNoticeData{Tone: "err", Title: "Secret files were not delivered", Text: "Secrets unavailable: no source. No operation was started."}},
	"other/stack not found":                 {"admission_denied", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: not found. Nothing is known about it from here."}},
	"other/unknown":                         {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Unavailable", Text: "The call to the host failed: disk gone. Nothing is known about it from here."}},
	"wrap/agent unknown, canceled":          {"agent_source_unknown", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Whether an agent wrote this stack's source cannot be read, so nothing deploys it on its own. Nothing was sent."}},
	"wrap/approval unread, canceled":        {"host_unavailable", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "Whether this stack needs a second person cannot be read: context canceled. Nothing was sent."}},
	"wrap/auto deploy off, moving":          {"stack_moving", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The stack is being moved to another host, and nothing else is done with it until that has ended; open its move. Nothing was sent."}},
	"wrap/packed, canceled":                 {"source_unavailable", "", hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: "context canceled. Nothing was sent."}},
	"wrap/packed, moved":                    {"repository_moved", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "This stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since; open the stack and press Plan. Nothing was sent."}},
	"wrap/packed, sign in":                  {"git_sign_in_failed", "", hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: "signing in to the Git server failed; check the token or key for this host in Settings → Git. Nothing was sent."}},
	"wrap/pull, canceled":                   {"git_pull_failed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The checkout could not be pulled: context canceled. Nothing was sent."}},
	"wrap/pull, sign in":                    {"git_sign_in_failed", "", hostNoticeData{Tone: "err", Title: "Not done", Text: "The checkout could not be pulled: signing in to the Git server failed; check the token or key for this host in Settings → Git. Nothing was sent."}},
	"wrap/restore base, go back":            {"deploy_refused", "cannot_go_back: its files are gone", hostNoticeData{Tone: "err", Title: "Cannot restore", Text: "Its files are gone. Nothing was sent."}},
	"wrap/restore base, not ready":          {"host_not_ready", "host_not_ready: try again", hostNoticeData{Tone: "unknown", Title: "This host is not ready to deploy yet", Text: "Its agent has not yet said that it can. It may still be starting, or its engine did not answer in time. Nothing was sent; try again."}},
	"wrap/restore base, refused":            {"plan_refused", "", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "Reason: ", Detail: "the detail"}},
	"wrap/rollback, refused":                {"rollback_unsupported", "unsupported", hostNoticeData{Tone: "err", Title: "The host refused the request", Text: "Reason: unsupported", Code: "unsupported", Detail: "the detail"}},
	"wrap/source, cause":                    {"source_unavailable", "", hostNoticeData{Tone: "err", Title: "The source cannot be read", Text: "The stack's source cannot be read: disk gone. Nothing was sent."}},
	"wrap/timeout, refusal":                 {"engine_changed", "", hostNoticeData{Tone: "err", Title: "Another request on this stack didn't finish in time", Text: "Nothing was planned; try again."}},
	"wrap/timeout, variables":               {"deploy_refused", "", hostNoticeData{Tone: "err", Title: "Another request on this stack didn't finish in time", Text: "Nothing was planned; try again."}},
	"wrap/unreadable, cause":                {"deploy_state_unreadable", "", hostNoticeData{Tone: "err", Title: "Saved deploy state is unreadable", Text: "Nothing was changed. Brine will not deploy this stack until the state under host-deploys can be read."}},
}

// Every error of hostdeploy and deploys keeps its word and the page's whole
// answer. A new one has to be added here.
func TestErrorWords(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	cases := errorCases()

	declared := declaredErrors(t, "hostdeploy", "deploys")
	for name, isError := range declared {
		if _, ok := cases[name]; isError && !ok {
			t.Errorf("%s has no case here", name)
		}
	}
	for name := range wordsByError {
		if cases[name] == nil {
			t.Errorf("%s has words and no error", name)
		}
	}
	for name, err := range cases {
		of, _, _ := strings.Cut(name, "/")
		if _, ok := declared[of]; !ok && of != "other" && of != "wrap" {
			t.Errorf("%s is not declared", of)
		}
		if err == nil {
			continue
		}
		want, ok := wordsByError[name]
		if !ok {
			t.Errorf("%s has no words here", name)
			continue
		}
		if want.inFull == "" {
			want.inFull = want.word
		}
		for _, err := range []error{err, fmt.Errorf("plan: %w", err)} {
			if got := r.handler.Deploys.Reason(err); got != want.word {
				t.Errorf("%s: %q, want %q", name, got, want.word)
			}
			// Some say the error itself after their word.
			if got := r.handler.Deploys.ReasonInFull(context.Background(), err); strings.Replace(got, "plan: ", "", 1) != want.inFull {
				t.Errorf("%s in full: %q, want %q", name, got, want.inFull)
			}
		}
		if got := r.handler.hostMessage(context.Background(), err); !reflect.DeepEqual(got, want.notice) {
			t.Errorf("%s: %#v, want %#v", name, got, want.notice)
		}
	}
}

// declaredErrors are the error variables and types the packages declare, each
// as "package.Name" with true, and their other types with false.
func declaredErrors(t *testing.T, packages ...string) map[string]bool {
	t.Helper()
	declared := map[string]bool{}
	for _, pkg := range packages {
		files, err := filepath.Glob("../" + pkg + "/*.go")
		testutil.OK(t, err)
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			testutil.OK(t, err)
			for _, decl := range parsed.Decls {
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					if decl.Recv != nil && decl.Name.Name == "Error" && decl.Type.Params.NumFields() == 0 {
						recv := decl.Recv.List[0].Type
						if star, ok := recv.(*ast.StarExpr); ok {
							recv = star.X
						}
						declared[pkg+"."+recv.(*ast.Ident).Name] = true
					}
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						switch spec := spec.(type) {
						case *ast.TypeSpec:
							// Listed, and still true if its Error method was seen first.
							name := pkg + "." + spec.Name.Name
							if _, ok := declared[name]; !ok {
								declared[name] = false
							}
						case *ast.ValueSpec:
							for _, name := range spec.Names {
								rest, ok := strings.CutPrefix(name.Name, "Err")
								if !ok {
									rest, ok = strings.CutPrefix(name.Name, "err")
								}
								if first, _ := utf8.DecodeRuneInString(rest); ok && decl.Tok == token.VAR && unicode.IsUpper(first) {
									declared[pkg+"."+name.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}
	return declared
}
