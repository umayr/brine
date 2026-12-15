package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
)

// Wire-contract tests against faked engine endpoints; the integration suite
// covers runtime behavior.

func restartService(retries int) *config.Service {
	svc := &config.Service{Image: "busybox", Restart: "on-failure"}
	if retries >= 0 {
		svc.RestartRetries = &retries
	}
	return svc
}

func TestRestartRetriesCreateRequest(t *testing.T) {
	// -1 stands for an omitted count, which sends the same as 0.
	for _, retries := range []int{-1, 0, 3} {
		want := float64(max(retries, 0))
		docker, _ := captureCreate(t, "docker", restartService(retries))
		policy := docker["HostConfig"].(map[string]any)["RestartPolicy"].(map[string]any)
		if policy["Name"] != "on-failure" || policy["MaximumRetryCount"] != want {
			t.Errorf("docker retries=%d: RestartPolicy = %v", retries, policy)
		}
		podman, _ := captureCreate(t, "podman", restartService(retries))
		got, sent := podman["restart_tries"]
		if podman["restart_policy"] != "on-failure" || (retries > 0 && got != want) || (retries <= 0 && sent) {
			t.Errorf("podman retries=%d: restart_policy=%v restart_tries=%v", retries, podman["restart_policy"], got)
		}
	}
}

func restartEngine(t *testing.T, adapter, body string) Engine {
	t.Helper()
	return guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/containers/app/json") {
			return contextResponse(r, http.StatusOK, body), nil
		}
		return contextResponse(r, http.StatusNotFound, `{"message":"no such"}`), nil
	}))
}

func TestInspectConfigReadsRestartRetries(t *testing.T) {
	body := `{"Id":"abc","Name":"app","Config":{},"State":{},"NetworkSettings":{},"HostConfig":{"RestartPolicy":{"Name":"on-failure","MaximumRetryCount":3}}}`
	for _, adapter := range []string{"docker", "podman"} {
		live, err := restartEngine(t, adapter, body).InspectConfig(context.Background(), "app")
		if err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		if live.RestartPolicy != "on-failure" || live.RestartRetries != 3 {
			t.Errorf("%s: policy=%q retries=%d", adapter, live.RestartPolicy, live.RestartRetries)
		}
	}
}

// A container started with NoTest has no health state.
func TestIsReadyWithNoTest(t *testing.T) {
	svc := &config.Service{HealthCheck: &config.HealthCheck{Test: json.RawMessage(`["NONE"]`)}}
	for _, adapter := range []string{"docker", "podman"} {
		engine := restartEngine(t, adapter, `{"Id":"abc","HostConfig":{},"State":{"Running":true}}`)
		ready, err := engine.IsReady(context.Background(), "app", svc.HasHealthCheck())
		if !ready || err != nil {
			t.Errorf("%s: ready=%v err=%v", adapter, ready, err)
		}
	}
}

// Readiness does not wait through the retry budget, including while the engine
// reports a container that is between restarts as running.
func TestIsReadyFailsFastOnRestart(t *testing.T) {
	for name, state := range map[string]string{
		"exited":     `{"Running":false,"ExitCode":1}`,
		"restarting": `{"Running":true,"Restarting":true,"ExitCode":1}`,
	} {
		for _, adapter := range []string{"docker", "podman"} {
			engine := restartEngine(t, adapter, `{"Id":"abc","RestartCount":1,"HostConfig":{},"State":`+state+`}`)
			ready, err := engine.IsReady(context.Background(), "app", false)
			if ready || !errors.Is(err, ErrConditionFailed) {
				t.Errorf("%s %s: ready=%v err=%v", adapter, name, ready, err)
			}
		}
	}
}

// InspectConfig reports the check of the image the container was created from,
// so a caller can tell an inherited check from a declared one.
func TestInspectConfigReadsImageHealthTest(t *testing.T) {
	container := `{"Id":"abc","Name":"app","Image":"sha256:img","Config":{"Healthcheck":{"Test":["CMD-SHELL","true"]}},"State":{},"NetworkSettings":{},"HostConfig":{}}`
	for _, adapter := range []string{"docker", "podman"} {
		for name, image := range map[string]string{
			"image check":    `{"Id":"sha256:img","Config":{"Healthcheck":{"Test":["CMD-SHELL","true"]}},"HealthCheck":{"Test":["CMD-SHELL","true"]}}`,
			"no image check": `{"Id":"sha256:img","Config":{}}`,
			"image missing":  "",
		} {
			engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/containers/app/json"):
					return contextResponse(r, http.StatusOK, container), nil
				case strings.HasSuffix(r.URL.Path, "/images/sha256:img/json") && image != "":
					return contextResponse(r, http.StatusOK, image), nil
				}
				return contextResponse(r, http.StatusNotFound, `{"message":"no such image","cause":"no such image","response":404}`), nil
			}))
			live, err := engine.InspectConfig(context.Background(), "app")
			if err != nil {
				t.Fatalf("%s %s: %v", adapter, name, err)
			}
			want := ""
			if name == "image check" {
				want = "CMD-SHELL true"
			}
			if got := strings.Join(live.ImageHealthTest, " "); got != want || strings.Join(live.HealthTest, " ") != "CMD-SHELL true" {
				t.Errorf("%s %s: image=%q container=%q", adapter, name, got, live.HealthTest)
			}
		}
	}
}

// Podman reports its init binary as the entrypoint of an init container, and
// the ports of the network owner on a container that shares its namespace.
func TestPodmanInspectConfigHidesInitAndSharedPorts(t *testing.T) {
	container := `{"Id":"abc","Name":"app","Image":"sha256:img","Config":{"Entrypoint":["/run/podman-init","--","sh","-c"],"Cmd":["true"]},"State":{},` +
		`"NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"8080"}]}},"HostConfig":{"Init":true,"NetworkMode":"container:owner"}}`
	engine := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/containers/app/json") {
			return contextResponse(r, http.StatusOK, container), nil
		}
		return contextResponse(r, http.StatusNotFound, `{"message":"no such image","cause":"no such image","response":404}`), nil
	}))
	live, err := engine.InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(live.Entrypoint, " "); got != "sh -c" || len(live.Ports) != 0 {
		t.Errorf("entrypoint=%q ports=%v", got, live.Ports)
	}
}
