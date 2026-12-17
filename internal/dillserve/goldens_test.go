package dillserve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A dill serve endpoint answering with a dill.operation result, as health or
// status, must be refused.
func TestGoldenOperationResultsRefusedFromDillServe(t *testing.T) {
	paths, err := filepath.Glob("../dill/testdata/dill-0.24.0/operation/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Expected json.RawMessage `json:"expected"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(path, err)
		}
		if fixture.Expected != nil {
			raw = fixture.Expected
		}
		for _, answers := range [][2]string{{string(raw), goodStatus}, {goodHealth, string(raw)}} {
			socket, calls := server(t, answers[0], answers[1])
			c, err := NewLocal(Target{socket, "demo", "docker"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Status(context.Background()); err == nil || calls.Load() == 0 {
				t.Error(filepath.Base(path), "accepted or never read", err)
			}
			c.Close()
		}
	}
}

// Every dill serve reply Dill publishes, including its errors.
func TestGoldenServe(t *testing.T) {
	ctx := context.Background()
	paths, err := filepath.Glob("../dill/testdata/dill-0.24.0/serve/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", err)
	}
	files := map[string]string{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(path)] = string(raw)
	}
	status := func(health, body string) (Status, error) {
		socket, _ := server(t, health, body)
		c, err := NewLocal(Target{socket, "demo", "docker"})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		return c.Status(ctx)
	}
	stage := func(code int, body string) (string, error) {
		return StageRequest(ctx, "http://agent", []byte("{}"), func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
	}
	for name, body := range files {
		switch {
		case name == "health.json", name == "health-staging.json":
			if _, err := status(body, files["status.json"]); err != nil {
				t.Error(name, err)
			}
		case name == "status.json":
			if got, err := status(files["health.json"], body); err != nil || len(got.Containers) != 2 {
				t.Error(name, len(got.Containers), err)
			}
		case name == "snapshot-staged-201.json":
			if id, err := stage(http.StatusCreated, body); err != nil || id != strings.Repeat("1", 32) {
				t.Error(name, id, err)
			}
		case name == "snapshot-manifest.json":
			if m, err := ParseCatalog(ctx, strings.Repeat("1", 32), []byte(body)); err != nil || len(m.Files()) != 1 {
				t.Error(name, err)
			}
		case strings.HasPrefix(name, "error-"):
			code, err := strconv.Atoi(name[len(name)-len("000.json") : len(name)-len(".json")])
			if err != nil {
				t.Fatal(name, err)
			}
			if id, err := stage(code, body); err == nil || id != "" {
				t.Error(name, "accepted as staged")
			}
			if _, err := status(files["health.json"], body); err == nil {
				t.Error(name, "accepted as status")
			}
		default:
			t.Error(name, "has no contract: decode it here or say why Brine does not")
		}
	}
}
