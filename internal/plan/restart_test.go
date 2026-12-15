package plan

import (
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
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
