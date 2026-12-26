package cutover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

type fakeSource struct {
	containers map[string]*orchestrator.LiveConfig
	volumes    map[string]*orchestrator.VolumeInfo
	networks   map[string]*orchestrator.NetworkInfo
	ports      []orchestrator.PublishedPort
	failVolume string
}

func (f *fakeSource) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if c, ok := f.containers[name]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("%w: %s", orchestrator.ErrNotFound, name)
}
func (f *fakeSource) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if name == f.failVolume {
		return nil, errors.New("boom")
	}
	return f.volumes[name], nil
}
func (f *fakeSource) InspectNetwork(_ context.Context, name string) (*orchestrator.NetworkInfo, error) {
	return f.networks[name], nil
}
func (f *fakeSource) ListComposeContainers(context.Context, string) ([]orchestrator.ProjectContainer, error) {
	return nil, nil
}

func (f *fakeSource) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return f.ports, nil
}

func newFake() *fakeSource {
	return &fakeSource{
		containers: map[string]*orchestrator.LiveConfig{},
		volumes:    map[string]*orchestrator.VolumeInfo{},
		networks:   map[string]*orchestrator.NetworkInfo{},
	}
}

func mountJSON(t *testing.T, typ, a, target string) []byte {
	t.Helper()
	key := "volume"
	if typ == "bind" {
		key = "source"
	}
	return []byte(fmt.Sprintf(`{"type":%q,%q:%q,"target":%q}`, typ, key, a, target))
}

func cfgWith(t *testing.T, decls map[string]config.VolumeDeclaration, svc *config.Service) *config.DillConfig {
	t.Helper()
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": svc}, Volumes: decls}
	if err := config.BindVolumes(cfg); err != nil {
		t.Fatal(err)
	}
	if err := config.BindNetworks(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func find(r *Report, kind string) *Item {
	for i := range r.Items {
		if r.Items[i].Kind == kind {
			return &r.Items[i]
		}
	}
	return nil
}

func build(t *testing.T, cfg *config.DillConfig, src Source, opts Options) *Report {
	t.Helper()
	r, err := Build(context.Background(), cfg, "app", src, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func managedLabels(stack, service string) *orchestrator.LiveConfig {
	return &orchestrator.LiveConfig{SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": service}}
}

func TestContainerChecks(t *testing.T) {
	cfg := cfgWith(t, nil, &config.Service{Image: "busybox"})
	cases := []struct {
		name   string
		live   *orchestrator.LiveConfig
		kind   string
		status string
		action string
	}{
		{"absent", nil, KindContainer, StatusOK, ""},
		{"managed", managedLabels("app", "web"), KindContainer, StatusOK, ""},
		{"compose", &orchestrator.LiveConfig{UserLabels: map[string]string{composeProjectLabel: "shop", composeServiceLabel: "frontend"}}, KindComposeContainer, StatusAction,
			"stop and remove the Compose container app_web (project shop, service frontend) during the cutover window; Dill will not adopt it"},
		{"managed by another stack", managedLabels("other", "web"), KindForeignContainer, StatusAction, "foreign container occupies the name"},
		{"foreign", &orchestrator.LiveConfig{UserLabels: map[string]string{"x": "y"}}, KindForeignContainer, StatusAction, "foreign container occupies the name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := newFake()
			if tc.live != nil {
				src.containers["app_web"] = tc.live
			}
			r := build(t, cfg, src, Options{})
			it := find(r, tc.kind)
			if it == nil || it.Status != tc.status || it.Resource != "app_web" || !strings.Contains(it.Action, tc.action) {
				t.Fatalf("%+v in %+v", it, r.Items)
			}
			if r.Ready != (tc.status == StatusOK) {
				t.Fatalf("ready=%v", r.Ready)
			}
		})
	}
	// containerName override.
	cfg = cfgWith(t, nil, &config.Service{Image: "busybox", ContainerName: "custom"})
	src := newFake()
	src.containers["custom"] = &orchestrator.LiveConfig{UserLabels: map[string]string{composeProjectLabel: "shop"}}
	if it := find(build(t, cfg, src, Options{}), KindComposeContainer); it == nil || it.Resource != "custom" {
		t.Fatalf("containerName not honoured: %+v", it)
	}
}

func volCfg(t *testing.T, d config.VolumeDeclaration) *config.DillConfig {
	return cfgWith(t, map[string]config.VolumeDeclaration{"data": d},
		&config.Service{Image: "busybox", Mounts: []json.RawMessage{mountJSON(t, "volume", "data", "/data")}})
}

func TestVolumeChecks(t *testing.T) {
	external := config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "shop_data"}
	plain := config.VolumeDeclaration{Ownership: config.VolumeManaged}
	custom := config.VolumeDeclaration{Ownership: config.VolumeManaged, Labels: map[string]string{"k": "v"}}
	owned := func(extra map[string]string) *orchestrator.VolumeInfo {
		l := map[string]string{"dill.managed": "true", "dill.stack": "app"}
		for k, v := range extra {
			l[k] = v
		}
		return &orchestrator.VolumeInfo{Name: "app_data", Driver: "local", Labels: l}
	}
	cases := []struct {
		name     string
		decl     config.VolumeDeclaration
		engine   string
		vol      *orchestrator.VolumeInfo
		kind     string
		status   string
		contains string
	}{
		{"external missing", external, "shop_data", nil, KindMissingExternalVolume, StatusAction, "never creates external volumes"},
		{"external present", external, "shop_data", &orchestrator.VolumeInfo{Name: "shop_data"}, KindVolume, StatusOK, "retained"},
		{"managed missing", plain, "app_data", nil, KindVolume, StatusInfo, "create it empty"},
		{"plain owned", plain, "app_data", owned(nil), KindVolume, StatusOK, "reused"},
		{"plain unlabelled reused as-is", plain, "app_data", &orchestrator.VolumeInfo{Name: "app_data", Driver: "local", Labels: map[string]string{"com.docker.compose.project": "app"}}, KindVolume, StatusOK, "reuses it as-is"},
		{"custom owned", custom, "app_data", owned(map[string]string{"k": "v"}), KindVolume, StatusOK, "reused"},
		{"custom unlabelled refused", custom, "app_data", &orchestrator.VolumeInfo{Name: "app_data", Driver: "local"}, KindVolumeConflict, StatusAction, "not labelled"},
		{"custom settings differ", custom, "app_data", owned(nil), KindVolumeConflict, StatusAction, "differ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := newFake()
			if tc.vol != nil {
				src.volumes[tc.engine] = tc.vol
			}
			r := build(t, volCfg(t, tc.decl), src, Options{})
			it := find(r, tc.kind)
			if it == nil || it.Status != tc.status || it.Resource != tc.engine || !strings.Contains(it.Detail+it.Action, tc.contains) {
				t.Fatalf("%+v in %+v", it, r.Items)
			}
		})
	}
}

func TestUnreferencedComposeVolume(t *testing.T) {
	plain := config.VolumeDeclaration{Ownership: config.VolumeManaged}
	src := newFake()
	src.volumes["shop_data"] = &orchestrator.VolumeInfo{Name: "shop_data"}
	cfg := volCfg(t, plain) // resolves to app_data, not shop_data
	r := build(t, cfg, src, Options{ComposeProject: "shop"})
	it := find(r, KindUnreferencedComposeVol)
	if it == nil || it.Status != StatusAction || it.Resource != "shop_data" || r.Ready {
		t.Fatalf("%+v", r.Items)
	}
	want := `existing Compose volume shop_data would not be used; a new empty volume app_data would be created. Pin it: ownership = "external"; engineName = "shop_data" (or run dill-import --pin-volumes)`
	if it.Action != want {
		t.Fatalf("action %q", it.Action)
	}
	// Without the project there is no way to know the Compose name.
	if find(build(t, cfg, src, Options{}), KindUnreferencedComposeVol) != nil {
		t.Fatal("reported without --compose-project")
	}
	// Pinned: the declaration references shop_data exactly.
	pinned := volCfg(t, config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "shop_data"})
	r = build(t, pinned, src, Options{ComposeProject: "shop"})
	if find(r, KindUnreferencedComposeVol) != nil || !r.Ready {
		t.Fatalf("pinned config still blocked: %+v", r.Items)
	}
	// Same project and stack name: the plain declaration already is shop_data.
	r, err := Build(context.Background(), cfg, "shop", src, Options{ComposeProject: "shop"})
	if err != nil || find(r, KindUnreferencedComposeVol) != nil {
		t.Fatalf("%v %+v", err, r)
	}
	// Absent Compose volume: nothing to report.
	if r := build(t, cfg, newFake(), Options{ComposeProject: "shop"}); find(r, KindUnreferencedComposeVol) != nil {
		t.Fatal("reported a volume that does not exist")
	}
}

func TestNetworkChecks(t *testing.T) {
	nets := []config.NetworkDeclaration{
		{Name: "ext", Ownership: config.NetworkExternal},
		{Name: "back", Ownership: config.NetworkManaged},
	}
	svc := &config.Service{Image: "busybox", Networks: []config.NetworkAttachment{{Network: "ext"}, {Network: "back"}}}
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": svc}, Networks: nets}
	if err := config.BindNetworks(cfg); err != nil {
		t.Fatal(err)
	}
	src := newFake()
	r := build(t, cfg, src, Options{})
	if it := find(r, KindMissingExternalNetwork); it == nil || it.Resource != "ext" || it.Status != StatusAction || r.Ready {
		t.Fatalf("%+v", r.Items)
	}
	src.networks["ext"] = &orchestrator.NetworkInfo{Name: "ext"}
	src.networks["app_back"] = &orchestrator.NetworkInfo{Name: "app_back", Labels: map[string]string{"com.docker.compose.project": "app"}}
	r = build(t, cfg, src, Options{})
	if it := find(r, KindNetworkConflict); it == nil || it.Resource != "app_back" || it.Status != StatusAction {
		t.Fatalf("%+v", r.Items)
	}
	src.networks["app_back"] = &orchestrator.NetworkInfo{Name: "app_back", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.network": "back"}}
	if r = build(t, cfg, src, Options{}); !r.Ready || find(r, KindNetworkConflict) != nil {
		t.Fatalf("owned network blocked: %+v", r.Items)
	}
	// A job joins the stack's network too, and nothing else here does.
	cfg.Jobs = map[string]*config.Job{"migrate": {Image: "busybox"}}
	if it := find(build(t, cfg, src, Options{}), KindNetwork); it == nil || it.Resource != "app" {
		t.Fatalf("the job's network is not reported: %+v", it)
	}
	// Legacy service without attachments uses the implicit stack network.
	legacy := cfgWith(t, nil, &config.Service{Image: "busybox"})
	src = newFake()
	src.networks["app"] = &orchestrator.NetworkInfo{Name: "app"}
	if it := find(build(t, legacy, src, Options{}), KindNetworkConflict); it == nil || it.Resource != "app" {
		t.Fatal("implicit network occupied by a foreign network not reported")
	}
}

func portCfg(t *testing.T, raw ...string) *config.DillConfig {
	svc := &config.Service{Image: "busybox"}
	for _, p := range raw {
		svc.Ports = append(svc.Ports, json.RawMessage(p))
	}
	return cfgWith(t, nil, svc)
}

func TestPortChecks(t *testing.T) {
	cfg := portCfg(t, `{"target":80,"published":8080}`, `{"target":53,"published":5353,"protocol":"udp","hostIp":"127.0.0.1"}`, `{"target":90,"published":0}`, `{"target":91}`)
	src := newFake()
	src.ports = []orchestrator.PublishedPort{
		{Container: "shop-web-1", Labels: map[string]string{composeProjectLabel: "shop", composeServiceLabel: "web"}, HostIP: "0.0.0.0", Port: 8080, Protocol: "tcp"},
		{Container: "dns", HostIP: "127.0.0.1", Port: 5353, Protocol: "udp"},
		{Container: "other-proto", HostIP: "0.0.0.0", Port: 5353, Protocol: "tcp"},
		{Container: "other-ip", HostIP: "10.0.0.5", Port: 5353, Protocol: "udp"},
		{Container: "app_web", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}, HostIP: "0.0.0.0", Port: 8080, Protocol: "tcp"},
		{Container: "dynamic", HostIP: "0.0.0.0", Port: 90, Protocol: "tcp"},
	}
	r := build(t, cfg, src, Options{})
	var got []Item
	for _, it := range r.Items {
		if it.Kind == KindPortInUse {
			got = append(got, it)
		}
	}
	if len(got) != 2 {
		t.Fatalf("want 2 port items, got %+v", got)
	}
	if got[0].Resource != "8080/tcp" || !strings.Contains(got[0].Detail, "shop-web-1 (Compose project shop, service web)") || got[0].Status != StatusAction {
		t.Fatalf("%+v", got[0])
	}
	if got[1].Resource != "127.0.0.1:5353/udp" || !strings.Contains(got[1].Detail, "container dns") || strings.Contains(got[1].Detail, "Compose project") {
		t.Fatalf("%+v", got[1])
	}
	if r.Ready {
		t.Fatal("ready despite port conflicts")
	}
	// No port query at all when nothing is published.
	if r := build(t, cfgWith(t, nil, &config.Service{Image: "busybox"}), &fakeSource{}, Options{}); !r.Ready {
		t.Fatalf("%+v", r.Items)
	}
}

func TestBindChecksAreInformational(t *testing.T) {
	svc := &config.Service{Image: "busybox", Mounts: []json.RawMessage{mountJSON(t, "bind", "/srv/data", "/data")}}
	r := build(t, cfgWith(t, nil, svc), newFake(), Options{})
	it := find(r, KindBindCheck)
	if it == nil || it.Status != StatusInfo || it.Resource != "/srv/data" || !r.Ready {
		t.Fatalf("%+v", r.Items)
	}
}

func TestReadyRequiresNoActions(t *testing.T) {
	cfg := cfgWith(t, nil, &config.Service{Image: "busybox"})
	src := newFake()
	src.containers["app_web"] = managedLabels("app", "web")
	if r := build(t, cfg, src, Options{}); !r.Ready || r.Actions() != 0 || r.Stack != "app" {
		t.Fatalf("%+v", r)
	}
}

func TestInspectionErrorsFailTheReport(t *testing.T) {
	src := newFake()
	src.failVolume = "app_data"
	if _, err := Build(context.Background(), volCfg(t, config.VolumeDeclaration{Ownership: config.VolumeManaged}), "app", src, Options{}); err == nil {
		t.Fatal("engine failure was swallowed")
	}
}

func TestJSONShape(t *testing.T) {
	r := build(t, volCfg(t, config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "gone"}), newFake(), Options{})
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["ready"] != false || got["stack"] != "app" {
		t.Fatalf("%s", b)
	}
	for _, raw := range got["items"].([]any) {
		item := raw.(map[string]any)
		if len(item) != 5 {
			t.Fatalf("item keys: %v", item)
		}
		for _, k := range []string{"kind", "resource", "status", "detail", "action"} {
			if _, ok := item[k].(string); !ok {
				t.Fatalf("item %v lacks string %s", item, k)
			}
		}
	}
}
