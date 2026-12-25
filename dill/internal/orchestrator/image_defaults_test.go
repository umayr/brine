package orchestrator_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

// What an image can supply to a container. Both engines copy it into the
// container's own configuration, so a plan sees it beside what the recipe asked.
type imageConfig struct {
	User, WorkingDir, StopSignal string
	Entrypoint, Cmd, Env         []string
	Labels                       map[string]string
	Health                       []string
	Exposed, Volumes             []string
}

// fakeContainer is what the engine reports for the one container.
type fakeContainer struct {
	imageConfig
	Mounts []config.VolumeMount // of type volume (anonymous) or bind
}

// created is the container an engine makes from image for a recipe that asks
// for nothing the image supplies.
func created(image imageConfig) fakeContainer {
	c := fakeContainer{imageConfig: image}
	c.Env = append([]string{"PATH=/usr/bin"}, image.Env...)
	c.Labels = maps.Clone(image.Labels)
	for i, target := range image.Volumes {
		c.Mounts = append(c.Mounts, config.VolumeMount{Type: "volume", Source: fmt.Sprintf("anon%d", i), Target: target})
	}
	return c
}

const imageID = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// engineFor serves one container and its image over the wire of either engine.
func engineFor(t *testing.T, adapter string, image imageConfig, c fakeContainer) orchestrator.Engine {
	t.Helper()
	exposed := func(ports []string) map[string]any {
		out := map[string]any{}
		for _, p := range ports {
			out[p] = struct{}{}
		}
		return out
	}
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.43")
		w.Header().Set("Libpod-API-Version", "5.0.0")
		path := r.URL.Path
		mounts := []map[string]any{}
		for _, m := range c.Mounts {
			mounts = append(mounts, map[string]any{"Type": m.Type, "Name": m.Source, "Source": m.Source, "Destination": m.Target, "RW": !m.ReadOnly})
		}
		ports := map[string]any{}
		for _, p := range c.Exposed {
			ports[p] = nil
		}
		containerConfig := map[string]any{
			"Image": "app:1", "User": c.User, "WorkingDir": c.WorkingDir, "StopSignal": c.StopSignal,
			"Entrypoint": c.Entrypoint, "Cmd": c.Cmd, "Env": c.Env, "Labels": c.Labels, "ExposedPorts": exposed(c.Exposed),
		}
		switch {
		case strings.HasSuffix(path, "/_ping"):
		case strings.Contains(path, "/volumes/"):
			// An anonymous volume, as each engine marks one.
			reply(w, map[string]any{"Name": "anon", "Anonymous": true, "Labels": map[string]string{"com.docker.volume.anonymous": ""}})
		case strings.Contains(path, "/networks/"):
			reply(w, map[string]any{"Name": "stack", "Id": "n1", "Labels": map[string]string{"dill.managed": "true", "dill.stack": "stack"}})
		case strings.Contains(path, "/images/"):
			health := map[string]any(nil)
			if image.Health != nil {
				health = map[string]any{"Test": image.Health}
			}
			imageCfg := map[string]any{
				"User": image.User, "WorkingDir": image.WorkingDir, "StopSignal": image.StopSignal, "Entrypoint": image.Entrypoint,
				"Cmd": image.Cmd, "Env": image.Env, "Labels": image.Labels, "ExposedPorts": exposed(image.Exposed),
				"Volumes": exposed(image.Volumes), "Healthcheck": health,
			}
			if strings.Contains(path, "/libpod/") {
				reply(w, map[string]any{"Id": strings.TrimPrefix(imageID, "sha256:"), "Os": "linux", "Architecture": "amd64",
					"User": image.User, "HealthCheck": health, "Config": imageCfg})
				return
			}
			reply(w, map[string]any{"Id": imageID, "Os": "linux", "Architecture": "amd64", "Config": imageCfg})
		case strings.HasSuffix(path, "/containers/json"):
			reply(w, []map[string]any{{"Id": "c1", "Names": []string{"/" + containerName}, "Labels": c.Labels}})
		case strings.Contains(path, "/containers/"):
			health := map[string]any(nil)
			if c.Health != nil {
				health = map[string]any{"Test": c.Health}
			}
			containerConfig["Healthcheck"] = health
			if strings.Contains(path, "/libpod/") {
				argv := append(slices.Clone(c.Entrypoint), c.Cmd...)
				data := map[string]any{"Id": "c1", "Name": containerName, "ImageName": "app:1", "Image": strings.TrimPrefix(imageID, "sha256:"),
					"Config": containerConfig, "HostConfig": map[string]any{}, "Mounts": mounts,
					"NetworkSettings": map[string]any{"Ports": ports}}
				if len(argv) > 0 {
					data["Path"], data["Args"] = argv[0], argv[1:]
				}
				reply(w, data)
				return
			}
			reply(w, map[string]any{"Id": "c1", "Name": "/" + containerName, "Image": imageID, "Config": containerConfig,
				"HostConfig": map[string]any{}, "Mounts": mounts, "NetworkSettings": map[string]any{}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	var engine orchestrator.Engine
	var err error
	if address := "tcp://" + server.Listener.Addr().String(); adapter == "docker" {
		engine, err = orchestrator.NewDockerEngineAt(address)
	} else {
		engine, err = orchestrator.NewPodmanEngine(context.Background(), address)
	}
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

const containerName = "stack-app-1"

// drift plans svc against a container made from image, and returns the fields
// that differ. The container carries the labels Dill gives one made from svc.
func drift(t *testing.T, adapter string, svc *config.Service, image imageConfig, c fakeContainer, secrets ...config.ResolvedSecret) []string {
	t.Helper()
	var fields []string
	for _, d := range differences(t, adapter, svc, svc, image, c, secrets...) {
		fields = append(fields, d.Field)
	}
	return fields
}

// differences plans svc against a container that Dill made from the recipe was.
func differences(t *testing.T, adapter string, was, svc *config.Service, image imageConfig, c fakeContainer, secrets ...config.ResolvedSecret) []plan.FieldDiff {
	t.Helper()
	target := ""
	var files *config.SecretFiles
	if len(secrets) > 0 {
		target = config.SecretFileTarget
		files = &config.SecretFiles{Dir: "/secrets/stack", Mounts: map[string][]config.ResolvedSecret{"app": secrets}}
	}
	hash, err := config.SecretServiceConfigHash("stack", "app", was, target, secrets)
	if err != nil {
		t.Fatal(err)
	}
	// Changes made to the container win over the recipe's own labels.
	labels := maps.Clone(was.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, c.Labels)
	maps.Copy(labels, map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": "app", "dill.config-hash": hash})
	c.Labels = labels
	if len(secrets) > 0 {
		c.Labels[orchestrator.SecretFilesLabel] = "1"
	}
	cfg := &config.DillConfig{Services: map[string]*config.Service{"app": svc}, Files: files}
	p, err := plan.Compute(context.Background(), cfg, engineFor(t, adapter, image, c), "stack")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range p.Changes {
		if change.Service == "app" {
			return change.Diffs
		}
	}
	return nil
}

var suppliedByImage = map[string]imageConfig{
	"user":           {User: "hc"},
	"numeric user":   {User: "1000:1000"},
	"working folder": {WorkingDir: "/app"},
	"entrypoint":     {Entrypoint: []string{"/entrypoint.sh"}},
	"command":        {Cmd: []string{"serve"}},
	"labels":         {Labels: map[string]string{"org.opencontainers.image.title": "app"}},
	"health check":   {Health: []string{"CMD", "true"}},
	"environment":    {Env: []string{"APP_HOME=/app"}},
	"exposed ports":  {Exposed: []string{"80/tcp", "53/udp"}},
	"volumes":        {Volumes: []string{"/data"}},
	"stop signal":    {StopSignal: "SIGQUIT"},
}

// What the image supplies is not a change made outside: a recipe that asks for
// nothing is satisfied by the image's own values.
func TestImageDefaultsAreNotDrift(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for name, image := range suppliedByImage {
			t.Run(adapter+"/"+name, func(t *testing.T) {
				if got := drift(t, adapter, &config.Service{Image: "app:1"}, image, created(image)); len(got) != 0 {
					t.Fatalf("differs in %v", got)
				}
			})
		}
		// A recipe that publishes one of the image's ports, or mounts over one
		// of its volumes.
		image := imageConfig{Exposed: []string{"80/tcp", "81/tcp"}}
		t.Run(adapter+"/declared port", func(t *testing.T) {
			svc := &config.Service{Image: "app:1", Ports: []json.RawMessage{json.RawMessage(`{"target":80}`)}}
			if got := drift(t, adapter, svc, image, created(image)); len(got) != 0 {
				t.Fatalf("differs in %v", got)
			}
		})
		// A volume of the image that holds the secret files' folder.
		t.Run(adapter+"/volume above secrets", func(t *testing.T) {
			image := imageConfig{Volumes: []string{"/run"}}
			c := created(image)
			c.Mounts = append(c.Mounts, config.VolumeMount{Type: "bind", Source: "/secrets/stack/key", Target: "/run/secrets/key", ReadOnly: true})
			svc := &config.Service{Image: "app:1", Secrets: []config.SecretGrant{{Name: "key", Target: "/run/secrets/key", Mode: 0o400}}}
			key := config.ResolvedSecret{Name: "key", Source: "file", Target: "/run/secrets/key", HostPath: "/secrets/stack/key", Revision: "r1", Mode: 0o400}
			if got := drift(t, adapter, svc, image, c, key); len(got) != 0 {
				t.Fatalf("differs in %v", got)
			}
			// The same volume, added by someone else to an image without it.
			if got := drift(t, adapter, svc, imageConfig{}, c, key); !slices.Contains(got, "secret_mounts") {
				t.Fatalf("an added volume is not reported: %v", got)
			}
		})
	}
}

// What left the recipe is named, by what the container still has. What the image
// or the engine gave the container is not.
func TestRemovedSettingsAreNamed(t *testing.T) {
	image := imageConfig{Env: []string{"APP_HOME=/app", "MODE=image"}, Labels: map[string]string{"title": "app", "tier": "image"}, Volumes: []string{"/cache"}}
	was := &config.Service{
		Image:       "app:1",
		Environment: map[string]string{"TOKEN": "old-secret", "MODE": "recipe", "EMPTY": ""},
		Labels:      map[string]string{"team": "home", "tier": "recipe"},
		Mounts:      []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv/data","target":"/data"}`)},
	}
	for _, adapter := range []string{"docker", "podman"} {
		c := created(image)
		c.Env = []string{"APP_HOME=/app", "TOKEN=old-secret", "MODE=recipe", "EMPTY="}
		if adapter == "podman" {
			c.Env = append(c.Env, "PATH=/usr/bin", "container=podman", "TERM=xterm", "HOME=/root", "HOSTNAME=c1")
		}
		c.Labels = map[string]string{"title": "app", "team": "home", "tier": "recipe"}
		c.Mounts = append(c.Mounts, config.VolumeMount{Type: "bind", Source: "/srv/data", Target: "/data"})
		t.Run(adapter, func(t *testing.T) {
			got := map[string][2]string{}
			for _, d := range plan.Readable(differences(t, adapter, was, &config.Service{Image: "app:1"}, image, c)) {
				got[d.Field] = [2]string{d.Before, d.After}
			}
			want := map[string][2]string{
				"volume./data": {"bind:/srv/data:/data", ""},
				"env.TOKEN":    {"[redacted]", "[unset]"},
				"env.EMPTY":    {"[empty]", "[unset]"},
				"env.MODE":     {"[redacted]", "[redacted]"},
				"label.team":   {"home", ""},
				"label.tier":   {"recipe", "image"},
			}
			if !maps.Equal(got, want) {
				t.Fatalf("got  %v\nwant %v", got, want)
			}
		})
		// Beside secret files a mount is named, and its source stays hidden.
		t.Run(adapter+"/with secrets", func(t *testing.T) {
			c := c
			c.Mounts = append(slices.Clone(c.Mounts), config.VolumeMount{Type: "bind", Source: "/secrets/stack/key", Target: "/run/secrets/key", ReadOnly: true})
			key := config.ResolvedSecret{Name: "key", Source: "file", Target: "/run/secrets/key", HostPath: "/secrets/stack/key", Revision: "r1", Mode: 0o400}
			grant := []config.SecretGrant{{Name: "key", Target: "/run/secrets/key", Mode: 0o400}}
			before, after := *was, *was
			before.Secrets, after.Secrets, after.Mounts = grant, grant, nil
			diffs := differences(t, adapter, &before, &after, image, c, key)
			if !slices.Contains(diffs, plan.FieldDiff{Field: "volume./data", Before: "previous mount"}) {
				t.Fatalf("the removed mount is not named: %v", diffs)
			}
		})
	}
}

// A real change made outside still shows.
func TestChangesFromImageDefaultsAreDrift(t *testing.T) {
	image := imageConfig{User: "hc", Health: []string{"CMD", "true"}}
	for _, adapter := range []string{"docker", "podman"} {
		for name, tc := range map[string]struct {
			svc    config.Service
			change func(*fakeContainer)
			want   string
		}{
			"other user":      {change: func(c *fakeContainer) { c.User = "root" }, want: "user"},
			"recipe's user":   {svc: config.Service{User: "app"}, want: "user"},
			"other check":     {change: func(c *fakeContainer) { c.Health = []string{"CMD", "false"} }, want: "health_test"},
			"working folder":  {svc: config.Service{WorkingDir: "/srv"}, want: "workingDir"},
			"entrypoint":      {svc: config.Service{Entrypoint: []string{"/bin/app"}}, want: "entrypoint"},
			"command":         {svc: config.Service{Command: []string{"serve"}}, want: "command"},
			"recipe's label":  {svc: config.Service{Labels: map[string]string{"a": "b"}}, change: func(c *fakeContainer) { c.Labels = map[string]string{"a": "c"} }, want: "label.a"},
			"recipe's env":    {svc: config.Service{Environment: map[string]string{"A": "b"}}, want: "env.A"},
			"published port":  {svc: config.Service{Ports: []json.RawMessage{json.RawMessage(`{"target":80,"published":8080}`)}}, want: "port.80/tcp"},
			"recipe's volume": {svc: config.Service{Mounts: []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv/data","target":"/data"}`)}}, want: "volume./data"},
			"recipe's signal": {svc: config.Service{StopSignal: "SIGINT"}, want: "stopSignal"},
		} {
			t.Run(adapter+"/"+name, func(t *testing.T) {
				svc := tc.svc
				svc.Image = "app:1"
				c := created(image)
				if tc.change != nil {
					tc.change(&c)
				}
				if got := drift(t, adapter, &svc, image, c); !slices.Contains(got, tc.want) {
					t.Fatalf("want %s, differs in %v", tc.want, got)
				}
			})
		}
	}
}
