package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/cutover"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// readOnlyProbe is an engine whose every mutating call is recorded and fails.
// Reads serve the maps below. It is the evidence that dill cutover cannot
// change the engine.
type readOnlyProbe struct {
	*fakeEngine
	mu         sync.Mutex
	mutations  []string
	containers map[string]*orchestrator.LiveConfig
	volumes    map[string]*orchestrator.VolumeInfo
	networks   map[string]*orchestrator.NetworkInfo
	ports      []orchestrator.PublishedPort
	project    []orchestrator.ProjectContainer
}

func newProbe() *readOnlyProbe {
	return &readOnlyProbe{
		fakeEngine: newFakeEngine(),
		containers: map[string]*orchestrator.LiveConfig{},
		volumes:    map[string]*orchestrator.VolumeInfo{},
		networks:   map[string]*orchestrator.NetworkInfo{},
	}
}

var errMutation = errors.New("mutation attempted")

func (p *readOnlyProbe) mutated(call string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mutations = append(p.mutations, call)
	return errMutation
}

func (p *readOnlyProbe) PullImage(_ context.Context, image string, _ orchestrator.PullOptions, _ io.Writer) error {
	return p.mutated("PullImage " + image)
}
func (p *readOnlyProbe) StartService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) (string, error) {
	return "", p.mutated("StartService " + name)
}
func (p *readOnlyProbe) ProbeService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) error {
	return p.mutated("ProbeService " + name)
}
func (p *readOnlyProbe) RemoveProbes(_ context.Context, stack string) error {
	return p.mutated("RemoveProbes " + stack)
}
func (p *readOnlyProbe) StopService(_ context.Context, name string) error {
	return p.mutated("StopService " + name)
}
func (p *readOnlyProbe) StartExisting(_ context.Context, name string) error {
	return p.mutated("StartExisting " + name)
}
func (p *readOnlyProbe) RemoveService(_ context.Context, name string) error {
	return p.mutated("RemoveService " + name)
}
func (p *readOnlyProbe) EnsureNetwork(_ context.Context, name string) error {
	return p.mutated("EnsureNetwork " + name)
}
func (p *readOnlyProbe) DeleteNetwork(_ context.Context, id string) error {
	return p.mutated("DeleteNetwork " + id)
}
func (p *readOnlyProbe) EnsureAddressedNetworks(_ context.Context, stack string, _ []config.ResolvedNetwork) error {
	return p.mutated("EnsureAddressedNetworks " + stack)
}
func (p *readOnlyProbe) RemoveImage(_ context.Context, name string, _ bool) error {
	return p.mutated("RemoveImage " + name)
}
func (p *readOnlyProbe) EnsureVolume(_ context.Context, name, _ string) error {
	return p.mutated("EnsureVolume " + name)
}
func (p *readOnlyProbe) DeleteVolume(_ context.Context, name string) (string, error) {
	return "", p.mutated("DeleteVolume " + name)
}
func (p *readOnlyProbe) RenameContainer(_ context.Context, id, _ string) error {
	return p.mutated("RenameContainer " + id)
}
func (p *readOnlyProbe) SetRestartPolicy(_ context.Context, id, _ string, _ int) error {
	return p.mutated("SetRestartPolicy " + id)
}
func (p *readOnlyProbe) StopWithin(_ context.Context, id string, _ time.Duration) error {
	return p.mutated("StopWithin " + id)
}
func (p *readOnlyProbe) TagImage(_ context.Context, id, _, _ string) error {
	return p.mutated("TagImage " + id)
}
func (p *readOnlyProbe) CreateJob(_ context.Context, spec orchestrator.JobSpec) (string, error) {
	return "", p.mutated("CreateJob " + spec.Name)
}
func (p *readOnlyProbe) StartJob(_ context.Context, id string) error {
	return p.mutated("StartJob " + id)
}
func (p *readOnlyProbe) Exec(_ context.Context, id string, _ []string, _ string) (orchestrator.ExecResult, error) {
	return orchestrator.ExecResult{}, p.mutated("Exec " + id)
}
func (p *readOnlyProbe) RemoveJob(_ context.Context, id string) error {
	return p.mutated("RemoveJob " + id)
}
func (p *readOnlyProbe) EnsureStateMarker(_ context.Context, m orchestrator.StateMarker) error {
	return p.mutated("EnsureStateMarker " + m.Name)
}
func (p *readOnlyProbe) CreateSnapshotMarker(_ context.Context, name string, _ map[string]string) error {
	return p.mutated("CreateSnapshotMarker " + name)
}
func (p *readOnlyProbe) RemoveSnapshotMarker(_ context.Context, name string) error {
	return p.mutated("RemoveSnapshotMarker " + name)
}
func (p *readOnlyProbe) CreateMoveVolume(_ context.Context, name string, _ map[string]string) error {
	return p.mutated("CreateMoveVolume " + name)
}
func (p *readOnlyProbe) RunHelper(_ context.Context, spec orchestrator.HelperSpec, _ io.Reader, _ io.Writer) error {
	return p.mutated("RunHelper " + spec.Name)
}
func (p *readOnlyProbe) RemoveHelper(_ context.Context, name string) error {
	return p.mutated("RemoveHelper " + name)
}
func (p *readOnlyProbe) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if c, ok := p.containers[name]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("%w: %s", orchestrator.ErrNotFound, name)
}
func (p *readOnlyProbe) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	return p.volumes[name], nil
}
func (p *readOnlyProbe) InspectNetwork(_ context.Context, name string) (*orchestrator.NetworkInfo, error) {
	return p.networks[name], nil
}
func (p *readOnlyProbe) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return p.ports, nil
}

func (p *readOnlyProbe) ListComposeContainers(context.Context, string) ([]orchestrator.ProjectContainer, error) {
	return p.project, nil
}

// TestProbeCoversEveryMutator keeps the no-mutation evidence honest: any new
// Engine method must be classified as a read or be recorded by the probe.
func TestProbeCoversEveryMutator(t *testing.T) {
	t.Parallel()
	reads := map[string]bool{"ImageExists": true, "LocalImageID": true, "ImageHealthTest": true, "IsReady": true, "ServiceStatus": true, "Logs": true,
		"InspectConfig": true, "ListStack": true, "ListStacks": true, "NetworkConsumers": true, "ListStackVolumes": true, "ListStackNetworks": true, "Close": true,
		"TaggedImages": true, "RunState": true, "ImageUser": true, "ImageCommand": true, "WaitJob": true, "InspectJob": true, "ListJobs": true,
		"StateMarkers": true, "Identity": true, "HostIdentity": true, "EngineName": true, "CLIEndpoint": true, "DiagnosticVersion": true,
		"InspectVolume": true, "InspectNetwork": true, "ListSnapshotMarkers": true, "VolumeState": true, "NetworkState": true,
		"Rootless": true, "ListHelpers": true, "ListMoveVolumes": true, "ListPublishedPorts": true, "ListComposeContainers": true,
		"CheckNetworkAttachments": true, "CheckNetworkAddressing": true, "CheckDevices": true, "PlanVolume": true, "PlanNetwork": true,
		"SecretFilesSupported": true, "StartsUnlessStopped": true, "ListHostContainers": true, "HostFacts": true}
	probe := newProbe()
	typ := reflect.TypeFor[orchestrator.Engine]()
	for method := range typ.Methods() {
		if reads[method.Name] {
			continue
		}
		args := make([]reflect.Value, method.Type.NumIn())
		for j := range args {
			in := method.Type.In(j)
			if in == reflect.TypeFor[context.Context]() {
				args[j] = reflect.ValueOf(context.Background())
			} else {
				args[j] = reflect.Zero(in)
			}
		}
		before := len(probe.mutations)
		out := reflect.ValueOf(probe).MethodByName(method.Name).Call(args)
		last := out[len(out)-1]
		if len(probe.mutations) != before+1 || last.IsNil() || !errors.Is(last.Interface().(error), errMutation) {
			t.Errorf("engine method %s is neither a known read nor recorded as a failing mutation by the probe", method.Name)
		}
	}
}

func cutoverConfig(t *testing.T) *config.DillConfig {
	t.Helper()
	cfg := &config.DillConfig{
		Name: "app", Engine: "docker",
		Services: map[string]*config.Service{"web": {
			Image: "busybox",
			Ports: []json.RawMessage{json.RawMessage(`{"target":80,"published":8080}`)},
			Mounts: []json.RawMessage{
				json.RawMessage(`{"type":"volume","volume":"data","target":"/data"}`),
				json.RawMessage(`{"type":"bind","source":"/srv/conf","target":"/conf"}`),
			},
		}},
		Volumes: map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged}},
	}
	if err := config.BindVolumes(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

type cutoverResult struct {
	Ready bool           `json:"ready"`
	Stack string         `json:"stack"`
	Items []cutover.Item `json:"items"`
}

func runCutoverJSON(t *testing.T, probe *readOnlyProbe, cfg *config.DillConfig, args ...string) (cutoverResult, int, string) {
	t.Helper()
	var res cutoverResult
	var code int
	var out string
	withTestRuntime(t, probe, cfg, func() {
		var err error
		out, _, err = captureCommand(t, "", func() error { return run(append([]string{"cutover", "--format", "json"}, args...)) })
		code = exitCodeFor(err)
		if err := json.Unmarshal([]byte(out), &res); err != nil && code != 1 && code != 2 {
			t.Fatalf("not JSON: %v\n%s", err, out)
		}
	})
	return res, code, out
}

func kinds(r cutoverResult) map[string]cutover.Item {
	m := map[string]cutover.Item{}
	for _, it := range r.Items {
		m[it.Kind] = it
	}
	return m
}

func TestCutoverReportsConflictsAndExitsThree(t *testing.T) {
	probe := newProbe()
	probe.containers["app_web"] = &orchestrator.LiveConfig{UserLabels: map[string]string{
		"com.docker.compose.project": "shop", "com.docker.compose.service": "web", "SECRET": "do-not-print"}}
	probe.volumes["shop_data"] = &orchestrator.VolumeInfo{Name: "shop_data"}
	probe.ports = []orchestrator.PublishedPort{{Container: "shop-web-1", HostIP: "0.0.0.0", Port: 8080, Protocol: "tcp",
		Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}}}
	res, code, out := runCutoverJSON(t, probe, cutoverConfig(t), "--compose-project", "shop")
	if code != 3 || res.Ready || res.Stack != "app" {
		t.Fatalf("code=%d %+v", code, res)
	}
	got := kinds(res)
	for _, want := range []string{cutover.KindComposeContainer, cutover.KindUnreferencedComposeVol, cutover.KindPortInUse, cutover.KindBindCheck} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "do-not-print") {
		t.Fatal("label values leaked into the report")
	}
	if len(probe.mutations) != 0 {
		t.Fatalf("mutations: %v", probe.mutations)
	}
}

func TestCutoverReadyExitsZeroAfterPinAndRemoval(t *testing.T) {
	probe := newProbe()
	probe.volumes["shop_data"] = &orchestrator.VolumeInfo{Name: "shop_data"}
	cfg := cutoverConfig(t)
	cfg.Volumes["data"] = config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "shop_data"}
	if err := config.BindVolumes(cfg); err != nil {
		t.Fatal(err)
	}
	res, code, out := runCutoverJSON(t, probe, cfg, "--compose-project", "shop")
	if code != 0 || !res.Ready {
		t.Fatalf("code=%d %s", code, out)
	}
	for _, it := range res.Items {
		if it.Status == cutover.StatusAction {
			t.Fatalf("unexpected action %+v", it)
		}
	}
	if len(probe.mutations) != 0 {
		t.Fatalf("mutations: %v", probe.mutations)
	}
}

// Compose's default names (shop-db-1) never collide with Dill's, so the
// project's containers are listed even when they hold no name or port.
func TestCutoverReportsRemainingProjectContainers(t *testing.T) {
	probe := newProbe()
	probe.volumes["app_data"] = &orchestrator.VolumeInfo{Name: "app_data"}
	probe.project = []orchestrator.ProjectContainer{{Name: "shop-db-1", Service: "db", Active: true}, {Name: "shop-init-1", Service: "init"}}
	res, code, out := runCutoverJSON(t, probe, cutoverConfig(t), "--compose-project", "shop")
	status := map[string]string{}
	for _, it := range res.Items {
		if it.Kind == cutover.KindComposeContainer {
			status[it.Resource] = it.Status
		}
	}
	if code != 3 || res.Ready || status["shop-db-1"] != cutover.StatusAction || status["shop-init-1"] != cutover.StatusInfo {
		t.Fatalf("code=%d %s", code, out)
	}
	probe.project = probe.project[1:]
	if res, code, out = runCutoverJSON(t, probe, cutoverConfig(t), "--compose-project", "shop"); code != 0 || !res.Ready {
		t.Fatalf("a stopped container alone must not block: code=%d %s", code, out)
	}
	if len(probe.mutations) != 0 {
		t.Fatalf("cutover mutated: %v", probe.mutations)
	}
}

func TestCutoverTextOutput(t *testing.T) {
	probe := newProbe()
	probe.containers["app_web"] = &orchestrator.LiveConfig{UserLabels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}}
	withTestRuntime(t, probe, cutoverConfig(t), func() {
		out, _, err := captureCommand(t, "", func() error { return run([]string{"cutover"}) })
		if exitCodeFor(err) != 3 {
			t.Fatalf("exit %d (%v)", exitCodeFor(err), err)
		}
		for _, want := range []string{"Containers", "Volumes", "Bind sources (manual checks)", "[action] compose-container app_web", "action: deploy with --take-over, which stops the Compose container app_web (project shop, service web)", "1 action(s) required"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})
	ready := newProbe()
	cfg := cutoverConfig(t)
	cfg.Services["web"].Ports = nil
	withTestRuntime(t, ready, cfg, func() {
		out, _, err := captureCommand(t, "", func() error { return run([]string{"cutover"}) })
		if err != nil || !strings.HasSuffix(out, "Ready for cutover\n") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}

func TestCutoverInvalidInputExitsTwo(t *testing.T) {
	withTestRuntime(t, newProbe(), cutoverConfig(t), func() {
		for _, args := range [][]string{
			{"cutover", "--format", "yaml"},
			{"cutover", "--compose-project", "Bad Name"},
			{"cutover", "--compose-project", "-x"},
			{"cutover", "extra"},
			{"cutover", "--nope"},
		} {
			_, _, err := captureCommand(t, "", func() error { return run(args) })
			if exitCodeFor(err) != 2 {
				t.Errorf("%v: exit %d (%v)", args, exitCodeFor(err), err)
			}
		}
	})
}

// unreadableEngine does not say which ports are taken.
type unreadableEngine struct{ *readOnlyProbe }

func (unreadableEngine) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return nil, errors.New("cannot inspect the ports")
}

func TestCutoverFailedInspectionFails(t *testing.T) {
	withTestRuntime(t, unreadableEngine{newProbe()}, cutoverConfig(t), func() {
		_, _, err := captureCommand(t, "", func() error { return run([]string{"cutover"}) })
		if exitCodeFor(err) != 1 || err == nil || !strings.Contains(err.Error(), "cannot inspect") {
			t.Fatalf("exit %d: %v", exitCodeFor(err), err)
		}
	})
}

func TestCutoverJSONFailureIsJSON(t *testing.T) {
	withTestRuntime(t, unreadableEngine{newProbe()}, cutoverConfig(t), func() {
		out, _, err := captureCommand(t, "", func() error { return run([]string{"cutover", "--format", "json"}) })
		var failure map[string]string
		if exitCodeFor(err) != 1 || json.Unmarshal([]byte(out), &failure) != nil || failure["kind"] != "operational_failure" {
			t.Fatalf("exit %d out=%q", exitCodeFor(err), out)
		}
	})
}

func TestCutoverExitCodeMapping(t *testing.T) {
	t.Parallel()
	if exitCodeFor(errCutoverActionRequired) != 3 || exitCodeFor(fmt.Errorf("wrapped: %w", errCutoverActionRequired)) != 3 {
		t.Fatal("errCutoverActionRequired must exit 3")
	}
}
