package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// These are wire-contract tests against faked engine endpoints, not evidence
// of runtime behavior; the integration suite covers that.

func processService() *config.Service {
	size, files, compress := int64(10<<20), 3, true
	return &config.Service{
		Image:                  "busybox",
		ReadOnlyRootFilesystem: true,
		GroupAdd:               []config.GroupID{"65532", "video"},
		Platform:               "linux/arm/v7",
		WorkingDir:             "/app",
		ExtraHosts:             []config.ExtraHost{{Hostname: "DB", Address: "10.0.0.1"}, {Hostname: "gw", Address: config.HostGateway}, {Hostname: "v6", Address: "0:0:0:0:0:0:0:1"}},
		Logging:                &config.Logging{Driver: "json-file", MaxSize: &size, MaxFile: &files, Compress: &compress},
		Mounts: []json.RawMessage{
			json.RawMessage(`{"type":"tmpfs","target":"/plain"}`),
			json.RawMessage(`{"type":"tmpfs","target":"/sized","size":67108864,"mode":1023}`),
			json.RawMessage(`{"type":"tmpfs","target":"/exec","size":1048576,"mode":1023,"noexec":false,"nosuid":false,"nodev":false}`),
			json.RawMessage(`{"type":"tmpfs","target":"/zero","mode":0}`),
		},
	}
}

func captureCreate(t *testing.T, adapter string, svc *config.Service) (body map[string]any, query string) {
	t.Helper()
	engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/containers/create") {
			query = r.URL.RawQuery
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			return contextResponse(r, http.StatusCreated, `{"Id":"created-container-id"}`), nil
		}
		return contextResponse(r, http.StatusNoContent, ""), nil
	}))
	if _, err := engine.StartService(context.Background(), "app", svc, "stack"); err != nil {
		t.Fatal(err)
	}
	if body == nil {
		t.Fatal("missing create request")
	}
	return body, query
}

func TestDockerProcessFieldCreateRequest(t *testing.T) {
	body, query := captureCreate(t, "docker", processService())
	if !strings.Contains(query, "platform=linux%2Farm%2Fv7") {
		t.Errorf("create query %q lacks the platform", query)
	}
	if body["WorkingDir"] != "/app" {
		t.Errorf("WorkingDir = %v", body["WorkingDir"])
	}
	host := body["HostConfig"].(map[string]any)
	if host["ReadonlyRootfs"] != true {
		t.Errorf("ReadonlyRootfs = %v", host["ReadonlyRootfs"])
	}
	if got := host["GroupAdd"]; !reflect.DeepEqual(got, []any{"65532", "video"}) {
		t.Errorf("GroupAdd = %v", got)
	}
	if got := host["ExtraHosts"]; !reflect.DeepEqual(got, []any{"db:10.0.0.1", "gw:host-gateway", "v6:::1"}) {
		t.Errorf("ExtraHosts = %v", got)
	}
	wantLog := map[string]any{"Type": "json-file", "Config": map[string]any{"max-size": "10485760", "max-file": "3", "compress": "true"}}
	if got := host["LogConfig"]; !reflect.DeepEqual(got, wantLog) {
		t.Errorf("LogConfig = %v", got)
	}
	// The mount API cannot clear the exec, suid and dev flags or express mode 0.
	wantTmpfs := map[string]any{"/exec": "exec,suid,dev,size=1048576,mode=1777", "/zero": "noexec,nosuid,nodev,mode=0"}
	if got := host["Tmpfs"]; !reflect.DeepEqual(got, wantTmpfs) {
		t.Errorf("Tmpfs = %v", got)
	}
	mounts := host["Mounts"].([]any)
	if len(mounts) != 2 {
		t.Fatalf("Mounts = %v", mounts)
	}
	sized := mounts[1].(map[string]any)
	opts := sized["TmpfsOptions"].(map[string]any)
	if sized["Type"] != "tmpfs" || sized["Target"] != "/sized" || opts["SizeBytes"] != float64(64<<20) || opts["Mode"] != float64(0o1777) {
		t.Errorf("sized tmpfs = %v", sized)
	}
	if plain := mounts[0].(map[string]any); plain["Target"] != "/plain" || plain["TmpfsOptions"] != nil {
		t.Errorf("plain tmpfs = %v", plain)
	}
}

func TestPodmanProcessFieldCreateRequest(t *testing.T) {
	body, _ := captureCreate(t, "podman", func() *config.Service {
		s := processService()
		s.Logging = &config.Logging{Driver: "json-file", MaxSize: s.Logging.MaxSize}
		return s
	}())
	if body["read_only_filesystem"] != true || body["work_dir"] != "/app" {
		t.Errorf("read_only_filesystem=%v work_dir=%v", body["read_only_filesystem"], body["work_dir"])
	}
	if !reflect.DeepEqual(body["groups"], []any{"65532", "video"}) {
		t.Errorf("groups = %v", body["groups"])
	}
	if !reflect.DeepEqual(body["hostadd"], []any{"db:10.0.0.1", "gw:host-gateway", "v6:::1"}) {
		t.Errorf("hostadd = %v", body["hostadd"])
	}
	if body["image_os"] != "linux" || body["image_arch"] != "arm" || body["image_variant"] != "v7" {
		t.Errorf("image platform = %v/%v/%v", body["image_os"], body["image_arch"], body["image_variant"])
	}
	wantLog := map[string]any{"driver": "json-file", "size": float64(10 << 20)}
	if !reflect.DeepEqual(body["log_configuration"], wantLog) {
		t.Errorf("log_configuration = %v", body["log_configuration"])
	}
	want := map[string][]any{
		"/plain": {"noexec", "nosuid", "nodev"},
		"/sized": {"noexec", "nosuid", "nodev", "size=67108864", "mode=1777"},
		"/exec":  {"exec", "suid", "dev", "size=1048576", "mode=1777"},
		"/zero":  {"noexec", "nosuid", "nodev", "mode=0"},
	}
	got := map[string][]any{}
	for _, m := range body["mounts"].([]any) {
		m := m.(map[string]any)
		if m["type"] != "tmpfs" {
			t.Errorf("mount %v is not tmpfs", m)
		}
		got[m["destination"].(string)], _ = m["options"].([]any)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tmpfs options = %v, want %v", got, want)
	}
}

func TestUnsetProcessFieldsSendNothing(t *testing.T) {
	svc := &config.Service{Image: "busybox", Mounts: []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/t"}`)}}
	docker, query := captureCreate(t, "docker", svc)
	host := docker["HostConfig"].(map[string]any)
	count := func(v any) int { s, _ := v.([]any); return len(s) }
	if strings.Contains(query, "platform") || docker["WorkingDir"] != "" || host["ReadonlyRootfs"] == true || count(host["GroupAdd"]) != 0 ||
		count(host["ExtraHosts"]) != 0 || host["Tmpfs"] != nil {
		t.Errorf("docker sent process fields: query=%q body=%v", query, docker)
	}
	if lc, _ := host["LogConfig"].(map[string]any); lc["Type"] != "" && lc["Type"] != nil {
		t.Errorf("docker sent a log driver: %v", lc)
	}
	podman, _ := captureCreate(t, "podman", svc)
	for _, key := range []string{"read_only_filesystem", "work_dir", "groups", "hostadd", "image_os", "image_arch", "image_variant", "log_configuration"} {
		if v, ok := podman[key]; ok && v != nil && v != "" && v != false {
			t.Errorf("podman sent %s = %v", key, v)
		}
	}
}

func TestPodmanRejectsUnsupportedLoggingBeforeRequest(t *testing.T) {
	size, files, compress := int64(1<<20), 2, true
	for name, tc := range map[string]struct {
		logging *config.Logging
		want    string
	}{
		"local driver": {&config.Logging{Driver: "local"}, `"local" log driver`},
		"maxFile":      {&config.Logging{Driver: "json-file", MaxSize: &size, MaxFile: &files}, "maxFile and compress"},
		"compress":     {&config.Logging{Driver: "json-file", MaxSize: &size, Compress: &compress}, "maxFile and compress"},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			engine := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
				called = true
				return contextResponse(r, 500, ""), nil
			}))
			svc := &config.Service{Image: "busybox", Logging: tc.logging}
			_, err := engine.StartService(context.Background(), "app", svc, "stack")
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "podman adapter") || called {
				t.Fatalf("err=%v request=%v", err, called)
			}
			if err := ValidateCapabilities("podman", map[string]*config.Service{"app": svc}); err == nil {
				t.Fatal("preflight accepted it")
			}
			if err := ValidateCapabilities("docker", map[string]*config.Service{"app": svc}); err != nil {
				t.Fatalf("docker preflight: %v", err)
			}
		})
	}
	for _, l := range []*config.Logging{{Driver: "json-file"}, {Driver: "json-file", MaxSize: &size}, {Driver: "journald"}, {Driver: "none"}} {
		if err := ValidateCapabilities("podman", map[string]*config.Service{"app": {Image: "x", Logging: l}}); err != nil {
			t.Errorf("podman rejected supported logging %+v: %v", l, err)
		}
	}
}

func TestLoggingCapabilities(t *testing.T) {
	d, _ := DiscoverCapabilities("docker")
	p, _ := DiscoverCapabilities("podman")
	if !reflect.DeepEqual(d.LogDrivers, []string{"json-file", "local", "journald", "none"}) || !d.LogRotation ||
		!reflect.DeepEqual(p.LogDrivers, []string{"json-file", "journald", "none"}) || p.LogRotation {
		t.Fatalf("docker=%+v podman=%+v", d, p)
	}
}

func TestDisposableAndBrokerRejectProcessFields(t *testing.T) {
	for _, svc := range []*config.Service{
		{ReadOnlyRootFilesystem: true}, {GroupAdd: []config.GroupID{"1"}}, {Platform: "linux/amd64"}, {WorkingDir: "/x"},
		{ExtraHosts: []config.ExtraHost{{Hostname: "a", Address: "::1"}}}, {Logging: &config.Logging{Driver: "none"}},
	} {
		svc.Image, svc.PullPolicy = "synthetic", "never"
		if err := ValidateDisposableConfig(&config.DillConfig{Services: map[string]*config.Service{"app": svc}}); err == nil {
			t.Errorf("disposable accepted %+v", svc)
		}
		if err := validateBrokerService(svc); err == nil {
			t.Errorf("broker accepted %+v", svc)
		}
	}
}

func TestPlatformImageLookups(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		t.Run(adapter, func(t *testing.T) {
			var queries []string
			image := `{"Id":"sha256:abc","ID":"sha256:abc","Os":"linux","Architecture":"amd64","Variant":"","RepoTags":["busybox:1"]}`
			engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/json") && strings.Contains(r.URL.Path, "images"):
					return contextResponse(r, 200, image), nil
				case strings.Contains(r.URL.Path, "images/create"), strings.Contains(r.URL.Path, "images/pull"):
					queries = append(queries, r.URL.RawQuery)
					return contextResponse(r, 200, `{"images":["sha256:abc"],"id":"sha256:abc"}`+"\n"), nil
				case strings.HasSuffix(r.URL.Path, "/exists"):
					return contextResponse(r, 204, ""), nil
				}
				return contextResponse(r, 404, `{"message":"no such"}`), nil
			}))
			ctx := context.Background()
			for _, tc := range []struct {
				platform string
				want     bool
			}{{"", true}, {"linux/amd64", true}, {"linux/arm64", false}} {
				ok, err := engine.ImageExists(WithPlatform(ctx, tc.platform), "busybox:1")
				if err != nil || ok != tc.want {
					t.Errorf("ImageExists(%q) = %v, %v; want %v", tc.platform, ok, err, tc.want)
				}
				id, err := engine.LocalImageID(WithPlatform(ctx, tc.platform), "busybox:1")
				if err != nil || (id != "") != tc.want {
					t.Errorf("LocalImageID(%q) = %q, %v; want present=%v", tc.platform, id, err, tc.want)
				}
			}
			if err := engine.PullImage(WithPlatform(ctx, "linux/arm/v7"), "busybox:1", &strings.Builder{}); err != nil {
				t.Fatal(err)
			}
			if len(queries) != 1 {
				t.Fatalf("pull requests = %v", queries)
			}
			if adapter == "docker" && !strings.Contains(queries[0], "platform=linux%2Farm%2Fv7") {
				t.Errorf("docker pull query %q", queries[0])
			}
			if adapter == "podman" && !(strings.Contains(queries[0], "os=linux") && strings.Contains(queries[0], "arch=arm&") && strings.Contains(queries[0], "variant=v7")) {
				t.Errorf("podman pull query %q", queries[0])
			}
		})
	}
}

func TestPlatformMatchesVariants(t *testing.T) {
	ctx := WithPlatform(context.Background(), "linux/arm/v7")
	for _, tc := range []struct {
		os, arch, variant string
		check, want       bool
	}{
		{"linux", "arm", "v7", true, true}, {"linux", "arm", "v6", true, false}, {"linux", "arm", "", true, false},
		{"linux", "arm", "", false, true}, {"linux", "arm64", "v8", true, false}, {"windows", "arm", "v7", true, false},
	} {
		if got := platformMatches(ctx, tc.os, tc.arch, tc.variant, tc.check); got != tc.want {
			t.Errorf("%+v = %v", tc, got)
		}
	}
	if !platformMatches(WithPlatform(context.Background(), "linux/arm64"), "linux", "arm64", "v8", true) {
		t.Error("arm64 variant v8 must match linux/arm64")
	}
	if !platformMatches(context.Background(), "anything", "x", "", true) {
		t.Error("no platform requested must match")
	}
}

func TestProcessFieldInspect(t *testing.T) {
	dockerContainer := `{"Id":"cid","Image":"sha256:img","Name":"/app","Config":{"Image":"busybox","WorkingDir":"/app"},
	  "NetworkSettings":{},
	  "HostConfig":{"ReadonlyRootfs":true,"GroupAdd":["65532","video"],"ExtraHosts":["db:10.0.0.1"],
	    "LogConfig":{"Type":"json-file","Config":{"max-size":"10485760","max-file":"3"}},
	    "Tmpfs":{"/exec":"exec,suid,dev,size=1m,mode=1777","/a":""},
	    "Mounts":[{"Type":"tmpfs","Target":"/sized","TmpfsOptions":{"SizeBytes":67108864,"Mode":1023}}]}}`
	image := `{"Id":"sha256:img","Os":"linux","Architecture":"arm","Variant":"v7"}`
	engine := guardrailAdapterRaw(t, "docker", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, image), nil
		}
		return contextResponse(r, 200, dockerContainer), nil
	}))
	live, err := engine.InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	mode := 0o1777
	want := []LiveTmpfs{
		{Target: "/a", Options: config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}},
		{Target: "/exec", Options: config.TmpfsOptions{Size: 1 << 20, Mode: &mode}},
		{Target: "/sized", Options: config.TmpfsOptions{Size: 64 << 20, Mode: &mode, NoExec: true, NoSuid: true, NoDev: true}},
	}
	if !live.ReadOnlyRootFS || !reflect.DeepEqual(live.GroupAdd, []string{"65532", "video"}) || live.Platform != "linux/arm/v7" || live.WorkingDir != "/app" ||
		!reflect.DeepEqual(live.ExtraHosts, []string{"db:10.0.0.1"}) || live.LogDriver != "json-file" || live.LogOptions["max-size"] != "10485760" || live.LogOptions["max-file"] != "3" ||
		!reflect.DeepEqual(live.Tmpfs, want) || !live.HasTmpfs {
		t.Fatalf("docker live = %+v", live)
	}

	podmanContainer := `{"Id":"cid","Image":"img","ImageName":"busybox","Name":"app","Config":{"Image":"busybox","WorkingDir":"/app"},"NetworkSettings":{},
	  "HostConfig":{"ReadonlyRootfs":true,"GroupAdd":["65532"],"ExtraHosts":["db:10.0.0.1"],
	    "LogConfig":{"Type":"json-file","Size":"10.49MB"},
	    "Tmpfs":{"/run":"rw,rprivate,nosuid,nodev,tmpcopyup,exec,size=67108864,mode=1777","/t":"rw,rprivate,noexec,nosuid,nodev,tmpcopyup"}}}`
	podman := guardrailAdapterRaw(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/images/") {
			return contextResponse(r, 200, `{"Id":"img","Os":"linux","Architecture":"arm64"}`), nil
		}
		return contextResponse(r, 200, podmanContainer), nil
	}))
	live, err = podman.InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	wantPodman := []LiveTmpfs{
		{Target: "/run", Options: config.TmpfsOptions{Size: 64 << 20, Mode: &mode, NoSuid: true, NoDev: true}},
		{Target: "/t", Options: config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}},
	}
	if !live.ReadOnlyRootFS || !reflect.DeepEqual(live.GroupAdd, []string{"65532"}) || live.Platform != "linux/arm64" || live.WorkingDir != "/app" ||
		!reflect.DeepEqual(live.ExtraHosts, []string{"db:10.0.0.1"}) || live.LogDriver != "json-file" || live.LogSizeText != "10.49MB" || !reflect.DeepEqual(live.Tmpfs, wantPodman) {
		t.Fatalf("podman live = %+v", live)
	}
}
