package prepared

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

var pinned = "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64)

func fixtureConfig() *config.DillConfig {
	return &config.DillConfig{Name: "stack", Engine: "docker", Services: map[string]*config.Service{
		"web": {Image: pinned, PullPolicy: "never", Restart: "no", BaseDir: "/fixture/private", Secrets: []config.SecretGrant{}},
		"api": {Image: pinned, PullPolicy: "never", Environment: map[string]string{}},
	}}
}

func TestProjectUpdateInputDetachesAndSorts(t *testing.T) {
	c := fixtureConfig()
	got, err := ProjectUpdateInput(c, "stack")
	want := UpdateInput{Stack: "stack", Services: []ServiceInput{{"api", "stack_api", pinned}, {"web", "stack_web", pinned}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected typed projection: %+v, %v", got, err)
	}
	c.Services["api"].Image = "other"
	delete(c.Services, "web")
	if !reflect.DeepEqual(got, want) {
		t.Fatal("projection retained mutable configuration")
	}
}

func TestProjectUpdateInputDeniesUnsupportedFeatures(t *testing.T) {
	for name, change := range map[string]func(*config.DillConfig){
		"wrong engine":     func(c *config.DillConfig) { c.Engine = "podman" },
		"other stack":      func(c *config.DillConfig) { c.Name = "different" },
		"jobs":             func(c *config.DillConfig) { c.Jobs = map[string]*config.Job{"test": nil} },
		"secrets":          func(c *config.DillConfig) { c.Secrets = []config.SecretRequirement{{Name: "fixture"}} },
		"declared volumes": func(c *config.DillConfig) { c.Volumes = map[string]config.VolumeDeclaration{"data": {}} },
		"mount": func(c *config.DillConfig) {
			c.Services["api"].Mounts = []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/fixture/source","target":"/mnt"}`)}
		},
		"env": func(c *config.DillConfig) {
			c.Services["api"].Environment = map[string]string{"TOKEN": "synthetic-sentinel"}
		},
		"command":    func(c *config.DillConfig) { c.Services["api"].Command = []string{"synthetic-sentinel"} },
		"dependency": func(c *config.DillConfig) { c.Services["api"].DependsOn = []string{"web"} },
		"ports": func(c *config.DillConfig) {
			c.Services["api"].Ports = []json.RawMessage{json.RawMessage(`{"target":80,"published":80}`)}
		},
		"privileged":          func(c *config.DillConfig) { c.Services["api"].Privileged = true },
		"tag":                 func(c *config.DillConfig) { c.Services["api"].Image = "docker.io/library/alpine:3.22" },
		"noncanonical digest": func(c *config.DillConfig) { c.Services["api"].Image = strings.TrimPrefix(pinned, "docker.io/library/") },
		"pull missing":        func(c *config.DillConfig) { c.Services["api"].PullPolicy = "missing" },
		"name override":       func(c *config.DillConfig) { c.Services["api"].ContainerName = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			c := fixtureConfig()
			change(c)
			got, err := ProjectUpdateInput(c, "stack")
			if !errors.Is(err, ErrUnsupported) || got.Stack != "" || got.Services != nil {
				t.Fatal("unsupported input produced candidate material")
			}
			if strings.Contains(err.Error(), "synthetic-sentinel") {
				t.Fatal("diagnostic reflected rejected input")
			}
		})
	}
}
