package config

import (
	"os/exec"
	"strings"
	"testing"
)

func TestRestartRetriesActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	for body, want := range map[string]int{
		`restart = "on-failure"`:                     0,
		`restart = "on-failure"; restartRetries = 0`: 0,
		`restart = "on-failure"; restartRetries = 3`: 3,
		`restartRetries = 3; restart = "on-failure"`: 3,
		`restart = "unless-stopped"`:                 0,
	} {
		svc, err := pklService(t, strings.ReplaceAll(body, "; ", "\n"))
		if err != nil {
			t.Errorf("%s: %v", body, err)
		} else if svc.RetryLimit() != want {
			t.Errorf("%s: retries = %d, want %d", body, svc.RetryLimit(), want)
		}
	}
	for _, body := range []string{
		`restart = "on-failure"; restartRetries = -1`,
		`restart = "on-failure"; restartRetries = 1.5`,
		`restart = "on-failure"; restartRetries = "3"`,
		`restart = "always"; restartRetries = 3`,
		`restart = "unless-stopped"; restartRetries = 0`,
		`restartRetries = 3`,
		`restart = "on-failure:3"`,
	} {
		_, err := pklService(t, strings.ReplaceAll(body, "; ", "\n"))
		if err == nil || !strings.Contains(err.Error(), "restart") {
			t.Errorf("%s: err = %v", body, err)
		}
	}
}

// Configurations that did not come through Pkl get the same checks.
func TestValidateRestartRetries(t *testing.T) {
	t.Parallel()
	n := func(v int) *int { return &v }
	for _, svc := range []Service{{Restart: "on-failure"}, {Restart: "on-failure", RestartRetries: n(0)}, {Restart: "on-failure", RestartRetries: n(3)}} {
		if err := ValidateServiceFields(&svc); err != nil {
			t.Errorf("%+v: %v", svc, err)
		}
	}
	for want, svc := range map[string]Service{
		"between 0 and":                     {Restart: "on-failure", RestartRetries: n(-1)},
		`requires restart = "on-failure"`:   {Restart: "always", RestartRetries: n(3)},
		`restartRetries requires restart =`: {RestartRetries: n(0)},
	} {
		if err := ValidateServiceFields(&svc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: err = %v, want %q", svc, err, want)
		}
	}
}

func TestRestartRetriesHash(t *testing.T) {
	t.Parallel()
	hash := func(retries *int) string {
		h, err := ServiceConfigHash("app", "web", &Service{Image: "nginx", Restart: "on-failure", RestartRetries: retries})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	n := func(v int) *int { return &v }
	if hash(nil) != hash(n(0)) {
		t.Error("unlimited has two hashes")
	}
	if hash(nil) == hash(n(3)) || hash(n(3)) == hash(n(5)) {
		t.Error("retry count does not change the hash")
	}
}
