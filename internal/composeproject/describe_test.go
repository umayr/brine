package composeproject

import (
	"slices"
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
