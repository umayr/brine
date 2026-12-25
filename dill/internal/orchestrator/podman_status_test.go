package orchestrator

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/containers/podman/v5/libpod/define"
)

func TestPodmanStatusReadsAsDockers(t *testing.T) {
	ago := time.Now().Add(-3*time.Hour - time.Minute)
	health := func(s string) *define.HealthCheckResults { return &define.HealthCheckResults{Status: s} }
	for want, s := range map[string]*define.InspectContainerState{
		"Up 3 hours":                    {Status: "running", StartedAt: ago},
		"Up 3 hours (healthy)":          {Status: "running", StartedAt: ago, Health: health("healthy")},
		"Up 3 hours (health: starting)": {Status: "running", StartedAt: ago, Health: health("starting")},
		"Up 3 hours (Paused)":           {Status: "paused", StartedAt: ago},
		"Exited (137) 3 hours ago":      {Status: "exited", ExitCode: 137, FinishedAt: ago},
		"Created":                       {Status: "created"},
		"stopping":                      {Status: "stopping"},
		"":                              nil,
	} {
		if got := podmanStatusText(s); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestPodmanLogsKeepTheirOrder(t *testing.T) {
	var body bytes.Buffer
	var want strings.Builder
	for i := range 200 {
		line := strings.Repeat("x", i%7) + "\n"
		header := make([]byte, 8)
		header[0] = byte(1 + i%2) // stdout, then stderr
		binary.BigEndian.PutUint32(header[4:], uint32(len(line)))
		body.Write(header)
		body.WriteString(line)
		want.WriteString(line)
	}
	engine := guardrailAdapter(t, "podman", contextTransport(func(r *http.Request) (*http.Response, error) {
		return contextResponse(r, 200, body.String()), nil
	}))
	var got bytes.Buffer
	if err := engine.Logs(t.Context(), "web", LogOptions{}, &got); err != nil || got.String() != want.String() {
		t.Fatalf("%v: the lines are not in order", err)
	}
}
