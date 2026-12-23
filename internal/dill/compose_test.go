package dill

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/store"
)

// Both ends of a variable: the name a converted recipe reads is the one the
// Variables tab provides.
func TestConvertedRecipeReadsTheStacksVariables(t *testing.T) {
	pkl, schema := inProcessPkl(t), inProcessSchema(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	result, err := ConvertCompose(ComposeRequest{Name: inProcessStack, Compose: `services:
  web:
    image: nginx:${TAG}
    ports: ["${PORT}:80"]
    volumes: ["${MEDIA}:/media"]
    environment:
      NAME: ${SITE:?set it}
`}, "docker")
	if err != nil {
		t.Fatal(err)
	}
	recipe := regexp.MustCompile(`^amends "[^"]*"`).ReplaceAllString(string(result.Pkl), `amends "dill.pkl"`)

	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = stacks.Create(inProcessStack, recipe); err != nil {
		t.Fatal(err)
	}
	variables, err := configvars.New(dir, stacks)
	if err != nil {
		t.Fatal(err)
	}
	r := inProcessRunner(t, pkl)
	r.Variables = variables
	path := inProcessProject(t, schema, recipe)
	if err := r.Validate(ctx, path); err == nil {
		t.Fatal("valid before any variable is set")
	}
	values := map[string]string{"TAG": "1", "PORT": "8080", "MEDIA": "/mnt/media", "SITE": "home"}
	for _, v := range result.Variables {
		if err := variables.Set(inProcessStack, v.Name, values[v.Name], false); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Validate(ctx, path); err != nil {
		t.Fatalf("%v\n%s", err, recipe)
	}
}

func TestConvertComposeRefusesVariablesBrineCannotHold(t *testing.T) {
	_, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: "services:\n  a:\n    image: a:${tag}\n    user: ${BRINE_VAR_U}\n    environment: {B: \"${Fine_1}\", C: \"${FINE}\"}\n"}, "docker")
	if err == nil {
		t.Fatal("accepted")
	}
	for _, name := range []string{"tag", "BRINE_VAR_U", "Fine_1"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s not named: %v", name, err)
		}
	}
}

func TestConvertComposeFolder(t *testing.T) {
	const compose = "services:\n  a:\n    image: a\n    volumes: [\"./data:/data\"]\n"
	for folder, want := range map[string]string{
		"/srv/app":     `source = "/srv/app/data"`,
		" /srv/app/\n": `source = "/srv/app/data"`,
		"/":            `source = "/data"`,
	} {
		result, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: compose, Running: true, Folder: folder}, "docker")
		if err != nil || !strings.Contains(string(result.Pkl), want) {
			t.Errorf("%q: %v\n%s", folder, err, result.Pkl)
		}
	}
	if _, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: compose, Running: true, Folder: "srv/app"}, "docker"); err == nil || !strings.HasPrefix(err.Error(), "Give the Compose folder") {
		t.Errorf("a relative folder: %v", err)
	}
	// A new stack has no Compose folder, whatever was typed before.
	result, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: compose, Folder: "not a path"}, "docker")
	if err != nil || !strings.Contains(string(result.Pkl), `source = "./data"`) {
		t.Errorf("new stack: %v\n%s", err, result.Pkl)
	}
}
