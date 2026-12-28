package plan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestSecretFileDiffs(t *testing.T) {
	const path = "/run/dill/secrets/app/db"
	svc := &config.Service{Image: "image", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0400}}}
	refs := func(revision string) []config.ResolvedSecret {
		return []config.ResolvedSecret{{Name: "db", Source: "file", Revision: revision, Target: "/run/secrets/db", Mode: 0400, HostPath: path}}
	}
	hash, err := config.SecretServiceConfigHash("app", "web", svc, config.SecretFileTarget, refs("fone"))
	if err != nil {
		t.Fatal(err)
	}
	live := func() *orchestrator.LiveConfig {
		return &orchestrator.LiveConfig{
			Image: "image", MountsKnown: true,
			Volumes:      []config.VolumeMount{{Type: "bind", Source: path, Target: "/run/secrets/db", ReadOnly: true}},
			SystemLabels: map[string]string{"dill.config-hash": hash, orchestrator.SecretFilesLabel: "1"},
		}
	}
	fields := func(svc *config.Service, secrets []config.ResolvedSecret) string {
		t.Helper()
		diffs, err := diffConfigsChecked("web", svc, live(), "", "app", config.SecretFileTarget, secrets)
		if err != nil {
			t.Fatal(err)
		}
		rendered, _ := json.Marshal(diffs)
		for _, private := range []string{hash, "fone", "ftwo", path} {
			if strings.Contains(string(rendered), private) {
				t.Fatalf("rendered %q: %s", private, rendered)
			}
		}
		names := []string{}
		for _, d := range diffs {
			names = append(names, d.Field)
		}
		return strings.Join(names, ",")
	}
	if got := fields(svc, refs("fone")); got != "" {
		t.Fatal("unchanged:", got)
	}
	if got := fields(svc, refs("ftwo")); got != "secret_files" {
		t.Fatal("content change:", got)
	}
	// The last grant removed: still a recreate, and still no digest.
	if got := fields(&config.Service{Image: "image"}, nil); got != "secret_mounts" {
		t.Fatal("grant removed:", got)
	}
}

func TestSecretVariableDiffs(t *testing.T) {
	const path = "/run/dill/secrets/app/db"
	grants := func(variable string) (*config.Service, []config.ResolvedSecret) {
		return &config.Service{Image: "image", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0400, Variable: variable}}},
			[]config.ResolvedSecret{{Name: "db", Source: "file", Revision: "f1", Target: "/run/secrets/db", Mode: 0400, HostPath: path, Variable: variable}}
	}
	deployed := func(variable string) *orchestrator.LiveConfig {
		svc, refs := grants(variable)
		hash, err := config.SecretServiceConfigHash("app", "web", svc, config.SecretFileTarget, refs)
		if err != nil {
			t.Fatal(err)
		}
		live := &orchestrator.LiveConfig{
			Image: "image", MountsKnown: true,
			Volumes:      []config.VolumeMount{{Type: "bind", Source: path, Target: "/run/secrets/db", ReadOnly: true}},
			SystemLabels: map[string]string{"dill.config-hash": hash, orchestrator.SecretFilesLabel: "1"},
		}
		if variable != "" {
			live.SecretVariables = map[string]string{variable: "db"}
		}
		return live
	}
	for _, tc := range []struct{ before, after, want string }{
		{"PASSWORD", "PASSWORD", ""},
		{"", "PASSWORD", "variable.PASSWORD:>secret db"},
		{"PASSWORD", "", "variable.PASSWORD:secret db>"},
		{"OLD", "NEW", "variable.NEW:>secret db,variable.OLD:secret db>"},
	} {
		svc, refs := grants(tc.after)
		diffs, err := diffConfigsChecked("web", svc, deployed(tc.before), "", "app", config.SecretFileTarget, refs)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range diffs {
			got = append(got, d.Field+":"+d.Before+">"+d.After)
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("%q to %q: %v", tc.before, tc.after, got)
		}
	}
}
