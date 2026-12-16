package web

import (
	"bytes"
	"strings"
	"testing"
)

func TestPlanDiffListsRestartAsItsOwnKind(t *testing.T) {
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := ts.partials["plan-diff"].Execute(&buf, goldenPlan(t)); err != nil {
		t.Fatal(err)
	}
	body := buf.String()
	for _, want := range []string{"5 changes<", "~1 restart", `data-icon="rotate-cw"`, "dependency db replacement"} {
		if !strings.Contains(body, want) {
			t.Errorf("plan is missing %q", want)
		}
	}
	for _, unwanted := range []string{"No changes"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("plan shows %q", unwanted)
		}
	}
}
