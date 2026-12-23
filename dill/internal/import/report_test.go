package importer

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const shopCompose = `services:
  web:
    image: ghcr.io/example/shop:${SHOP_VERSION:-1.4}
    ports: ["8080:80"]
    environment:
      DATABASE_URL: postgres://shop:synthetic-pw@db/shop
      SESSION_SECRET: synthetic-session-value
      API_TOKEN: ${API_TOKEN}
      PASSWORD_FILE: /run/pw
    volumes:
      - /srv/shop/uploads:/uploads
    depends_on:
      db: {condition: service_healthy, restart: true}
  db:
    image: postgres:16
    environment:
      - POSTGRES_PASSWORD=${DB_PASSWORD:?set it}
      - POSTGRES_USER=shop
    volumes:
      - dbdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready"]
      interval: 10s
volumes:
  dbdata:
`

func TestConvertReport(t *testing.T) {
	got, err := ConvertReport(strings.NewReader(shopCompose), "./dill.pkl", Options{Name: "shop", Engine: "docker", PinVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name = \"shop\"\n", "engine = \"docker\"\n", `name = "shop_dbdata"`, `ownership = "external"`} {
		if !strings.Contains(string(got.Pkl), want) {
			t.Errorf("recipe lacks %q:\n%s", want, got.Pkl)
		}
	}
	if want := []Variable{{"API_TOKEN", true}, {"DB_PASSWORD", true}, {"SHOP_VERSION", false}}; !slices.Equal(got.Variables, want) {
		t.Errorf("variables %v, want %v", got.Variables, want)
	}
	// A variable reference and a file path are not secrets in the recipe.
	want := []Secret{{"web", "DATABASE_URL", 6}, {"web", "SESSION_SECRET", 7}}
	if !slices.Equal(got.Secrets, want) {
		t.Errorf("secrets %v, want %v", got.Secrets, want)
	}
	if !slices.Equal(got.Volumes, []string{"shop_dbdata"}) || got.Project != "shop" {
		t.Errorf("volumes %v of project %q", got.Volumes, got.Project)
	}
	if len(got.Notes) != 2 || !strings.HasPrefix(got.Notes[0], "Compose restart: true") || !strings.HasSuffix(got.Notes[0], "replaces the dependency.") || !strings.HasPrefix(got.Notes[1], "Pins the existing Compose volume shop_dbdata") {
		t.Errorf("notes %q", got.Notes)
	}
}

// The project that pins volumes is the one given, else the file's own name,
// else the stack's; the recipe always takes the stack's name.
func TestConvertReportNames(t *testing.T) {
	const named = "name: old\nservices:\n  a: {image: a, volumes: ['data:/data']}\nvolumes:\n  data:\n"
	for _, tc := range []struct {
		input, project, volume string
	}{
		{named, "given", "given_data"},
		{named, "", "old_data"},
		{strings.TrimPrefix(named, "name: old\n"), "", "new_data"},
	} {
		got, err := ConvertReport(strings.NewReader(tc.input), "./dill.pkl", Options{Name: "new", Project: tc.project, PinVolumes: true})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Volumes, []string{tc.volume}) || !strings.Contains(string(got.Pkl), `name = "new"`) || strings.Contains(string(got.Pkl), `name = "old"`) {
			t.Errorf("project %q: %v\n%s", tc.project, got.Volumes, got.Pkl)
		}
	}
}

func TestConvertReportsEveryProblem(t *testing.T) {
	const input = `secrets:
  key: {file: ./key}
services:
  web:
    build: .
    env_file: .env
    ports:
      - "80"
      - "8080:80"
      - "81"
    volumes:
      - ./data:/data
      - ${DATA}/x:/x
      - /var/cache/app
    environment:
      HIDDEN_PASSWORD: 12345
      OTHER: true
    deploy: {replicas: 2}
  db:
    image: db
    profiles: [a]
    depends_on:
      web: {}
volumes:
  bad: {driver: ""}
`
	got, err := ConvertReport(strings.NewReader(input), "./dill.pkl", Options{Name: "shop"})
	var problems Problems
	if !errors.As(err, &problems) || got.Pkl != nil {
		t.Fatalf("got %v, recipe %q", err, got.Pkl)
	}
	type at struct {
		line           int
		service, field string
		advice         string
	}
	want := []at{
		{1, "", "secrets", "secret files"},
		{5, "web", "build", "registry"},
		{6, "web", "env_file", "environment"},
		{8, "web", "ports", "HOST:CONTAINER"},
		{10, "web", "ports", "HOST:CONTAINER"},
		{12, "web", "volumes", "full path on the target"},
		{13, "web", "volumes", "Variables are not filled in"},
		{14, "web", "volumes", "declare it under"},
		{16, "web", "environment", "quotes"},
		{17, "web", "environment", "quotes"},
		{18, "web", "deploy", "mem_limit"},
		{21, "db", "profiles", "Remove it"},
		{23, "db", "depends_on", "condition"},
		{25, "", "bad", "Change or remove"},
	}
	if len(problems) != len(want) {
		t.Fatalf("%d problems, want %d:\n%v", len(problems), len(want), err)
	}
	for i, w := range want {
		p := problems[i]
		if p.Line != w.line || p.Service != w.service || p.Field != w.field || !strings.Contains(p.Advice, w.advice) {
			t.Errorf("problem %d: line %d %s %s: %s (%s); want %+v", i, p.Line, p.Service, p.Field, p.Message, p.Advice, w)
		}
	}
	if strings.Contains(err.Error(), "12345") {
		t.Errorf("a value is in the problems: %v", err)
	}
}

func TestConvertReportsEveryAlias(t *testing.T) {
	const input = "x-a: &a {driver: none}\nservices:\n  one: {image: a, logging: *a}\n  two: {image: b, logging: *a}\n"
	_, err := ConvertReport(strings.NewReader(input), "./dill.pkl", Options{})
	var problems Problems
	if !errors.As(err, &problems) || len(problems) != 4 {
		t.Fatalf("got %v", err)
	}
}

func TestConvertBadYAMLNamesTheLine(t *testing.T) {
	_, err := ConvertReport(strings.NewReader("services:\n  a:\n   image: hidden-value\n  b: [\n"), "./dill.pkl", Options{})
	var problems Problems
	if !errors.As(err, &problems) || len(problems) != 1 || problems[0].Line == 0 || strings.Contains(err.Error(), "hidden-value") {
		t.Fatalf("got %v", err)
	}
}

func TestConvertBoundsProblems(t *testing.T) {
	input := "services:\n  a:\n    image: a\n    ports:\n" + strings.Repeat("      - \"1\"\n", 5000)
	_, err := ConvertReport(strings.NewReader(input), "./dill.pkl", Options{})
	var problems Problems
	if !errors.As(err, &problems) || len(problems) != MaxProblems {
		t.Fatalf("got %d problems", len(problems))
	}
}
