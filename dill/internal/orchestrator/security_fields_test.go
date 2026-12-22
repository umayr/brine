package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func securityService() *config.Service {
	return &config.Service{Image: "busybox", CapDrop: []string{"ALL", "NET_RAW"}, CapAdd: []string{"NET_BIND_SERVICE"}, NoNewPrivileges: true}
}

func TestDockerSecurityFieldCreateRequest(t *testing.T) {
	body, _ := captureCreate(t, "docker", securityService())
	host := body["HostConfig"].(map[string]any)
	// The Docker SDK sends every capability but ALL with the CAP_ prefix.
	if !reflect.DeepEqual(host["CapDrop"], []any{"ALL", "CAP_NET_RAW"}) || !reflect.DeepEqual(host["CapAdd"], []any{"CAP_NET_BIND_SERVICE"}) {
		t.Errorf("caps = %v / %v", host["CapDrop"], host["CapAdd"])
	}
	if !reflect.DeepEqual(host["SecurityOpt"], []any{"no-new-privileges"}) {
		t.Errorf("SecurityOpt = %v", host["SecurityOpt"])
	}
	if host["PidMode"] != "" && host["PidMode"] != nil {
		t.Errorf("PidMode = %v", host["PidMode"])
	}
}

// Plan compares the inspected names with the configured ones, so both spellings
// an engine can report must read back without the prefix: CAP_ from containers
// this SDK created, bare names from earlier Dill releases.
func TestDockerCapabilitiesReadBackAsConfigured(t *testing.T) {
	for _, prefix := range []string{"CAP_", ""} {
		host := `{"CapAdd":["` + prefix + `NET_BIND_SERVICE"],"CapDrop":["ALL","` + prefix + `NET_RAW"]}`
		engine := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
			return contextResponse(r, http.StatusOK, `{"Id":"id","Name":"/app","Config":{},"State":{},"NetworkSettings":{},"HostConfig":`+host+`}`), nil
		}))
		live, err := engine.InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(live.CapAdd, []string{"NET_BIND_SERVICE"}) || !reflect.DeepEqual(live.CapDrop, []string{"ALL", "NET_RAW"}) {
			t.Errorf("prefix %q: caps = %v / %v", prefix, live.CapDrop, live.CapAdd)
		}
	}
}

func TestPodmanSecurityFieldCreateRequest(t *testing.T) {
	body, _ := captureCreate(t, "podman", securityService())
	if !reflect.DeepEqual(body["cap_drop"], []any{"ALL", "NET_RAW"}) || body["no_new_privileges"] != true {
		t.Errorf("cap_drop=%v no_new_privileges=%v", body["cap_drop"], body["no_new_privileges"])
	}
	if ns, _ := body["pidns"].(map[string]any); ns["nsmode"] != nil && ns["nsmode"] != "" {
		t.Errorf("pidns = %v", body["pidns"])
	}
}

// Host PID namespaces are privileged; the create request is only reachable once authorized.
func TestHostPidModeCreateRequest(t *testing.T) {
	svc := &config.Service{Image: "busybox", PidMode: "host"}
	for _, adapter := range []string{"docker", "podman"} {
		var body map[string]any
		engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/containers/create") {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				return contextResponse(r, http.StatusCreated, `{"Id":"created-container-id"}`), nil
			}
			return contextResponse(r, http.StatusNoContent, ""), nil
		}))
		ctx := context.WithValue(context.Background(), privilegedKey{}, engine)
		if _, err := engine.StartService(ctx, "app", svc, "stack"); err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		switch adapter {
		case "docker":
			if got := body["HostConfig"].(map[string]any)["PidMode"]; got != "host" {
				t.Errorf("docker PidMode = %v", got)
			}
		default:
			if ns, _ := body["pidns"].(map[string]any); ns["nsmode"] != "host" {
				t.Errorf("podman pidns = %v", body["pidns"])
			}
		}
	}
}

func TestUnsetSecurityFieldsSendNothing(t *testing.T) {
	svc := &config.Service{Image: "busybox"}
	docker, _ := captureCreate(t, "docker", svc)
	host := docker["HostConfig"].(map[string]any)
	count := func(v any) int { s, _ := v.([]any); return len(s) }
	if count(host["CapDrop"]) != 0 || count(host["SecurityOpt"]) != 0 || (host["PidMode"] != "" && host["PidMode"] != nil) {
		t.Errorf("docker sent security fields: %v", host)
	}
	podman, _ := captureCreate(t, "podman", svc)
	for _, key := range []string{"cap_drop", "no_new_privileges"} {
		if v, ok := podman[key]; ok && v != nil && v != false {
			t.Errorf("podman sent %s = %v", key, v)
		}
	}
	if ns, _ := podman["pidns"].(map[string]any); ns["nsmode"] == "host" {
		t.Errorf("podman sent host pidns")
	}
}

func TestSecurityFieldInspect(t *testing.T) {
	for _, secOpt := range []string{`["no-new-privileges"]`, `["no-new-privileges:true"]`, `["no-new-privileges=true"]`} {
		dockerContainer := `{"Id":"cid","Image":"sha256:img","Name":"/app","Config":{"Image":"busybox"},"NetworkSettings":{},
		  "HostConfig":{"CapAdd":["CAP_CHOWN"],"CapDrop":["CAP_NET_RAW","ALL"],"SecurityOpt":` + secOpt + `,"PidMode":"host"}}`
		engine := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/images/") {
				return contextResponse(r, 200, `{"Id":"sha256:img","Os":"linux","Architecture":"amd64"}`), nil
			}
			return contextResponse(r, 200, dockerContainer), nil
		}))
		live, err := engine.InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(live.CapAdd, []string{"CHOWN"}) || !reflect.DeepEqual(live.CapDrop, []string{"ALL", "NET_RAW"}) || !live.CapDropKnown || !live.NoNewPrivileges || live.PIDMode != "host" {
			t.Errorf("docker %s: %+v", secOpt, live)
		}
	}
	podmanContainer := `{"Id":"cid","Image":"img","ImageName":"busybox","Name":"app","Config":{"Image":"busybox"},"NetworkSettings":{},
	  "HostConfig":{"SecurityOpt":["no-new-privileges"],"PidMode":"host"}}`
	podman := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"img","Os":"linux","Architecture":"amd64"}`), nil
		}
		return contextResponse(r, 200, podmanContainer), nil
	}))
	live, err := podman.InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if !live.NoNewPrivileges || live.PIDMode != "host" {
		t.Errorf("podman: %+v", live)
	}
	// Absent or other options are not no-new-privileges.
	if parseNoNewPrivileges([]string{"seccomp=unconfined", "no-new-privileges:false"}) || parseNoNewPrivileges(nil) {
		t.Error("parseNoNewPrivileges accepted a non-enabling option")
	}
}

func TestDisposableAndBrokerRejectSecurityFields(t *testing.T) {
	for _, svc := range []*config.Service{{CapDrop: []string{"ALL"}}, {NoNewPrivileges: true}, {PidMode: "host"}} {
		svc.Image, svc.PullPolicy = "synthetic", "never"
		if err := ValidateDisposableConfig(&config.DillConfig{Services: map[string]*config.Service{"app": svc}}); err == nil {
			t.Errorf("disposable accepted %+v", svc)
		}
		if err := validateBrokerService(svc); err == nil {
			t.Errorf("broker accepted %+v", svc)
		}
	}
}

func TestJobSecurityFieldCreateRequest(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, adapter := range []string{"docker", "podman"} {
		for _, secure := range []bool{true, false} {
			var body map[string]any
			engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/containers/create"):
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					return contextResponse(r, http.StatusCreated, `{"Id":"`+id+`"}`), nil
				case strings.Contains(r.URL.Path, "/images/"):
					return contextResponse(r, 200, `{"Id":"sha256:img","Os":"linux","Architecture":"amd64"}`), nil
				}
				return contextResponse(r, http.StatusNoContent, ""), nil
			})).(JobEngine)
			spec := JobSpec{Name: "job", Image: "busybox", Command: []string{"true"}}
			if secure {
				spec.CapDrop, spec.NoNewPrivileges = []string{"ALL"}, true
			}
			if _, err := engine.CreateJob(context.Background(), spec); err != nil {
				t.Fatalf("%s: %v", adapter, err)
			}
			var drop []any
			var nnp bool
			if adapter == "docker" {
				host := body["HostConfig"].(map[string]any)
				drop, _ = host["CapDrop"].([]any)
				opts, _ := host["SecurityOpt"].([]any)
				nnp = len(opts) == 1 && opts[0] == "no-new-privileges"
			} else {
				drop, _ = body["cap_drop"].([]any)
				nnp = body["no_new_privileges"] == true
			}
			if secure != (len(drop) == 1 && drop[0] == "ALL") || secure != nnp {
				t.Errorf("%s secure=%v: capDrop=%v noNewPrivileges=%v", adapter, secure, drop, nnp)
			}
		}
	}
}

func TestPodmanInspectNormalizesCapAdd(t *testing.T) {
	podman := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"img","Os":"linux","Architecture":"amd64"}`), nil
		}
		return contextResponse(r, 200, `{"Id":"cid","Image":"img","ImageName":"busybox","Name":"app","Config":{"Image":"busybox"},"NetworkSettings":{},"HostConfig":{"CapAdd":["CAP_NET_ADMIN"]}}`), nil
	}))
	live, err := podman.InspectConfig(context.Background(), "app")
	if err != nil || !reflect.DeepEqual(live.CapAdd, []string{"NET_ADMIN"}) {
		t.Fatalf("CapAdd = %v, %v", live.CapAdd, err)
	}
}

// "drop one default" and "drop ALL and add" are trimmed Podman inspect output
// from TestDillCapabilityHostDrift in CI; the others follow Podman's source.
func TestPodmanInspectCapabilitySets(t *testing.T) {
	defaults := []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL", "NET_BIND_SERVICE", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT"}
	for name, tc := range map[string]struct {
		fields   string
		bounding []string // nil with unknown false means everything was dropped
		unknown  bool
	}{
		"drop one default": {
			fields:   `"BoundingCaps":["CAP_DAC_OVERRIDE","CAP_FOWNER","CAP_FSETID","CAP_KILL","CAP_NET_BIND_SERVICE","CAP_SETFCAP","CAP_SETGID","CAP_SETPCAP","CAP_SETUID","CAP_SYS_CHROOT"],"HostConfig":{"CapAdd":[],"CapDrop":["CAP_CHOWN"]}`,
			bounding: defaults[1:],
		},
		"drop ALL and add": {
			fields:   `"BoundingCaps":["CAP_CHOWN","CAP_NET_ADMIN"],"HostConfig":{"CapAdd":["CAP_NET_ADMIN"],"CapDrop":["CAP_DAC_OVERRIDE","CAP_FOWNER","CAP_FSETID","CAP_KILL","CAP_NET_BIND_SERVICE","CAP_SETFCAP","CAP_SETGID","CAP_SETPCAP","CAP_SETUID","CAP_SYS_CHROOT"]}`,
			bounding: []string{"CHOWN", "NET_ADMIN"},
		},
		"drop ALL": {
			fields: `"BoundingCaps":null,"HostConfig":{"CapAdd":[],"CapDrop":["CAP_CHOWN","CAP_DAC_OVERRIDE","CAP_FOWNER","CAP_FSETID","CAP_KILL","CAP_NET_BIND_SERVICE","CAP_SETFCAP","CAP_SETGID","CAP_SETPCAP","CAP_SETUID","CAP_SYS_CHROOT"]}`,
		},
		"privileged": {fields: `"BoundingCaps":["CAP_CHOWN"],"HostConfig":{"Privileged":true,"CapAdd":[],"CapDrop":[]}`, unknown: true},
		"image capability label": {
			fields:  `"BoundingCaps":["CAP_CHOWN"],"Config":{"Labels":{"io.containers.capabilities":"CHOWN"}},"HostConfig":{"CapAdd":[],"CapDrop":["CAP_KILL"]}`,
			unknown: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"Id":"cid","Image":"img","ImageName":"busybox","Name":"app","NetworkSettings":{},`
			if !strings.Contains(tc.fields, `"Config"`) {
				body += `"Config":{"Image":"busybox"},`
			}
			engine := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "/images/") {
					return contextResponse(r, 200, `{"Id":"img","Os":"linux","Architecture":"amd64"}`), nil
				}
				return contextResponse(r, 200, body+tc.fields+`}`), nil
			}))
			live, err := engine.InspectConfig(context.Background(), "app")
			if err != nil {
				t.Fatal(err)
			}
			if tc.unknown {
				if live.CapSets != nil || live.CapDrop != nil || live.CapDropKnown {
					t.Fatalf("want unknown, got %+v %v %v", live.CapSets, live.CapDrop, live.CapDropKnown)
				}
				return
			}
			if !live.CapDropKnown || live.CapSets == nil || !slices.Equal(live.CapSets.Bounding, tc.bounding) || !slices.Equal(live.CapSets.Default, defaults) {
				t.Fatalf("CapSets = %+v, CapDropKnown = %v", live.CapSets, live.CapDropKnown)
			}
		})
	}
}
