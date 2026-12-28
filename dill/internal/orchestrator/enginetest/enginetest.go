// Package enginetest has the engine that the engines of tests are built on.
package enginetest

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Empty is an engine with nothing on it. A test embeds it and answers what its
// case is about. A change that a test did not expect panics.
type Empty struct{ orchestrator.Engine }

func (Empty) NetworkConsumers(context.Context) ([]orchestrator.NetworkConsumer, error) {
	return nil, nil
}
func (Empty) ListJobs(context.Context, string) ([]string, error) { return nil, nil }
func (Empty) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{}, orchestrator.ErrNotFound
}
func (Empty) TaggedImages(context.Context) ([]orchestrator.TaggedImage, error) { return nil, nil }
func (Empty) StateMarkers(context.Context) ([]orchestrator.StateMarker, error) { return nil, nil }
func (Empty) Identity(context.Context) (string, string, uint32, error) {
	return "", "", 0, errors.New("a test's engine says not which it is")
}

// HostFacts is a host that says nothing of itself, so that its disk is unknown.
func (Empty) HostFacts(context.Context) (orchestrator.HostFacts, error) {
	return orchestrator.HostFacts{}, nil
}
func (Empty) ListSnapshotMarkers(context.Context, string) ([]orchestrator.VolumeInfo, error) {
	return nil, nil
}
func (Empty) InspectVolume(context.Context, string) (*orchestrator.VolumeInfo, error) {
	return nil, nil
}
func (Empty) InspectNetwork(context.Context, string) (*orchestrator.NetworkInfo, error) {
	return nil, nil
}
func (Empty) VolumeState(context.Context, string) (*orchestrator.Stored, error)  { return nil, nil }
func (Empty) NetworkState(context.Context, string) (*orchestrator.Stored, error) { return nil, nil }
func (Empty) ListStackNetworks(context.Context, string) ([]string, error)        { return nil, nil }
func (Empty) ListHelpers(context.Context) (map[string]string, error)             { return nil, nil }
func (Empty) CheckNetworkAttachments(string, int) error                          { return nil }
func (Empty) CheckDevices(context.Context, string, []config.Device) error        { return nil }
func (Empty) CheckNetworkAddressing(context.Context, string, []config.ResolvedNetwork) error {
	return nil
}
func (Empty) SecretFilesSupported(context.Context) error {
	return orchestrator.ErrSecretFilesUnsupported
}
func (Empty) StartsUnlessStopped(context.Context) (bool, error)    { return true, nil }
func (Empty) ImageUser(context.Context, string) (string, error)    { return "", nil }
func (Empty) HostIdentity(context.Context) (string, string, error) { return "", "", nil }
func (Empty) EngineName() string                                   { return "podman" }
func (Empty) CLIEndpoint() string                                  { return "" }
func (Empty) DiagnosticVersion(context.Context) string             { return "unknown" }
func (Empty) ListHostContainers(context.Context) ([]orchestrator.HostContainer, error) {
	return nil, nil
}
func (Empty) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return nil, nil
}
func (Empty) ListComposeMounts(context.Context) ([]orchestrator.ComposeMount, error) {
	return nil, nil
}
