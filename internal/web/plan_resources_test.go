package web

import (
	"bytes"
	"encoding/json"
	"os"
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

func TestPlanDiffListsResourcesAndHooksInDillOrder(t *testing.T) {
	raw, err := os.ReadFile("../dill/testdata/brine-resources-hooks-plan-not-a-dill-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var result dill.PlanResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	body := renderPlanText(t, &result)
	at := 0
	for _, want := range []string{"3 changes", "create managed volume shop_data", "create managed internal network shop_backend", "create web", "hook beforeUp migrate: web"} {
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
