package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func propagationService() *config.Service {
	return &config.Service{Image: "busybox", Hostname: "Web-1.lan", BaseDir: "/b", Mounts: []json.RawMessage{
		json.RawMessage(`{"type":"bind","source":"/","target":"/host","readOnly":true,"propagation":"rslave"}`),
		json.RawMessage(`{"type":"bind","source":"/srv","target":"/srv"}`),
		json.RawMessage(`{"type":"bind","source":"/srv/app","target":"/app","readOnly":true,"propagation":"rslave","relabel":"shared"}`),
		json.RawMessage(`{"type":"bind","source":"/srv/own","target":"/own","relabel":"private"}`),
	}}
}

func TestDockerPropagationHostnameCreateRequest(t *testing.T) {
	body, _ := captureCreate(t, "docker", propagationService())
	if body["Hostname"] != "web-1.lan" {
		t.Errorf("Hostname = %v", body["Hostname"])
	}
	mounts := body["HostConfig"].(map[string]any)["Mounts"].([]any)
	first, second := mounts[0].(map[string]any), mounts[1].(map[string]any)
	if opts, _ := first["BindOptions"].(map[string]any); opts["Propagation"] != "rslave" || first["ReadOnly"] != true {
		t.Errorf("rslave mount = %v", first)
	}
	if _, ok := second["BindOptions"]; ok {
		t.Errorf("unset propagation sent BindOptions: %v", second)
	}
	if binds := body["HostConfig"].(map[string]any)["Binds"]; len(mounts) != 2 || !reflect.DeepEqual(binds, []any{"/srv/app:/app:ro,rslave,z", "/srv/own:/own:Z"}) {
		t.Errorf("relabelled binds = %v, mounts = %v", binds, mounts)
	}
}

func TestPodmanPropagationHostnameCreateRequest(t *testing.T) {
	body, _ := captureCreate(t, "podman", propagationService())
	if body["hostname"] != "web-1.lan" {
		t.Errorf("hostname = %v", body["hostname"])
	}
	mounts := body["mounts"].([]any)
	byDest := map[string][]any{}
	for _, m := range mounts {
		m := m.(map[string]any)
		opts, _ := m["options"].([]any)
		byDest[m["destination"].(string)] = opts
	}
	if got := byDest["/host"]; !reflect.DeepEqual(got, []any{"ro", "rslave"}) {
		t.Errorf("/host options = %v", got)
	}
	if !reflect.DeepEqual(byDest["/app"], []any{"ro", "rslave", "z"}) || !reflect.DeepEqual(byDest["/own"], []any{"Z"}) {
		t.Errorf("relabelled mounts = %v", byDest)
	}
	for _, o := range byDest["/srv"] {
		if strings.Contains(o.(string), "private") || strings.Contains(o.(string), "slave") || strings.Contains(o.(string), "shared") {
			t.Errorf("unset propagation sent %v", byDest["/srv"])
		}
	}
}

func TestUnsetHostnameSendsNothing(t *testing.T) {
	svc := &config.Service{Image: "busybox"}
	if body, _ := captureCreate(t, "docker", svc); body["Hostname"] != "" && body["Hostname"] != nil {
		t.Errorf("docker Hostname = %v", body["Hostname"])
	}
	if body, _ := captureCreate(t, "podman", svc); body["hostname"] != "" && body["hostname"] != nil {
		t.Errorf("podman hostname = %v", body["hostname"])
	}
}

func TestPropagationHostnameInspect(t *testing.T) {
	mounts := `"Mounts":[{"Type":"bind","Source":"/","Destination":"/host","Mode":"ro","RW":false,"Propagation":"rslave"},
	  {"Type":"bind","Source":"/srv","Destination":"/srv","RW":true,"Propagation":"rprivate"},
	  {"Type":"bind","Source":"/srv/own","Destination":"/own","Mode":"Z","RW":true,"Propagation":"rprivate"},
	  {"Type":"volume","Name":"v","Source":"/var/lib/x","Destination":"/v","RW":true,"Propagation":""}]`
	docker := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"sha256:img","Os":"linux","Architecture":"amd64"}`), nil
		}
		return contextResponse(r, 200, `{"Id":"cid","Image":"sha256:img","Name":"/app","Config":{"Image":"busybox","Hostname":"web-1.lan"},"NetworkSettings":{},"HostConfig":{},`+mounts+`}`), nil
	}))
	podman := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"img","Os":"linux","Architecture":"amd64"}`), nil
		}
		return contextResponse(r, 200, `{"Id":"cid","Image":"img","ImageName":"busybox","Name":"app","Config":{"Image":"busybox","Hostname":"web-1.lan"},"NetworkSettings":{},"HostConfig":{},`+mounts+`}`), nil
	}))
	for name, engine := range map[string]Engine{"docker": docker, "podman": podman} {
		live, err := engine.InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if live.Hostname != "web-1.lan" {
			t.Errorf("%s hostname = %q", name, live.Hostname)
		}
		got := map[string]string{}
		for _, v := range live.Volumes {
			got[v.Target] = v.Propagation + v.Relabel
		}
		own := "rprivate"
		if live.RelabelKnown {
			own += "private"
		}
		if live.RelabelKnown != (name == "docker") || !reflect.DeepEqual(got, map[string]string{"/host": "rslave", "/srv": "rprivate", "/own": own, "/v": ""}) {
			t.Errorf("%s propagation = %v", name, got)
		}
	}
}

func TestPropagationRejectedIsExplicit(t *testing.T) {
	vols := []config.VolumeMount{{Type: "bind", Source: "/", Target: "/host", Propagation: "rslave"}}
	engineErr := errors.New("path / is mounted on / but it is not a shared or slave mount")
	err := propagationRejected("app", vols, engineErr)
	if err == nil || !errors.Is(err, engineErr) || !strings.Contains(err.Error(), `bind propagation "rslave"`) || !strings.Contains(err.Error(), "shared mount") {
		t.Fatalf("got %v", err)
	}
	// Unrelated failures and default propagation pass through unchanged.
	other := errors.New("no such image")
	if got := propagationRejected("app", vols, other); got != other {
		t.Errorf("unrelated error rewritten: %v", got)
	}
	if got := propagationRejected("app", []config.VolumeMount{{Type: "bind", Target: "/b"}}, engineErr); got != engineErr {
		t.Errorf("default propagation rewritten: %v", got)
	}
	if propagationRejected("app", vols, nil) != nil {
		t.Error("nil error rewritten")
	}
}
