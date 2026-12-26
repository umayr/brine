package dill

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/configvars"
	pkl2 "github.com/umayr/brine/internal/pkl"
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
	// Brine finds in the recipe what the importer says it reads.
	found, only := pkl2.Variables(recipe)
	slices.Sort(found)
	var said []string
	for _, v := range result.Variables {
		said = append(said, v.Name)
	}
	if !only || !slices.Equal(found, said) {
		t.Errorf("found %q, only %v; the importer says %q\n%s", found, only, said, recipe)
	}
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
	long := strings.Repeat("A", 65)
	_, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: "services:\n  a:\n    image: a:${" + long + "}\n    user: ${DILL_VAR_U}\n    environment: {C: \"${FINE}\"}\n"}, "docker")
	if err == nil {
		t.Fatal("accepted")
	}
	for _, name := range []string{long, "DILL_VAR_U"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s not named: %v", name, err)
		}
	}
}

// A name the recipe cannot read is spelled in capitals.
func TestConvertComposeSpellsVariables(t *testing.T) {
	result, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: "services:\n  a:\n    image: a:${tag}\n    user: ${Fine_1}\n"}, "docker")
	if err != nil || len(result.Variables) != 2 || result.Variables[0].Name != "FINE_1" || result.Variables[1].Name != "TAG" {
		t.Fatalf("%v %v", result.Variables, err)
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
	if _, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: compose, Running: true, Folder: "srv/app"}, "docker"); err == nil || !strings.HasPrefix(err.Error(), "Give the folder") {
		t.Errorf("a relative folder: %v", err)
	}
	// A new stack has no Compose folder, whatever was typed before.
	result, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: compose, Folder: "not a path"}, "docker")
	if err != nil || !strings.Contains(string(result.Pkl), `source = "./data"`) {
		t.Errorf("new stack: %v\n%s", err, result.Pkl)
	}
}

func TestConvertQuadlet(t *testing.T) {
	const files = "# web.container\r\n[Container]\r\nImage=web:1\r\nVolume=data.volume:/data\r\n\r\n# data.volume\r\n[Volume]\r\n"
	result, err := ConvertCompose(ComposeRequest{Name: "shop", Compose: files}, "docker")
	if err != nil || result.Quadlet == nil || len(result.Volumes) != 0 || len(result.Notes) != 0 && strings.Contains(strings.Join(result.Notes, " "), "Docker") {
		t.Fatalf("new: %+v %v", result, err)
	}
	// A running one needs the folder, which a full path in every header also gives.
	running := ComposeRequest{Name: "shop", Compose: files, Running: true}
	if _, err := ConvertCompose(running, "podman"); err == nil || !strings.HasPrefix(err.Error(), "Give the folder") {
		t.Errorf("no folder: %v", err)
	}
	full := running
	full.Compose = strings.ReplaceAll(files, "# ", "# /etc/containers/systemd/")
	running.Folder = "/etc/containers/systemd"
	for name, request := range map[string]ComposeRequest{"folder": running, "full paths": full} {
		result, err := ConvertCompose(request, "podman")
		if err != nil || !slices.Equal(result.Volumes, []string{"systemd-data"}) {
			t.Errorf("%s: %v %v", name, result.Volumes, err)
		}
	}
	// Docker does not have Podman's volumes, and the recipe says so.
	result, err = ConvertCompose(running, "docker")
	if err != nil || !strings.Contains(string(result.Pkl), "does not have their volumes") {
		t.Errorf("docker: %v\n%s", err, result.Pkl)
	}
}
