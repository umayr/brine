package orchestrator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

func TestPodmanHealth(t *testing.T) {
	seconds := func(raw string) *json.RawMessage {
		value := json.RawMessage(`{"value":` + raw + `,"unit":"s"}`)
		return &value
	}
	test := json.RawMessage(`["CMD","true"]`)
	retries := 1
	// What is left out has Docker's defaults: Podman takes a zero as it is.
	got := podmanHealth(&config.HealthCheck{Test: test})
	if got == nil || got.Interval != 30*time.Second || got.Timeout != 30*time.Second || got.Retries != 3 || got.StartPeriod != 0 {
		t.Error("defaults:", got)
	}
	got = podmanHealth(&config.HealthCheck{Test: test, Interval: seconds("1"), Timeout: seconds("2"), StartPeriod: seconds("4"), Retries: &retries})
	if got == nil || got.Interval != time.Second || got.Timeout != 2*time.Second || got.Retries != 1 || got.StartPeriod != 4*time.Second || len(got.Test) != 2 {
		t.Error("declared:", got)
	}
}
