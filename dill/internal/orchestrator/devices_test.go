package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestDevicesAndGPUsCreateRequest(t *testing.T) {
	devices := []config.Device{{HostPath: "/dev/dri"}, {HostPath: "/dev/fuse", ContainerPath: "/dev/f", Permissions: "rw"}}
	for name, tc := range map[string]struct {
		svc            config.Service
		docker, podman string
	}{
		"none": {config.Service{}, `{"Devices":[],"DeviceRequests":null}`, `null`},
		"devices": {config.Service{Devices: devices},
			`{"Devices":[{"PathOnHost":"/dev/dri","PathInContainer":"/dev/dri","CgroupPermissions":"rwm"},{"PathOnHost":"/dev/fuse","PathInContainer":"/dev/f","CgroupPermissions":"rw"}],"DeviceRequests":null}`,
			`["/dev/dri:/dev/dri:rwm","/dev/fuse:/dev/f:rw"]`},
		"all": {config.Service{GPUs: &config.GPUs{Count: config.AllGPUs}},
			`{"Devices":[],"DeviceRequests":[{"Driver":"","Count":-1,"DeviceIDs":null,"Capabilities":[["gpu"]],"Options":null}]}`,
			`["nvidia.com/gpu=all"]`},
		"two": {config.Service{GPUs: &config.GPUs{Count: 2}},
			`{"Devices":[],"DeviceRequests":[{"Driver":"","Count":2,"DeviceIDs":null,"Capabilities":[["gpu"]],"Options":null}]}`,
			`["nvidia.com/gpu=0","nvidia.com/gpu=1"]`},
		"named beside a device": {config.Service{Devices: devices[:1], GPUs: &config.GPUs{IDs: []string{"1:0", "GPU-3a23c669"}}},
			`{"Devices":[{"PathOnHost":"/dev/dri","PathInContainer":"/dev/dri","CgroupPermissions":"rwm"}],"DeviceRequests":[{"Driver":"","Count":0,"DeviceIDs":["1:0","GPU-3a23c669"],"Capabilities":[["gpu"]],"Options":null}]}`,
			`["/dev/dri:/dev/dri:rwm","nvidia.com/gpu=1:0","nvidia.com/gpu=GPU-3a23c669"]`},
	} {
		t.Run(name, func(t *testing.T) {
			tc.svc.Image = "busybox"
			same := func(got any, want string) {
				t.Helper()
				var expected any
				if err := json.Unmarshal([]byte(want), &expected); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, expected) {
					out, _ := json.Marshal(got)
					t.Errorf("got  %s\nwant %s", out, want)
				}
			}
			body, _ := captureCreate(t, "docker", &tc.svc)
			host := body["HostConfig"].(map[string]any)
			same(map[string]any{"Devices": host["Devices"], "DeviceRequests": host["DeviceRequests"]}, tc.docker)

			body, _ = captureCreate(t, "podman", &tc.svc)
			var paths any
			if sent, ok := body["devices"].([]any); ok {
				list := []any{}
				for _, d := range sent {
					list = append(list, d.(map[string]any)["path"])
				}
				paths = list
			}
			same(paths, tc.podman)
		})
	}
}

func TestDockerDevicesReadBackAsConfigured(t *testing.T) {
	read := func(host string) *LiveConfig {
		t.Helper()
		engine := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
			return contextResponse(r, http.StatusOK, `{"Id":"id","Name":"/app","Config":{},"State":{},"NetworkSettings":{},"HostConfig":`+host+`}`), nil
		}))
		live, err := engine.InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatal(err)
		}
		return live
	}
	live := read(`{"Devices":[{"PathOnHost":"/dev/fuse","PathInContainer":"/dev/f","CgroupPermissions":"rw"}],"DeviceRequests":[{"Driver":"","Count":0,"DeviceIDs":["1","0"],"Capabilities":[["gpu"]],"Options":{}}]}`)
	if !live.DevicesKnown || !reflect.DeepEqual(live.Devices, []string{"/dev/fuse:/dev/f:rw"}) || live.GPUs != "device=0,1" {
		t.Errorf("%+v %q", live.Devices, live.GPUs)
	}
	for request, want := range map[string]string{
		`{"Count":-1,"Capabilities":[["gpu"]]}`:                   "all",
		`{"Driver":"nvidia","Count":2,"Capabilities":[["gpu"]]}`:  "2",
		`{"Count":-1,"Capabilities":[["gpu","video"]]}`:           `all driver="" capabilities=[[gpu video]] options=map[]`,
		`{"Driver":"other","Count":1,"Capabilities":[["other"]]}`: `1 driver="other" capabilities=[[other]] options=map[]`,
	} {
		if got := read(`{"DeviceRequests":[` + request + `]}`).GPUs; got != want {
			t.Errorf("%s: %q", request, got)
		}
	}
}

// A probe finds out whether the engine can give the devices without running
// anything of the image, and leaves nothing.
func TestProbeTriesDevices(t *testing.T) {
	const absent = `exec: "/dill-no-such-program": stat /dill-no-such-program: no such file or directory`
	const rlimit = "runc create failed: unable to start container process: error during container init: error setting rlimits for ready process: error setting rlimit type 8: operation not permitted"
	gpus := &config.GPUs{Count: config.AllGPUs}
	device := []config.Device{{HostPath: "/dev/absent"}}
	limits := map[string]config.Ulimit{"memlock": {Soft: -1, Hard: -1}}
	for name, tc := range map[string]struct {
		adapter, answer string
		svc             config.Service
		tried           int
		want            string // in the error; empty for none
	}{
		"docker, nothing to try": {adapter: "docker"},
		"docker, a device":       {"docker", absent, config.Service{Devices: device}, 1, ""},
		"docker, no device": {"docker", `error gathering device information while adding custom device "/dev/absent": no such file or directory`,
			config.Service{Devices: device, GPUs: gpus}, 1, "rejected devices[0].hostPath (not found by the engine)"},
		"docker, a device at another path in an LXC": {"docker", "runc create failed: unable to start container process: error during container init: configuring container /dev: error creating device nodes: mount src=/dev/other, dst=/rootfs/dev/other, flags=MS_BIND: no such file or directory",
			config.Service{Devices: []config.Device{{HostPath: "/dev/absent", ContainerPath: "/dev/other"}}}, 1, "rejected devices[0].containerPath (inside an LXC a device keeps the path it has on the host)"},
		"docker, a GPU": {"docker", absent, config.Service{GPUs: gpus}, 1, ""},
		"docker, no GPU": {"docker", `could not select device driver "" with capabilities: [[gpu]]`, config.Service{GPUs: gpus}, 1,
			`cannot give it the GPUs it asks for: could not select device driver "" with capabilities: [[gpu]]. The host needs`},
		"docker, a ulimit":          {"docker", absent, config.Service{Ulimits: limits}, 1, ""},
		"docker, a ulimit too high": {"docker", rlimit, config.Service{Ulimits: limits, GPUs: gpus}, 1, "rejected ulimits (the host does not let it raise them so far)"},
		"podman, a ulimit":          {"podman", absent, config.Service{Ulimits: limits}, 1, ""},
		"podman, a ulimit too high": {"podman", rlimit, config.Service{Ulimits: limits}, 1, "rejected ulimits (the host does not let it raise them so far)"},
		"podman, a device":          {"podman", absent, config.Service{Devices: device}, 1, ""},
		"podman, a device at another path in an LXC": {"podman", "crun: mount `/dev/other` to `/dev/other`: No such file or directory: OCI runtime attempted to invoke a command that was not found",
			config.Service{Devices: []config.Device{{HostPath: "/dev/absent", ContainerPath: "/dev/other"}}}, 1, "rejected devices[0].containerPath (inside an LXC a device keeps the path it has on the host)"},
		"docker, a sysctl": {"docker", absent, config.Service{Sysctls: map[string]string{"kernel.shmmax": "1"}}, 1, ""},
		"podman, a sysctl it may not set": {"podman", "crun: open `/proc/sys/kernel/shmmax`: Read-only file system: OCI runtime error", config.Service{Sysctls: map[string]string{"kernel.shmmax": "1"}}, 1,
			"rejected sysctls (the host does not let it set them)"},
		"podman, a sysctl of its network": {adapter: "podman", svc: config.Service{Sysctls: map[string]string{"net.core.somaxconn": "1"}}},
		"podman, a GPU":                   {"podman", absent, config.Service{GPUs: gpus}, 1, ""},
		"podman, no GPU": {"podman", "setting up CDI devices: unresolvable CDI devices nvidia.com/gpu=all", config.Service{GPUs: gpus}, 1,
			"cannot give it the GPUs it asks for: setting up CDI devices: unresolvable CDI devices nvidia.com/gpu=all. The host needs"},
	} {
		t.Run(name, func(t *testing.T) {
			tried := 0
			made, removed := map[string]bool{}, map[string]bool{}
			engine := guardrailAdapterRaw(t, tc.adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
				switch last := path.Base(r.URL.Path); {
				case last == "create":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					id := r.URL.Query().Get("name")
					if tc.adapter == "podman" {
						id = body["name"].(string)
					}
					made[id] = true
					return contextResponse(r, http.StatusCreated, `{"Id":"`+id+`"}`), nil
				case r.Method == http.MethodPost && (last == "start" || last == "init"):
					tried++
					message, _ := json.Marshal(tc.answer)
					response := contextResponse(r, http.StatusInternalServerError, `{"message":`+string(message)+`,"cause":`+string(message)+`,"response":500}`)
					response.Header.Set("Content-Type", "application/json")
					return response, nil
				case r.Method == http.MethodDelete:
					removed[last] = true
					return contextResponse(r, http.StatusOK, `[]`), nil
				}
				return contextResponse(r, http.StatusNoContent, ""), nil
			}))
			tc.svc.Image = "busybox"
			err := engine.ProbeService(context.Background(), "app", &tc.svc, "stack", StartOptions{})
			if tried != tc.tried || len(made) != tc.tried+1 || !reflect.DeepEqual(made, removed) {
				t.Errorf("tried %d, made %v, removed %v", tried, made, removed)
			}
			var rejected *ProbeError
			if tc.want == "" && err != nil || tc.want != "" && (!errors.As(err, &rejected) || !strings.Contains(err.Error(), tc.want) || !strings.HasSuffix(err.Error(), "nothing was stopped or removed")) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestRootlessPodmanRefusesNarrowerDevices(t *testing.T) {
	for _, tc := range []struct {
		rootless, perms string
		refused         bool
	}{{"true", "r", true}, {"true", "w", true}, {"true", "rw", false}, {"true", "", false}, {"false", "r", false}} {
		engine := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
			return contextResponse(r, http.StatusOK, `{"host":{"security":{"rootless":`+tc.rootless+`}}}`), nil
		})).(*PodmanEngine)
		err := engine.CheckDevices(context.Background(), "app", []config.Device{{HostPath: "/dev/sda", Permissions: tc.perms}})
		var lacking *CapabilityError
		if errors.As(err, &lacking) != tc.refused || err != nil && lacking.Limits[0].ID != LimitDevices {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
