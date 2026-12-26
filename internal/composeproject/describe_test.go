package composeproject

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/go-connections/nat"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/umayr/brine/dill/host"
)

// member is a container as Compose makes it, from an image with these settings.
func member(service string, base dockerspec.DockerOCIImageConfig, cfg container.Config, hc container.HostConfig) Container {
	id := strings.Repeat(service[:1], 64)
	labels := map[string]string{ProjectLabel: "app", serviceLabel: service, numberLabel: "1", "io.portainer.accesscontrol": "x"}
	for k, v := range base.Labels {
		labels[k] = v
	}
	for k, v := range cfg.Labels {
		labels[k] = v
	}
	cfg.Labels = labels
	cfg.Hostname = id[:12]
	cfg.Env = append(slices.Clone(base.Env), cfg.Env...)
	if cfg.Cmd == nil {
		cfg.Cmd = base.Cmd
	}
	if cfg.Entrypoint == nil {
		cfg.Entrypoint = base.Entrypoint
	}
	if cfg.Image == "" {
		cfg.Image = "example/" + service + ":1"
	}
	if hc.NetworkMode == "" {
		hc.NetworkMode = "app_default"
	}
	return Container{
		Inspect: container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{ID: id, Name: "/app-" + service + "-1", Image: "sha256:" + service, HostConfig: &hc},
			Config:            &cfg,
			NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
				string(hc.NetworkMode): {Aliases: []string{"app-" + service + "-1", service, id[:12]}},
			}},
		},
		Image: &image.InspectResponse{RepoDigests: []string{"example/x@sha256:1"}, Config: &base},
		Named: "sha256:" + service,
	}
}

func composeNetwork(key string) network.Inspect {
	return network.Inspect{Name: "app_" + key, Driver: "bridge", Labels: map[string]string{ProjectLabel: "app", networkLabel: key}}
}

func input(containers ...Container) Input {
	return Input{Project: "app", Stack: "app", Containers: containers,
		Networks: map[string]network.Inspect{"app_default": composeNetwork("default")}}
}

func base() dockerspec.DockerOCIImageConfig {
	return dockerspec.DockerOCIImageConfig{ImageConfig: ocispec.ImageConfig{
		Env: []string{"PATH=/usr/bin"}, Cmd: []string{"serve"}, Entrypoint: []string{"/entry"},
		Labels: map[string]string{"vendor": "example"}, User: "app", WorkingDir: "/srv",
	}}
}

func TestOnlyWhatDiffersFromTheImageIsWritten(t *testing.T) {
	plain := member("web", base(), container.Config{User: "app", WorkingDir: "/srv"}, container.HostConfig{})
	out, err := Describe(input(plain))
	if err != nil {
		t.Fatal(err)
	}
	if want := "services:\n    web:\n        image: example/web:1\n"; out.Compose != want || len(out.Environment)+len(out.Notes)+len(out.Blockers) != 0 {
		t.Fatalf("%q %+v", out.Compose, out)
	}
}

func TestProjectConvertsWithoutItsValuesInTheCompose(t *testing.T) {
	db := member("db", base(), container.Config{User: "app", Env: []string{"POSTGRES_PASSWORD=hidden$value", "EMPTY="}},
		container.HostConfig{RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}})
	db.Inspect.Mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "app_pg", Destination: "/var/lib/db", RW: true}}
	web := member("web", base(), container.Config{User: "app", Cmd: []string{"serve", "$HOME"}, Labels: map[string]string{
		"com.example.tier": "front", dependsLabel: "db:service_healthy:false,gone:service_started:false"}},
		container.HostConfig{
			PortBindings: nat.PortMap{"80/tcp": {{HostPort: "8080"}}},
			CapAdd:       []string{"CAP_NET_ADMIN"},
			Resources:    container.Resources{Memory: 64 << 20, Devices: []container.DeviceMapping{{PathOnHost: "/dev/dri", PathInContainer: "/dev/dri", CgroupPermissions: "rwm"}}},
		})
	web.Inspect.Name = "/shopfront"
	web.Inspect.Mounts = []container.MountPoint{{Type: mount.TypeBind, Source: "/srv/www", Destination: "/www"}}

	out, err := Describe(input(web, db))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Compose, "hidden") || strings.Contains(out.Compose, "portainer") || strings.Contains(out.Compose, "vendor") {
		t.Fatal(out.Compose)
	}
	if out.Environment["db"]["POSTGRES_PASSWORD"] != "hidden$value" || len(out.Environment["web"]) != 0 {
		t.Fatal(out.Environment)
	}
	for _, want := range []string{"name: app_pg", "external: true", "source: /srv/www", "- serve\n", "$$HOME", "8080:80", "NET_ADMIN", "/dev/dri", "- shopfront", "com.example.tier"} {
		if !strings.Contains(out.Compose, want) {
			t.Errorf("missing %q in\n%s", want, out.Compose)
		}
	}
	notes := strings.Join(out.Notes, "\n")
	for _, want := range []string{"container was named shopfront", "depended on gone"} {
		if !strings.Contains(notes, want) {
			t.Errorf("missing note %q in\n%s", want, notes)
		}
	}
	result, err := host.ConvertCompose(out.Compose, "", host.ComposeOptions{Name: "app", Engine: "docker", Environment: out.Environment})
	if err != nil {
		t.Fatal(err, out.Compose)
	}
	if strings.Contains(string(result.Pkl), "hidden") || result.Values["POSTGRES_PASSWORD"] != "hidden$value" {
		t.Fatal(string(result.Pkl))
	}
}

// A $ in a path is the path's own, not a variable.
func TestDollarSignsInPathsAreKept(t *testing.T) {
	web := member("web", base(), container.Config{User: "app", WorkingDir: "/srv/$app"}, container.HostConfig{Tmpfs: map[string]string{"/tmp/$t": ""}})
	web.Inspect.Mounts = []container.MountPoint{
		{Type: mount.TypeBind, Source: "/srv/$www", Destination: "/www/$HOME", RW: true},
		{Type: mount.TypeVolume, Name: "app_pg", Destination: "/data/${x}", RW: true},
	}
	out, err := Describe(input(web))
	if err != nil {
		t.Fatal(err)
	}
	result, err := host.ConvertCompose(out.Compose, "", host.ComposeOptions{Name: "app", Engine: "docker"})
	if err != nil {
		t.Fatal(err, out.Compose)
	}
	for _, want := range []string{"/srv/$app", "/tmp/$t", "/srv/$www", "/www/$HOME", "/data/${x}"} {
		if !strings.Contains(string(result.Pkl), strconv.Quote(want)) {
			t.Errorf("missing %q in\n%s", want, result.Pkl)
		}
	}
	if len(result.Variables) != 0 {
		t.Errorf("%+v", result.Variables)
	}
}

func TestNetworksKeepTheirPlace(t *testing.T) {
	web := member("web", base(), container.Config{}, container.HostConfig{NetworkMode: "app_back"})
	web.Inspect.NetworkSettings.Networks["proxy"] = &network.EndpointSettings{}
	in := input(web)
	in.Stack = "app"
	in.Networks = map[string]network.Inspect{"app_back": composeNetwork("back"), "proxy": {Name: "proxy", Driver: "bridge"}}
	out, err := Describe(in)
	if err != nil {
		t.Fatal(err)
	}
	// The stack's own network would take the old one's name; the shared one is joined.
	for _, want := range []string{"name: app-back", "name: proxy", "external: true", "aliases:\n                    - web\n"} {
		if !strings.Contains(out.Compose, want) {
			t.Errorf("missing %q in\n%s", want, out.Compose)
		}
	}
}

func TestAFixedAddressIsKeptOnASharedNetwork(t *testing.T) {
	web := member("web", base(), container.Config{}, container.HostConfig{NetworkMode: "app_back"})
	web.Inspect.NetworkSettings.Networks["app_back"].IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: "172.30.0.5"}
	web.Inspect.NetworkSettings.Networks["proxy"] = &network.EndpointSettings{IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: "172.31.0.5"}}
	in := input(web)
	in.Stack = "app"
	in.Networks = map[string]network.Inspect{"app_back": composeNetwork("back"), "proxy": {Name: "proxy", Driver: "bridge"}}
	out, err := Describe(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Compose, "ipv4_address: 172.31.0.5") || strings.Contains(out.Compose, "172.30.0.5") {
		t.Error(out.Compose)
	}
	if !slices.ContainsFunc(out.Notes, func(n string) bool { return strings.Contains(n, "its fixed address on app_back is left out") }) {
		t.Error(out.Notes)
	}
	result, err := host.ConvertCompose(out.Compose, "", host.ComposeOptions{Name: "app", Engine: "docker"})
	if err != nil || !strings.Contains(string(result.Pkl), `ipv4Address = "172.31.0.5"`) {
		t.Error(err, string(result.Pkl))
	}
}

func TestWhatDillCannotDoIsSaid(t *testing.T) {
	web := member("web", base(), container.Config{}, container.HostConfig{
		SecurityOpt: []string{"seccomp={\"long\":1}"}, IpcMode: "host", Runtime: "nvidia",
		Resources: container.Resources{DeviceRequests: []container.DeviceRequest{{Driver: "other", Count: 1}}},
	})
	second := member("web", base(), container.Config{}, container.HostConfig{})
	out, err := Describe(input(web, second))
	if err != nil {
		t.Fatal(err)
	}
	blockers := strings.Join(out.Blockers, "\n")
	for _, want := range []string{"2 copies", "security option seccomp,", "other than NVIDIA GPUs", "(ipc)", "nvidia runtime"} {
		if !strings.Contains(blockers, want) {
			t.Errorf("missing %q in\n%s", want, blockers)
		}
	}
	if strings.Contains(blockers, "long") {
		t.Fatal(blockers)
	}
}

func TestGPUsAreConverted(t *testing.T) {
	gpu := func(r container.DeviceRequest) container.HostConfig {
		if r.Capabilities == nil {
			r.Capabilities = [][]string{{"gpu"}}
		}
		return container.HostConfig{Resources: container.Resources{DeviceRequests: []container.DeviceRequest{r}}}
	}
	withRuntime := gpu(container.DeviceRequest{Driver: "nvidia", Count: -1})
	withRuntime.Runtime = "nvidia"
	for name, tc := range map[string]struct {
		host container.HostConfig
		want string
	}{
		"all":          {gpu(container.DeviceRequest{Count: -1}), `gpus = "all"`},
		"a number":     {gpu(container.DeviceRequest{Driver: "nvidia", Count: 2}), "gpus = 2"},
		"named":        {gpu(container.DeviceRequest{DeviceIDs: []string{"0", "GPU-3a23c669"}}), `gpus { "0"; "GPU-3a23c669" }`},
		"by CDI name":  {gpu(container.DeviceRequest{Driver: "cdi", DeviceIDs: []string{"nvidia.com/gpu=1"}}), `gpus { "1" }`},
		"capabilities": {gpu(container.DeviceRequest{Count: 1, Capabilities: [][]string{{"gpu", "video"}}}), "NVIDIA_DRIVER_CAPABILITIES"},
		"runtime":      {withRuntime, `gpus = "all"`},
	} {
		out, err := Describe(input(member("web", base(), container.Config{}, tc.host)))
		if err != nil || len(out.Blockers) != 0 {
			t.Errorf("%s: %v %v", name, out.Blockers, err)
			continue
		}
		result, err := host.ConvertCompose(out.Compose, "", host.ComposeOptions{Name: "app", Engine: "docker"})
		if err != nil || !strings.Contains(string(result.Pkl), tc.want) {
			t.Errorf("%s: %v\n%s\n%s", name, err, out.Compose, result.Pkl)
		}
	}

	// Podman shows only the device nodes the request became.
	in := input(member("web", base(), container.Config{}, container.HostConfig{Resources: container.Resources{Devices: []container.DeviceMapping{
		{PathOnHost: "/dev/nvidia0", PathInContainer: "/dev/nvidia0"}, {PathOnHost: "/dev/dri/card0", PathInContainer: "/dev/dri/card0"}}}}))
	in.Podman = true
	out, err := Describe(in)
	if err != nil || strings.Contains(out.Compose, "nvidia") || !strings.Contains(out.Compose, "/dev/dri/card0") || len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "add gpus") {
		t.Fatal(out, err)
	}
}

func TestPodmansOwnDefaultsAreNotWritten(t *testing.T) {
	pids := int64(2048)
	web := member("web", base(), container.Config{User: "app", StopSignal: "SIGTERM", Env: []string{"container=podman", "TERM=xterm", "HOME=/root"}},
		container.HostConfig{Resources: container.Resources{PidsLimit: &pids}, Sysctls: map[string]string{"net.ipv4.ping_group_range": "0 0"},
			LogConfig: container.LogConfig{Type: "journald"}})
	in := input(web)
	in.Podman = true
	out, err := Describe(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Rootless = true
	if rootless, err := Describe(in); err != nil || len(rootless.Notes) != 1 || !strings.Contains(rootless.Notes[0], "devices") {
		t.Fatal(rootless.Notes, err)
	}
	if want := "services:\n    web:\n        image: example/web:1\n"; out.Compose != want || len(out.Environment) != 0 {
		t.Fatalf("%q %v", out.Compose, out.Environment)
	}
}

func TestAProjectWithoutServicesFails(t *testing.T) {
	once := member("web", base(), container.Config{Labels: map[string]string{oneOffLabel: "True"}}, container.HostConfig{})
	if _, err := Describe(input(once)); err == nil {
		t.Fatal("described")
	}
}

// part is a member that says what it depends on.
func part(service, depends string, hc container.HostConfig) Container {
	return member(service, base(), container.Config{User: "app", Labels: map[string]string{dependsLabel: depends}}, hc)
}

func sharedText(out Description) string {
	var all []string
	for _, s := range out.Shared {
		all = append(all, s.Kind+" "+s.Name+" "+s.Text)
	}
	return strings.Join(all, "\n")
}

func TestAPartKeepsWhatItSharesUnderItsName(t *testing.T) {
	volume := func(c Container, name string) Container {
		c.Inspect.Mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: name, Destination: "/data", RW: true}}
		return c
	}
	db := volume(part("db", "", container.HostConfig{}), "app_data")
	web := part("web", "db:service_healthy:false", container.HostConfig{})
	worker := volume(part("worker", "web:service_started:false", container.HostConfig{}), "app_data")
	web.Inspect.NetworkSettings.Networks["app_front"] = &network.EndpointSettings{}
	in := input(db, web, worker)
	in.Networks["app_front"] = composeNetwork("front")
	in.Volumes = map[string]string{"app_data": "app"}

	in.Services = []string{"web"}
	out, err := Describe(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: app_default", "external: true", "- web\n", "name: app-front"} {
		if !strings.Contains(out.Compose, want) {
			t.Errorf("missing %q in\n%s", want, out.Compose)
		}
	}
	if strings.Contains(out.Compose, "depends_on") || strings.Contains(out.Compose, "example/db") {
		t.Error(out.Compose)
	}
	text := sharedText(out)
	for _, want := range []string{"network app_default Used by web, and outside this stack by db, worker.", "web depends on db, which is left behind",
		"worker is left behind and depends on web: docker compose up would start the old web again."} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if len(out.Services) != 3 || strings.Contains(text, "app_front") || !out.Shared[0].ByCompose {
		t.Error(out.Services, text)
	}

	// The rest, once the first part is a stack of its own and its old container
	// is gone.
	in = input(db, worker)
	in.Volumes = map[string]string{"app_data": "app"}
	in.Others = []Neighbour{{Name: "front_web", Networks: []string{"app_default"}}}
	if out, err = Describe(in); err != nil {
		t.Fatal(err)
	}
	if text := sharedText(out); !strings.Contains(out.Compose, "name: app_default") || !strings.Contains(text, "container front_web") || strings.Contains(text, "volume") {
		t.Errorf("%s\n%s", out.Compose, text)
	}
	in.Services = []string{"gone"}
	if _, err := Describe(in); !errors.Is(err, ErrServiceGone) {
		t.Error(err)
	}
}

func TestWhatCannotBeSplitBlocksTheChoice(t *testing.T) {
	target := part("db", "", container.HostConfig{})
	id := target.Inspect.ID
	linked := part("web", "", container.HostConfig{})
	linked.Inspect.NetworkSettings.Networks["app_default"].Links = []string{"app-db-1:database"}
	for want, user := range map[string]Container{
		"web uses the network of db":   part("web", "", container.HostConfig{NetworkMode: container.NetworkMode("container:" + id)}),
		"web mounts the volumes of db": part("web", "", container.HostConfig{VolumesFrom: []string{id + ":ro"}}),
		"web is linked to db":          linked,
	} {
		for _, chosen := range []string{"web", "db"} {
			in := input(target, user)
			in.Services = []string{chosen}
			out, err := Describe(in)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Shared) == 0 || !out.Shared[0].Blocks || out.Shared[0].Text != want+". Choose both or neither." {
				t.Errorf("%s of %q: %+v", chosen, want, out.Shared)
			}
		}
		out, err := Describe(input(target, user))
		if err != nil || len(out.Shared) != 0 {
			t.Errorf("both of %q: %v %+v", want, err, out.Shared)
		}
	}
}

func TestTheVersionFollowsTheAppAndNotTheStacksName(t *testing.T) {
	read := func(change func(*Input)) string {
		in := input(part("web", "", container.HostConfig{}), part("db", "", container.HostConfig{}))
		in.Networks["app_front"] = composeNetwork("front")
		in.Containers[0].Inspect.NetworkSettings.Networks["app_front"] = &network.EndpointSettings{}
		change(&in)
		out, err := Describe(in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Version
	}
	same := read(func(*Input) {})
	if same != read(func(in *Input) { in.Stack = "other" }) || same != read(func(in *Input) { in.Services = []string{"web", "db"} }) {
		t.Error("the version changes with the name")
	}
	for name, change := range map[string]func(*Input){
		"container": func(in *Input) { in.Containers[1].Inspect.ID = "new" },
		"choice":    func(in *Input) { in.Services = []string{"web"} },
		"neighbour": func(in *Input) { in.Others = []Neighbour{{Name: "proxy", Networks: []string{"app_default"}}} },
		"memory":    func(in *Input) { in.Containers[0].Inspect.HostConfig.Memory = 64 << 20 },
	} {
		if read(change) == same {
			t.Errorf("the version stays the same with another %s", name)
		}
	}
}

// A systemd unit that runs a container would own it beside Dill.
func TestASystemdUnitIsNotLeftAsASecondOwner(t *testing.T) {
	describeUnit := func(unit string, up, rootless bool) Description {
		t.Helper()
		web := member("web", base(), container.Config{Labels: map[string]string{unitLabel: unit}}, container.HostConfig{})
		web.Inspect.State = &container.State{Running: up}
		in := input(web)
		in.Podman, in.Rootless = true, rootless
		out, err := Describe(in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Compose, unitLabel) {
			t.Fatal(out.Compose)
		}
		return out
	}
	for _, c := range []struct {
		unit         string
		up, rootless bool
		blocked      string
		noted        string
	}{
		{"web.service", true, true, "run systemctl --user disable --now web.service first", ""},
		{"web.service", true, false, "run sudo systemctl disable --now web.service first", ""},
		{"web.service", false, true, "", "run systemctl --user disable web.service."},
		{"podman-compose@app.service", true, true, "", "run systemctl --user disable podman-compose@app.service so"},
		{"x; rm -rf /.service", true, true, "cannot be written here", ""},
	} {
		out := describeUnit(c.unit, c.up, c.rootless)
		blockers, notes := strings.Join(out.Blockers, "\n"), strings.Join(out.Notes, "\n")
		if (c.blocked == "") != (blockers == "") || !strings.Contains(blockers, c.blocked) || !strings.Contains(notes, c.noted) ||
			strings.Contains(blockers+notes, "rm -rf") {
			t.Errorf("%q: blockers %q, notes %q", c.unit, blockers, notes)
		}
	}
}
