package plan

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// TestEveryFieldDiff pins the name, the text and the order of every difference
// a plan can show.
func TestEveryFieldDiff(t *testing.T) {
	raw := func(objects ...string) (out []json.RawMessage) {
		for _, o := range objects {
			out = append(out, json.RawMessage(o))
		}
		return out
	}
	id := func(digit string) string { return "sha256:" + strings.Repeat(digit, 64) }
	network := func(name string) config.NetworkDeclaration {
		return config.NetworkDeclaration{Name: name, Ownership: config.NetworkManaged}
	}
	// Everything a recipe can ask for.
	full := func() *config.Service {
		grace := config.GracePeriod(30)
		return &config.Service{
			Image: "app:2", BaseDir: "/b", User: "1000", Restart: "on-failure", RestartRetries: ptr(5),
			Environment: map[string]string{"CHANGED": "new", "NEW": "x"},
			Labels:      map[string]string{"changed": "new", "new": "x"},
			Ports:       raw(`{"target":80,"published":8080,"protocol":"tcp"}`, `{"target":53,"published":53,"protocol":"udp"}`),
			Mounts: raw(`{"type":"bind","source":"/srv/new","target":"/data","readOnly":true}`, `{"type":"volume","volume":"cache","target":"/cache"}`,
				`{"type":"tmpfs","target":"/tmp","size":1048576}`, `{"type":"tmpfs","target":"/run/new"}`),
			DeclaredVolumes:  map[string]config.VolumeDeclaration{"cache": {Ownership: config.VolumeManaged}},
			DeclaredNetworks: map[string]config.NetworkDeclaration{"front": network("front"), "back": network("back")},
			Networks:         []config.NetworkAttachment{{Network: "front", Aliases: []string{"www"}, IPv4Address: "10.0.0.5"}, {Network: "back"}},
			HealthCheck:      &config.HealthCheck{Test: json.RawMessage(`["CMD","true"]`)},
			Entrypoint:       []string{"/new", "a b"}, Command: []string{"serve", "--new"},
			Init: ptr(true), Privileged: true, CapAdd: []string{"SYS_TIME", "NET_ADMIN"}, CapDrop: []string{"NET_RAW"}, NoNewPrivileges: true,
			PidMode: "host", Cpuset: "0-1", MemLimit: ptr(int64(512 << 20)), MemReservation: ptr(int64(128 << 20)), CPUs: ptr(1.5), CPUShares: ptr(512), PidsLimit: ptr(100),
			ReadOnlyRootFilesystem: true, GroupAdd: []config.GroupID{"20", "10"}, Platform: "linux/arm64", WorkingDir: "/new", Hostname: "web",
			ExtraHosts: []config.ExtraHost{{Hostname: "db", Address: "10.0.0.9"}}, Logging: &config.Logging{Driver: "json-file", MaxSize: ptr(int64(1000)), MaxFile: ptr(3)},
			Devices: []config.Device{{HostPath: "/dev/a"}}, GPUs: &config.GPUs{Count: config.AllGPUs},
			StopSignal: "SIGINT", StopGracePeriod: &grace, Ulimits: map[string]config.Ulimit{"nofile": {Soft: 10, Hard: 20}, "nproc": {Soft: 5, Hard: 5}},
			Sysctls: map[string]string{"net.core.somaxconn": "1024"}, TTY: true, StdinOpen: true, ShmSize: ptr(int64(1 << 20)),
			DNS: []string{"1.1.1.1"}, DNSSearch: []string{"new.lan"}, DNSOptions: []string{"ndots:2", "debug"},
		}
	}
	// A container that has a value of its own for everything.
	other := func() *orchestrator.LiveConfig {
		return &orchestrator.LiveConfig{
			HostConfigKnown: true, MountsKnown: true, RelabelKnown: true, NetworksKnown: true, CapDropKnown: true, DevicesKnown: true, SysctlsKnown: true,
			ID: "0123456789abcdef", Image: "app:1", ImageID: id("a"), User: "0", RestartPolicy: "always",
			Env:         map[string]string{"CHANGED": "old", "GONE": "secret", "IMAGE": "same", "OVER": "", "EMPTY": ""},
			ImageEnv:    map[string]string{"IMAGE": "same", "OVER": "image"},
			UserLabels:  map[string]string{"changed": "old", "gone": "old", "image": "same", "over": "old", "empty": ""},
			ImageLabels: map[string]string{"image": "same", "over": "image"},
			Ports:       []config.PortBinding{{HostIP: "0.0.0.0", Published: "9090", Target: "80", Protocol: "tcp"}, {Published: "443", Target: "443", Protocol: "tcp"}},
			Volumes: []config.VolumeMount{{Type: "bind", Source: "/srv/old", Target: "/data", Propagation: "rslave"}, {Type: "bind", Source: "/srv/gone", Target: "/gone"},
				{Type: "volume", Source: "anonymous", Target: "/anonymous"}},
			AnonymousVolumes: []config.VolumeMount{{Type: "volume", Source: "anonymous", Target: "/anonymous"}},
			AddedPropagation: map[string]bool{"/data": true},
			Tmpfs:            []orchestrator.LiveTmpfs{{Target: "/tmp", Options: config.TmpfsOptions{NoExec: true}}, {Target: "/run/gone", Options: config.TmpfsOptions{NoDev: true}}},
			NetworkMode:      "stack_front",
			Attachments:      []orchestrator.NetworkAttachment{{Network: "stack_front", Aliases: []string{"0123456789ab", "app", "old"}, IPv4Address: "10.0.0.4"}, {Network: "stray"}},
			HealthTest:       []string{"CMD", "false"}, Entrypoint: []string{"/old"}, Command: []string{"serve", "--old"},
			CapAdd: []string{"SYS_ADMIN"}, CapDrop: []string{"CHOWN"}, Cpuset: "2",
			Resources: config.ResourceLimits{Memory: 1, MemoryReservation: 2, NanoCPUs: 250_000_000, CPUShares: 3, PidsLimit: 4},
			GroupAdd:  []string{"30"}, Platform: "linux/amd64", WorkingDir: "/old", Hostname: "old",
			ExtraHosts: []string{"db:10.0.0.8"}, LogDriver: "local", LogOptions: map[string]string{"max-size": "2k", "max-file": "1"},
			Devices: []string{"/dev/b:/dev/b:rwm"}, GPUs: "1", StopSignal: "SIGTERM", StopTimeout: ptr(10),
			Ulimits: map[string]config.Ulimit{"nofile": {Soft: 1, Hard: 2}}, Sysctls: map[string]string{"net.core.somaxconn": "128"}, ShmSize: 64,
			DNS: []string{"8.8.8.8"}, DNSSearch: []string{"old.lan"}, DNSOptions: []string{"rotate"},
		}
	}
	plain := func() *orchestrator.LiveConfig {
		return &orchestrator.LiveConfig{Image: "app:1", ImageID: id("a"), MountsKnown: true}
	}
	secret := config.ResolvedSecret{Name: "db", Source: "db-prod", Revision: "r2", Target: "/run/secrets/db", UID: 1000, GID: 1000, Mode: 256,
		HostPath: "/private/db", HostUID: 1000, HostGID: 1000, HostMode: 256}
	secretService := &config.Service{Image: "app:1", BaseDir: "/b", Secrets: []config.SecretGrant{{Name: "db", Target: secret.Target, UID: 1000, GID: 1000, Mode: 256}},
		Mounts: raw(`{"type":"bind","source":"/srv/new","target":"/data"}`)}
	secretMount := config.VolumeMount{Type: "bind", Source: secret.HostPath, Target: secret.Target, ReadOnly: true}

	const applied = "applied" // stands for the hash of the recipe as it is
	for _, tc := range []struct {
		name    string
		svc     *config.Service
		live    *orchestrator.LiveConfig
		hash    string
		change  func(*orchestrator.LiveConfig)
		localID string
		target  string
		secrets []config.ResolvedSecret
		want    string
	}{
		{name: "every field", svc: full(), live: other(), hash: "old", want: `
				capAdd: "SYS_ADMIN" => "NET_ADMIN,SYS_TIME"
				capDrop: "CHOWN" => "NET_RAW"
				command: "serve --old" => "serve --new"
				config_hash: "old" => "applied"
				cpuShares: "3" => "512"
				cpus: "0.25" => "1.5"
				cpuset: "2" => "0-1"
				devices: "/dev/b:/dev/b:rwm" => "/dev/a:/dev/a:rwm"
				dns: "8.8.8.8" => "1.1.1.1"
				dnsOptions: "rotate" => "debug,ndots:2"
				dnsSearch: "old.lan" => "new.lan"
				entrypoint: "[\"/old\"]" => "[\"/new\" \"a b\"]"
				env.CHANGED: "[redacted]" => "[redacted]"
				env.EMPTY: "[empty]" => "[unset]"
				env.GONE: "[redacted]" => "[unset]"
				env.NEW: "[unset]" => "[redacted]"
				env.OVER: "[empty]" => "[redacted]"
				extraHosts: "db:10.0.0.8" => "db:10.0.0.9"
				gpus: "1" => "all"
				groupAdd: "30" => "10,20"
				health_test: "CMD false" => "CMD true"
				hostname: "old" => "web"
				image: "app:1" => "app:2"
				init: "false" => "true"
				label.changed: "old" => "new"
				label.empty: "[empty]" => ""
				label.gone: "old" => ""
				label.new: "" => "x"
				label.over: "old" => "image"
				logging: "local max-size=2000 max-file=1" => "json-file max-size=1000 max-file=3"
				memLimit: "1" => "536870912"
				memReservation: "2" => "134217728"
				network.stack_back: "" => "attached"
				network.stack_front: "attached aliases=old ipv4Address=10.0.0.4" => "attached aliases=www ipv4Address=10.0.0.5"
				network.stray: "attached" => ""
				noNewPrivileges: "false" => "true"
				pidMode: "private" => "host"
				pidsLimit: "4" => "100"
				platform: "linux/amd64" => "linux/arm64"
				port.443/tcp: "443->443" => ""
				port.53/udp: "" => "53->53"
				port.80/tcp: "9090->80" => "8080->80"
				privileged: "false" => "true"
				readOnlyRootFilesystem: "false" => "true"
				restart: "always" => "on-failure:5"
				shmSize: "64" => "1048576"
				stdinOpen: "false" => "true"
				stopGracePeriod: "10s" => "30s"
				stopSignal: "SIGTERM" => "SIGINT"
				sysctls.net.core.somaxconn: "128" => "1024"
				tmpfs./run/gone: "exec,suid,nodev" => ""
				tmpfs./run/new: "" => "noexec,nosuid,nodev"
				tmpfs./tmp: "noexec,suid,dev" => "noexec,nosuid,nodev,size=1048576"
				tty: "false" => "true"
				ulimits.nofile: "1:2" => "10:20"
				ulimits.nproc: "" => "5:5"
				user: "0" => "1000"
				volume./cache: "" => "volume:stack_cache:/cache"
				volume./data: "bind:/srv/old:/data" => "bind:/srv/new:/data:ro"
				volume./gone: "bind:/srv/gone:/gone" => ""
				workingDir: "/old" => "/new"`},
		{name: "a bare recipe, edited", svc: &config.Service{Image: "app:1"}, live: other(), hash: "old", want: `
				capAdd: "SYS_ADMIN" => ""
				capDrop: "CHOWN" => ""
				config_hash: "old" => "applied"
				cpuShares: "3" => ""
				cpus: "0.25" => ""
				cpuset: "2" => ""
				devices: "/dev/b:/dev/b:rwm" => ""
				env.CHANGED: "[redacted]" => "[unset]"
				env.EMPTY: "[empty]" => "[unset]"
				env.GONE: "[redacted]" => "[unset]"
				env.OVER: "[empty]" => "[redacted]"
				extraHosts: "db:10.0.0.8" => ""
				gpus: "1" => ""
				groupAdd: "30" => ""
				health_test: "CMD false" => ""
				label.changed: "old" => ""
				label.empty: "[empty]" => ""
				label.gone: "old" => ""
				label.over: "old" => "image"
				memLimit: "1" => ""
				memReservation: "2" => ""
				network.stack: "" => "attached"
				network.stack_front: "attached aliases=old" => ""
				network.stray: "attached" => ""
				networkMode: "stack_front" => ""
				port.443/tcp: "443->443" => ""
				port.80/tcp: "0.0.0.0:9090->80" => ""
				restart: "always" => ""
				tmpfs./run/gone: "exec,suid,nodev" => ""
				tmpfs./tmp: "noexec,suid,dev" => ""
				user: "0" => ""
				volume./data: "bind:/srv/old:/data:rslave" => ""
				volume./gone: "bind:/srv/gone:/gone" => ""`},
		{name: "a bare recipe, unchanged", svc: &config.Service{Image: "app:1"}, live: other(), hash: applied, want: `
				capAdd: "SYS_ADMIN" => ""
				capDrop: "CHOWN" => ""
				cpuset: "2" => ""
				devices: "/dev/b:/dev/b:rwm" => ""
				extraHosts: "db:10.0.0.8" => ""
				gpus: "1" => ""
				groupAdd: "30" => ""
				health_test: "CMD false" => ""
				networkMode: "stack_front" => ""
				port.443/tcp: "443->443" => ""
				port.80/tcp: "0.0.0.0:9090->80" => ""
				restart: "always" => ""
				user: "0" => ""`},
		{name: "no hash on the container", svc: &config.Service{Image: "app:1"}, live: other(), want: `
				capAdd: "SYS_ADMIN" => ""
				capDrop: "CHOWN" => ""
				cpuset: "2" => ""
				devices: "/dev/b:/dev/b:rwm" => ""
				extraHosts: "db:10.0.0.8" => ""
				gpus: "1" => ""
				groupAdd: "30" => ""
				health_test: "CMD false" => ""
				network.stack: "" => "attached"
				network.stack_front: "attached aliases=old" => ""
				network.stray: "attached" => ""
				networkMode: "stack_front" => ""
				port.443/tcp: "443->443" => ""
				port.80/tcp: "0.0.0.0:9090->80" => ""
				restart: "always" => ""
				user: "0" => ""`},
		{name: "nothing", svc: &config.Service{Image: "app:1"}, live: plain(), hash: applied, localID: id("a")},
		{name: "the tag moved", svc: &config.Service{Image: "app:1"}, live: plain(), hash: applied, localID: id("b"), want: `
				image_id: "aaaaaaaaaaaa" => "bbbbbbbbbbbb"`},
		{name: "a pinned image", svc: &config.Service{Image: "app:2", PinnedImage: id("b")}, live: plain(), hash: applied, localID: id("b"), want: `
				image_id: "aaaaaaaaaaaa" => "bbbbbbbbbbbb"`},
		{name: "created from an ID", svc: &config.Service{Image: "app:2"}, live: plain(), hash: applied, localID: id("a"),
			change: func(l *orchestrator.LiveConfig) { l.Image = l.ImageID }},
		{name: "created from an ID, edited", svc: &config.Service{Image: "app:2"}, live: plain(), hash: "old", localID: id("a"),
			change: func(l *orchestrator.LiveConfig) { l.Image = l.ImageID }, want: `
				config_hash: "old" => "applied"
				image: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" => "app:2"`},
		{name: "network mode", svc: &config.Service{Image: "app:1", NetworkMode: "host"}, live: plain(), hash: applied,
			change: func(l *orchestrator.LiveConfig) { l.NetworkMode = "bridge" }, want: `
				networkMode: "bridge" => "host"`},
		{name: "network owner", svc: &config.Service{Image: "app:1", NetworkOwner: "vpn", NamespaceID: "new"}, live: plain(), hash: applied,
			change: func(l *orchestrator.LiveConfig) { l.NetworkMode = "container:old" }, want: `
				networkOwner: "container:old" => "vpn"`},
		{name: "Podman's capabilities", svc: &config.Service{Image: "app:1", CapAdd: []string{"NET_ADMIN"}, CapDrop: []string{"CHOWN"}}, live: plain(), hash: applied,
			change: func(l *orchestrator.LiveConfig) {
				l.CapDropKnown, l.CapSets = true, &orchestrator.CapabilitySets{Bounding: []string{"CHOWN", "SYS_TIME"}, Default: []string{"CHOWN", "KILL"}}
			}, want: `
				capAdd: "SYS_TIME" => "NET_ADMIN"
				capDrop: "KILL" => "CHOWN"`},
		{name: "unlimited processes", svc: &config.Service{Image: "app:1", PidsLimit: ptr(-1)}, live: plain(), hash: applied},
		{name: "secret references", svc: secretService, live: plain(), hash: "old", target: "lab", secrets: []config.ResolvedSecret{secret},
			change: func(l *orchestrator.LiveConfig) {
				l.SystemLabels[orchestrator.SecretEnabledLabel] = "true"
				l.Volumes = []config.VolumeMount{{Type: "bind", Source: "/private/old", Target: "/data"}}
			}, want: `
				secret.db: "previous" => "r2"
				secret_mounts: "previous" => "checked configuration"
				secret_references: "previous" => "changed"
				volume./data: "previous mount" => "configured mount"`},
		{name: "secret files", svc: secretService, live: plain(), hash: "old", target: config.SecretFileTarget, secrets: []config.ResolvedSecret{secret},
			change: func(l *orchestrator.LiveConfig) {
				l.SystemLabels[orchestrator.SecretFilesLabel] = "true"
				l.Volumes = []config.VolumeMount{secretMount, {Type: "bind", Source: "/srv/new", Target: "/data"}}
			}, want: `
				secret_files: "previous" => "changed"`},
		{name: "secret files taken out", svc: &config.Service{Image: "app:1"}, live: plain(), hash: "old",
			change: func(l *orchestrator.LiveConfig) {
				l.SystemLabels[orchestrator.SecretFilesLabel] = "true"
				l.Volumes = []config.VolumeMount{secretMount}
			}, want: `
				secret_mounts: "previous" => "checked configuration"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hash, err := config.SecretServiceConfigHash("stack", "app", tc.svc, tc.target, tc.secrets)
			if err != nil {
				t.Fatal(err)
			}
			tc.live.SystemLabels = map[string]string{}
			switch tc.hash {
			case "":
			case applied:
				tc.live.SystemLabels["dill.config-hash"] = hash
			default:
				tc.live.SystemLabels["dill.config-hash"] = tc.hash
			}
			if tc.change != nil {
				tc.change(tc.live)
			}
			diffs, err := diffConfigsChecked("app", tc.svc, tc.live, tc.localID, "stack", tc.target, tc.secrets)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range diffs {
				got = append(got, fmt.Sprintf("%s: %q => %q", d.Field, d.Before, strings.Replace(d.After, hash, applied, 1)))
			}
			var want []string
			for _, line := range strings.Split(strings.TrimSpace(tc.want), "\n") {
				if line = strings.TrimLeft(line, "\t"); line != "" {
					want = append(want, line)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
