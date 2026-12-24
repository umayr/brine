package agenthost

import (
	"context"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// StorageChecker is the part of Dill's host package that looks for storage that
// was late after a reboot. *host.Host is one.
type StorageChecker interface {
	Storage(context.Context, string) (host.StackStorage, error)
}

var storageStates = map[host.StorageState]agentapi.StorageState{
	host.StoragePresent:    agentapi.StorageState_STORAGE_STATE_PRESENT,
	host.StorageMissing:    agentapi.StorageState_STORAGE_STATE_MISSING,
	host.StorageUnreadable: agentapi.StorageState_STORAGE_STATE_UNREADABLE,
}

func (s *Service) CheckStorage(ctx context.Context, in *agentapi.CheckStorageRequest) (*agentapi.CheckStorageResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if d.Storage == nil {
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this agent does not check storage")
	}
	if err := s.stopping(); err != nil {
		return nil, err
	}
	stack := in.GetStack()
	if stack == "" {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a stack is required")
	}
	// Storage that hangs is asked once, not once for each caller.
	if _, running := s.storageChecks.LoadOrStore(stack, true); running {
		return nil, agentapi.NewError(agentapi.ReasonBusy, "the stack's storage is being checked")
	}
	defer s.storageChecks.Delete(stack)
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	found, err := d.Storage.Storage(ctx, stack)
	if err != nil {
		return nil, engineError(err)
	}
	out := &agentapi.CheckStorageResponse{Waiting: found.Waiting}
	for _, h := range found.Held {
		out.Storage = append(out.Storage, &agentapi.HeldStorage{Services: h.Services, State: storageStates[h.State]})
	}
	return fit(out)
}
