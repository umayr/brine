package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

func TestCapabilityRejections(t *testing.T) {
	cases := []struct {
		name     string
		svc      *config.Service
		rejected bool
	}{
		{"devices", &config.Service{Devices: []config.Device{{HostPath: "/dev/a", ContainerPath: "/dev/b", Permissions: "r"}}}, false},
		{"device with a colon", &config.Service{Devices: []config.Device{{HostPath: "/dev/serial/by-path/usb-0:1", ContainerPath: "/dev/b"}}}, true},
		{"namespace", &config.Service{NetworkMode: "container:other"}, true},
		{"host", &config.Service{NetworkMode: "host"}, false},
		{"none", &config.Service{NetworkMode: "none"}, false},
		{"unpublished", &config.Service{Ports: []json.RawMessage{json.RawMessage(`{"target":80}`)}}, true},
		{"published", &config.Service{Ports: []json.RawMessage{json.RawMessage(`{"target":80,"published":8080}`)}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCapabilities("podman", map[string]*config.Service{"app": tc.svc})
			if (err != nil) != tc.rejected {
				t.Fatalf("error %v", err)
			}
			if tc.rejected {
				// A nil connection would panic if StartService attempted an SDK operation.
				_, err = (&PodmanEngine{}).StartService(context.Background(), "app", tc.svc, "stack", StartOptions{})
				if err == nil || !strings.Contains(err.Error(), "app") {
					t.Fatalf("direct start error %v", err)
				}
			}
		})
	}
	a, _ := DiscoverCapabilities("podman")
	a.NetworkModes[0] = "changed"
	b, _ := DiscoverCapabilities("podman")
	if b.NetworkModes[0] != "host" {
		t.Fatal("mutable discovery snapshot")
	}
	if _, err := DiscoverCapabilities("unknown"); err == nil {
		t.Fatal("unknown engine accepted")
	}
}

func TestNormalizeLogSince(t *testing.T) {
	before := time.Now().Add(-time.Hour)
	value, err := normalizeLogSince("1h")
	if err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	if got.Before(before.Add(-time.Second)) || got.After(before.Add(time.Second)) {
		t.Fatalf("unexpected timestamp %s", got)
	}
	for input, want := range map[string]string{"": "", "0": "1970-01-01T00:00:00Z", "0.0": "1970-01-01T00:00:00Z", "0.000": "1970-01-01T00:00:00Z", "0.5": "1970-01-01T00:00:00.5Z", "1700000000": "2023-11-14T22:13:20Z", "2024-01-01T00:00:00Z": "2024-01-01T00:00:00Z"} {
		got, err := normalizeLogSince(input)
		if err != nil || got != want {
			t.Fatalf("%q: got %q, want %q: %v", input, got, want, err)
		}
	}
}
