package agenthost

import (
	"context"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

type fakeStorage struct {
	found   host.StackStorage
	err     error
	hold    chan struct{} // when set, a check waits for it
	started chan struct{}
}

func (f *fakeStorage) Storage(context.Context, string) (host.StackStorage, error) {
	if f.hold != nil {
		f.started <- struct{}{}
		<-f.hold
	}
	return f.found, f.err
}

func TestCheckStorage(t *testing.T) {
	t.Parallel()
	c, _, service := connect(t)
	ctx := t.Context()
	check := func(stack string) (*agentapi.CheckStorageResponse, error) {
		return c.CheckStorage(ctx, &agentapi.CheckStorageRequest{Stack: stack})
	}
	storage := &fakeStorage{found: host.StackStorage{Waiting: []string{"web"}, Held: []host.HeldStorage{
		{Services: []string{"web"}, State: host.StorageMissing}, {Services: []string{"db"}, State: host.StoragePresent}, {Services: []string{"job"}, State: host.StorageUnreadable},
	}}}
	deployer := newFakeDeployer()
	service.EnableDeploy(&Deploying{Deployer: deployer, Snapshots: t.TempDir()})
	_, err := check("app")
	wantReason(t, err, agentapi.ReasonUnsupported)

	service.EnableDeploy(&Deploying{Deployer: deployer, Storage: storage, Snapshots: t.TempDir()})
	got, err := check("app")
	if err != nil || !slices.Equal(got.GetWaiting(), []string{"web"}) || len(got.GetStorage()) != 3 ||
		got.GetStorage()[0].GetState() != agentapi.StorageState_STORAGE_STATE_MISSING ||
		got.GetStorage()[1].GetState() != agentapi.StorageState_STORAGE_STATE_PRESENT ||
		got.GetStorage()[2].GetState() != agentapi.StorageState_STORAGE_STATE_UNREADABLE {
		t.Fatalf("%v: %v", got, err)
	}
	_, err = check("")
	wantReason(t, err, agentapi.ReasonInvalidArgument)

	// Storage that hangs is asked once; another stack's is not held up.
	storage.hold, storage.started = make(chan struct{}), make(chan struct{}, 2)
	first := make(chan error, 1)
	go func() { _, err := check("app"); first <- err }()
	<-storage.started
	_, err = check("app")
	wantReason(t, err, agentapi.ReasonBusy)
	close(storage.hold)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := check("app"); err != nil {
		t.Fatal("after the first ended:", err)
	}
}
