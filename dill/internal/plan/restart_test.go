package plan

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestDiffRestartRetries(t *testing.T) {
	for _, tc := range []struct {
		want, live    int
		before, after string
	}{
		{0, 0, "", ""},
		{3, 3, "", ""},
		{5, 3, "on-failure:3", "on-failure:5"},
		{3, 0, "on-failure", "on-failure:3"},
		{0, 3, "on-failure:3", "on-failure"},
	} {
		svc := &config.Service{Image: "busybox", Restart: "on-failure", RestartRetries: &tc.want}
		live := &orchestrator.LiveConfig{Image: "busybox", RestartPolicy: "on-failure", RestartRetries: tc.live}
		diffs, err := diffConfigs("app", svc, live, "", "test")
		if err != nil {
			t.Fatal(err)
		}
		var got FieldDiff
		for _, d := range diffs {
			if d.Field == "restart" {
				got = d
			}
		}
		if got.Before != tc.before || got.After != tc.after {
			t.Errorf("want %d live %d: diff = %+v", tc.want, tc.live, got)
		}
	}
}

func TestDiffHealthTest(t *testing.T) {
	inherited := []string{"CMD-SHELL", "true"}
	for _, tc := range []struct {
		name     string
		declared string // engine test list, empty for none declared
		live     []string
		image    []string
		want     bool // health_test drift
	}{
		{"inherited from image", "", inherited, inherited, false},
		{"no check at all", "", nil, nil, false},
		{"added on the host", "", []string{"CMD", "x"}, inherited, true},
		{"added, image has none", "", inherited, nil, true},
		{"image unknown", "", inherited, nil, true},
		{"declared matches", `["CMD-SHELL","true"]`, inherited, inherited, false},
		{"declared differs from live", `["CMD","y"]`, inherited, inherited, true},
		{"declared NoTest, live inherited", `["NONE"]`, inherited, inherited, true},
		{"declared NoTest, live NONE", `["NONE"]`, []string{"NONE"}, inherited, false},
	} {
		svc := &config.Service{Image: "busybox"}
		if tc.declared != "" {
			svc.HealthCheck = &config.HealthCheck{Test: []byte(tc.declared)}
		}
		live := &orchestrator.LiveConfig{Image: "busybox", HealthTest: tc.live, ImageHealthTest: tc.image}
		diffs, err := diffConfigs("app", svc, live, "", "test")
		if err != nil {
			t.Fatal(err)
		}
		got := false
		for _, d := range diffs {
			got = got || d.Field == "health_test"
		}
		if got != tc.want {
			t.Errorf("%s: health_test drift = %v, want %v", tc.name, got, tc.want)
		}
	}
}
