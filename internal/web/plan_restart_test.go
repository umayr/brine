package web

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
)

func TestPlanDiffListsRestartAsItsOwnKind(t *testing.T) {
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../dill/testdata/brine-restart-only-plan-not-a-dill-golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var result dill.PlanResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := ts.partials["plan-diff"].Execute(&buf, &result); err != nil {
		t.Fatal(err)
	}
	body := buf.String()
	for _, want := range []string{"1 change<", "~1 restart", `data-lucide="rotate-cw"`, "dependency db replacement"} {
		if !strings.Contains(body, want) {
			t.Errorf("plan is missing %q", want)
		}
	}
	for _, unwanted := range []string{"No changes", ">recreate", " recreate<", " create<"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("restart-only plan shows %q", unwanted)
		}
	}
}
