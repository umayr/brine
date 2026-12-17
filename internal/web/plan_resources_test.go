package web

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
)

func renderPlanText(t *testing.T, result *dill.PlanResult) string {
	t.Helper()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := ts.partials["plan-diff"].Execute(&buf, result); err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(buf.String(), " ")
	return strings.Join(strings.Fields(text), " ")
}

// goldenPlan is Dill's own plan output with volumes, networks, hooks and a restart.
func goldenPlan(t *testing.T) *dill.PlanResult {
	t.Helper()
	paths, err := filepath.Glob("../dill/testdata/dill-*/cli/plan-changes.json")
	if err != nil || len(paths) != 1 {
		t.Fatal("no golden plan", err)
	}
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var result dill.PlanResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return &result
}

func TestPlanDiffListsResourcesAndHooksInDillOrder(t *testing.T) {
	body := renderPlanText(t, goldenPlan(t))
	at := 0
	for _, want := range []string{"5 changes", "create managed volume app_data", "reuse external network edge", "recreate db", "hook beforeUp migrate: db", "hook beforeUp seed: db"} {
		i := strings.Index(body[at:], want)
		if i < 0 {
			t.Fatalf("plan is missing %q in order: %s", want, body)
		}
		at += i + len(want)
	}
}

func TestPlanDiffVolumeOnlyPlanIsNotNoChanges(t *testing.T) {
	body := renderPlanText(t, &dill.PlanResult{
		Volumes: []dill.ResourceAction{{Name: "shop_data", Action: "create managed"}},
		Changes: []dill.PlanChange{},
	})
	if strings.Contains(body, "No changes") || !strings.Contains(body, "1 change ") || !strings.Contains(body, "create managed volume shop_data") {
		t.Fatalf("volume-only plan: %s", body)
	}
}

func TestPlanDiffMarksManualHooks(t *testing.T) {
	body := renderPlanText(t, goldenPlan(t))
	if !strings.Contains(body, "manual hook beforeUp seed: db Manual job: the deployment does not run it and needs an earlier successful dill job run.") {
		t.Fatalf("manual hook is not marked: %s", body)
	}
	if strings.Contains(body, "hook beforeUp migrate: db Manual") || strings.Count(body, "Manual job") != 1 {
		t.Fatalf("an ordinary hook was marked manual: %s", body)
	}
}
