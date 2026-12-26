package importer

import (
	"slices"
	"strings"
	"testing"
)

func TestEngineValuesBecomeVariables(t *testing.T) {
	compose := "services:\n  db:\n    image: postgres\n    environment:\n      SET: here\n  web:\n    image: web\n"
	out, err := report(t, compose, Options{
		Environment: map[string]map[string]string{
			"db":  {"POSTGRES_PASSWORD": "hidden-password", "discovery.type": "single", "SET": "hidden-loses"},
			"web": {"DATABASE_URL": "postgres://u:hidden@db/x", "POSTGRES_PASSWORD": "hidden-other", "PASSWORD_FILE": "/run/x"},
		},
		Comments: []string{"web: a fixed address is not kept", "two\nlines"},
	})
	if err != nil {
		t.Fatal(err)
	}
	recipe := string(out.Pkl)
	if strings.Contains(recipe, "hidden") || !strings.Contains(recipe, `["discovery.type"] = dill.required("DISCOVERY_TYPE")`) {
		t.Fatal(recipe)
	}
	if out.Values["POSTGRES_PASSWORD"] != "hidden-password" || out.Values["WEB_POSTGRES_PASSWORD"] != "hidden-other" || out.Values["SET"] != "" {
		t.Fatal(out.Values)
	}
	want := []Secret{
		{Service: "db", Key: "POSTGRES_PASSWORD", Variable: "POSTGRES_PASSWORD"},
		{Service: "web", Key: "DATABASE_URL", Variable: "DATABASE_URL"},
		{Service: "web", Key: "POSTGRES_PASSWORD", Variable: "WEB_POSTGRES_PASSWORD"},
	}
	if !slices.Equal(out.Secrets, want) {
		t.Fatalf("%+v", out.Secrets)
	}
	for _, note := range []string{"web: a fixed address is not kept.", "twolines."} {
		if !slices.Contains(out.Notes, note) {
			t.Fatalf("%q", out.Notes)
		}
	}
}

func TestEngineValuesAreRefused(t *testing.T) {
	for _, env := range []map[string]map[string]string{{"gone": {"A": "1"}}, {"web": {"A=B": "1"}}, {"web": {"": "1"}}} {
		if _, err := report(t, "services:\n  web:\n    image: web\n", Options{Environment: env}); err == nil {
			t.Error(env)
		}
	}
}
