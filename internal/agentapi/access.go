// Package agentapi defines the calls between Brine and its agents. The Go code
// in *.pb.go is generated from agent.proto by "make proto".
package agentapi

import (
	"regexp"
	"slices"
	"strconv"
	"time"
)

// Older reports whether a is a release that came before the release b. It is
// false when either is not a release tag. It never changes: see Upgrade.
func Older(a, b string) bool {
	x, okA := release(a)
	y, okB := release(b)
	return okA && okB && slices.Compare(x[:], y[:]) < 0
}

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func release(tag string) (parts [3]int, ok bool) {
	found := releaseTag.FindStringSubmatch(tag)
	if found == nil {
		return parts, false
	}
	for i, text := range found[1:] {
		parts[i], _ = strconv.Atoi(text) // nine digits fit
	}
	return parts, true
}

// MaxMessageBytes is the largest single message either side accepts. Set it as
// the send and receive limit of both the gRPC client and server.
const MaxMessageBytes = 16 << 20

// ArchiveFolder is the record of an uploaded archive that names the stack's folder
// in it.
const ArchiveFolder = "BRINE.folder"

// MaxDescribedProjects is how many projects one DescribeProjects takes.
const MaxDescribedProjects = 20

// The limits of one console, which the agent enforces and Brine matches. The
// frames are small so that a slow reader holds back the engine within a frame.
const (
	ConsoleFrameBytes     = 4096
	ConsoleMaxInputBytes  = 16 << 20
	ConsoleMaxOutputBytes = 512 << 20
	ConsoleTTL            = 8 * time.Hour
	// ConsoleIdle is how long Brine keeps a console with nothing typed or printed.
	ConsoleIdle = 30 * time.Minute
	// ConsoleOpenWait is how long the agent waits for the first request.
	ConsoleOpenWait = 10 * time.Second
	// A terminal size is within these bounds, and each one counts as
	// ConsoleSizeBytes against ConsoleMaxInputBytes.
	ConsoleMaxColumns = 500
	ConsoleMaxRows    = 200
	ConsoleSizeBytes  = 16
)

// The limits of one copy of a move; chunks of ReadFiles have the same. A host sends chunks of MoveChunkBytes at
// most, and ends a copy in which nothing has moved for MoveStall.
const (
	MoveChunkBytes = 256 << 10
	MoveStall      = 10 * time.Minute
)

// ValidConsoleSize is whether a terminal size is within the console's bounds.
func ValidConsoleSize(columns, rows uint32) bool {
	return columns >= 1 && columns <= ConsoleMaxColumns && rows >= 1 && rows <= ConsoleMaxRows
}

// requiredAccess lists every call and the access it needs. A call that is
// missing here is refused, so a new one cannot be exposed by accident.
var requiredAccess = map[string]Access{
	HostService_Describe_FullMethodName: Access_ACCESS_READ_ONLY,
	// The host's --self-upgrade decides, not its access.
	HostService_Upgrade_FullMethodName:              Access_ACCESS_READ_ONLY,
	HostService_ListContainers_FullMethodName:       Access_ACCESS_READ_ONLY,
	HostService_InspectContainer_FullMethodName:     Access_ACCESS_READ_ONLY,
	HostService_StreamContainerLogs_FullMethodName:  Access_ACCESS_READ_ONLY,
	HostService_GetContainerStats_FullMethodName:    Access_ACCESS_READ_ONLY,
	HostService_ListImages_FullMethodName:           Access_ACCESS_READ_ONLY,
	HostService_GetDiskUsage_FullMethodName:         Access_ACCESS_READ_ONLY,
	HostService_RemoveUnusedImage_FullMethodName:    Access_ACCESS_DEPLOY,
	HostService_ListResources_FullMethodName:        Access_ACCESS_READ_ONLY,
	HostService_CreateNetwork_FullMethodName:        Access_ACCESS_DEPLOY,
	HostService_RemoveNetwork_FullMethodName:        Access_ACCESS_DEPLOY,
	HostService_DescribeProjects_FullMethodName:     Access_ACCESS_DEPLOY,
	HostService_StreamHostMetrics_FullMethodName:    Access_ACCESS_READ_ONLY,
	HostService_Plan_FullMethodName:                 Access_ACCESS_DEPLOY,
	HostService_PlanDraft_FullMethodName:            Access_ACCESS_DEPLOY,
	HostService_ListSnapshots_FullMethodName:        Access_ACCESS_READ_ONLY,
	HostService_ListDataSnapshots_FullMethodName:    Access_ACCESS_READ_ONLY,
	HostService_ListJobs_FullMethodName:             Access_ACCESS_READ_ONLY,
	HostService_ListJobRuns_FullMethodName:          Access_ACCESS_READ_ONLY,
	HostService_ReadJobLog_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_StopJobRun_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_RemoveSnapshot_FullMethodName:       Access_ACCESS_DEPLOY,
	HostService_KeptContainers_FullMethodName:       Access_ACCESS_READ_ONLY,
	HostService_RemoveKeptContainers_FullMethodName: Access_ACCESS_DEPLOY,
	HostService_Cancel_FullMethodName:               Access_ACCESS_DEPLOY,
	HostService_Status_FullMethodName:               Access_ACCESS_READ_ONLY,
	HostService_FailedOutput_FullMethodName:         Access_ACCESS_DEPLOY,
	HostService_ChangeContainerState_FullMethodName: Access_ACCESS_DEPLOY,
	HostService_UploadProject_FullMethodName:        Access_ACCESS_DEPLOY,
	HostService_Apply_FullMethodName:                Access_ACCESS_DEPLOY,
	HostService_Fence_FullMethodName:                Access_ACCESS_DEPLOY,
	HostService_Acknowledge_FullMethodName:          Access_ACCESS_DEPLOY,
	HostService_SecretRequirements_FullMethodName:   Access_ACCESS_DEPLOY,
	HostService_SecretStatus_FullMethodName:         Access_ACCESS_DEPLOY,
	HostService_WriteSecret_FullMethodName:          Access_ACCESS_DEPLOY,
	HostService_RemoveSecret_FullMethodName:         Access_ACCESS_DEPLOY,
	HostService_PullImage_FullMethodName:            Access_ACCESS_DEPLOY,
	HostService_RemoveImage_FullMethodName:          Access_ACCESS_DEPLOY,
	HostService_CheckImageUpdate_FullMethodName:     Access_ACCESS_DEPLOY,
	HostService_CheckRegistryLogin_FullMethodName:   Access_ACCESS_DEPLOY,
	HostService_CheckImageVersions_FullMethodName:   Access_ACCESS_DEPLOY,
	HostService_Console_FullMethodName:              Access_ACCESS_DEPLOY,
	HostService_SurveyMove_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_CheckMoveTarget_FullMethodName:      Access_ACCESS_DEPLOY,
	HostService_MarkMove_FullMethodName:             Access_ACCESS_DEPLOY,
	HostService_MoveStatus_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_ReadMoveData_FullMethodName:         Access_ACCESS_DEPLOY,
	HostService_WriteMoveData_FullMethodName:        Access_ACCESS_DEPLOY,
	HostService_VerifyMoveData_FullMethodName:       Access_ACCESS_DEPLOY,
	HostService_FinishMove_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_CancelMove_FullMethodName:           Access_ACCESS_DEPLOY,
	HostService_ListFilePlaces_FullMethodName:       Access_ACCESS_DEPLOY,
	HostService_ListFiles_FullMethodName:            Access_ACCESS_DEPLOY,
	HostService_ReadFiles_FullMethodName:            Access_ACCESS_DEPLOY,
	HostService_CheckStorage_FullMethodName:         Access_ACCESS_DEPLOY,
}

// Allowed reports whether an agent granted the given access may serve the call
// named by fullMethod. Unknown calls and unknown access levels are refused.
func Allowed(granted Access, fullMethod string) bool {
	need, known := requiredAccess[fullMethod]
	if !known {
		return false
	}
	switch granted {
	case Access_ACCESS_DEPLOY:
		return true
	case Access_ACCESS_READ_ONLY:
		return need == Access_ACCESS_READ_ONLY
	default:
		return false
	}
}
