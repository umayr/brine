package dill

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestASettingTheConverterCannotTakeIsSaidAndLeftOut(t *testing.T) {
	compose := "services:\n  web:\n    image: web\n    ports: [\"80:80\", \"80:80\"]\n    labels:\n      dill.stack: other\n"
	out, err := convertDescription(&agentapi.DescribeProjectResponse{Compose: compose,
		Environment: map[string]*agentapi.ServiceEnvironment{"web": {Values: map[string]string{"A": "hidden"}}}}, "app", "docker")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Blockers) == 0 || out.Result.Values["A"] != "hidden" || strings.Contains(strings.Join(out.Blockers, " ")+string(out.Result.Pkl), "hidden") {
		t.Fatal(out.Blockers, string(out.Result.Pkl))
	}
}
