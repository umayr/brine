package secretfiles

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// A secret granted to a job and to a service is one file, so the grants must
// agree. A job and a service that share a name keep their own mounts.
func TestJobGrantsShareTheServiceFile(t *testing.T) {
	grant := config.SecretGrant{Name: "db", Target: "/run/secrets/db", Mode: 0400}
	other := grant
	other.UID = 10
	cfg := &config.DillConfig{Name: "app", Secrets: []config.SecretRequirement{{Name: "db"}},
		Services: map[string]*config.Service{"web": {Image: "img", Secrets: []config.SecretGrant{grant}}},
		Jobs:     map[string]*config.Job{"web": {Image: "img", Secrets: []config.SecretGrant{other}}}}
	needs := Requirements(cfg)
	if len(needs) != 1 || !needs[0].Conflict {
		t.Fatalf("%+v", needs)
	}
	cfg.Jobs["web"].Secrets[0] = grant
	if needs = Requirements(cfg); len(needs) != 1 || needs[0].Conflict {
		t.Fatalf("%+v", needs)
	}
	root, err := NewRoot("/run/dill/secrets")
	if err != nil {
		t.Fatal(err)
	}
	files := root.Unread("app", cfg)
	if len(files.Mounts["web"]) != 1 || len(files.JobMounts["web"]) != 1 {
		t.Fatalf("%+v", files)
	}
}
