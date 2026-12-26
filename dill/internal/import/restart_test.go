package importer

import (
	"strings"
	"testing"
)

func TestConvertRestartRetries(t *testing.T) {
	for policy, want := range map[string][]string{
		"on-failure:3": {`restart = "on-failure"`, "restartRetries = 3\n"},
		"on-failure:0": {`restart = "on-failure"`, "restartRetries = 0\n"},
		"on-failure":   {`restart = "on-failure"`},
	} {
		out, err := Convert(t, strings.NewReader("services: {a: {image: nginx, restart: '"+policy+"'}}"), "dill.pkl")
		if err != nil {
			t.Fatalf("%s: %v", policy, err)
		}
		got := string(out)
		for _, line := range want {
			if !strings.Contains(got, line) {
				t.Errorf("%s: missing %q in\n%s", policy, line, got)
			}
		}
		if len(want) == 1 && strings.Contains(got, "restartRetries") {
			t.Errorf("%s: unexpected retry limit in\n%s", policy, got)
		}
	}
}
