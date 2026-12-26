package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// Every argument list is a listing, { "a" } or new { "a" }.
func TestArgumentListsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(job, service string) (*DillConfig, error) {
		source := fmt.Sprintf("amends \"file://%s\"\nvolumes { [\"d\"] {} }\njobs { [\"j\"] { image = \"alpine\"\n%s\n } }\nservices { [\"web\"] { image = \"nginx\"\nrestart = \"no\"\n%s\n } }\n", schema, job, service)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	for form, list := range map[string]string{"braces": `{ "a"; "b" }`, "new": `= new { "a"; "b" }`} {
		cfg, err := load(
			"command "+list+"\nentrypoint "+list,
			"command "+list+"\nentrypoint "+list+"\nhealthcheck { test "+list+" }\nsnapshot { image = \"alpine\"; save "+list+"; restore "+list+"; remove "+list+"; keep { count = 1 }; mounts { [\"/d\"] { volume = \"d\" } } }",
		)
		if err != nil {
			t.Fatalf("%s: %v", form, err)
		}
		job, web := cfg.Jobs["j"], cfg.Services["web"]
		for field, got := range map[string][]string{
			"job command": job.Command, "job entrypoint": job.Entrypoint,
			"command": web.Command, "entrypoint": web.Entrypoint,
			"save": web.Snapshot.Save, "restore": web.Snapshot.Restore, "remove": web.Snapshot.Remove,
		} {
			if !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("%s %s: %q", form, field, got)
			}
		}
		var test []string
		if err := json.Unmarshal(web.HealthCheck.Test, &test); err != nil || !slices.Equal(test, []string{"CMD", "a", "b"}) {
			t.Errorf("%s argv: %q %v", form, test, err)
		}
	}
	for _, bad := range []string{`command = List("a")`, `command = new {}`, `command { " " }`, `command = "a"`} {
		if _, err := load(bad, ""); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
