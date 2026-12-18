// Package agentapi defines the calls between Brine and its agents. The Go code
// in *.pb.go is generated from agent.proto by "make proto".
package agentapi

// MaxMessageBytes is the largest single message either side accepts. Set it as
// the send and receive limit of both the gRPC client and server.
const MaxMessageBytes = 16 << 20

// requiredAccess lists every call and the access it needs. A call that is
// missing here is refused, so a new one cannot be exposed by accident.
var requiredAccess = map[string]Access{
	HostService_Describe_FullMethodName:             Access_ACCESS_READ_ONLY,
	HostService_ListContainers_FullMethodName:       Access_ACCESS_READ_ONLY,
	HostService_InspectContainer_FullMethodName:     Access_ACCESS_READ_ONLY,
	HostService_StreamContainerLogs_FullMethodName:  Access_ACCESS_READ_ONLY,
	HostService_GetContainerStats_FullMethodName:    Access_ACCESS_READ_ONLY,
	HostService_ListImages_FullMethodName:           Access_ACCESS_READ_ONLY,
	HostService_ListResources_FullMethodName:        Access_ACCESS_READ_ONLY,
	HostService_StreamHostMetrics_FullMethodName:    Access_ACCESS_READ_ONLY,
	HostService_Plan_FullMethodName:                 Access_ACCESS_DEPLOY,
	HostService_ListSnapshots_FullMethodName:        Access_ACCESS_READ_ONLY,
	HostService_RemoveSnapshot_FullMethodName:       Access_ACCESS_DEPLOY,
	HostService_Cancel_FullMethodName:               Access_ACCESS_DEPLOY,
	HostService_Status_FullMethodName:               Access_ACCESS_READ_ONLY,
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
