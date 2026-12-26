package recipes

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/pkl"
)

var amends = `amends "` + pkl.SchemaURI + `"`

func pklPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	return p
}

// project writes a built stack into a folder of its own, beside the schema of
// the Dill that Brine bundles, and amends that in place of the published one.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	schema, err := os.ReadFile("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if !strings.HasPrefix(files[MainFile], amends+"\n") {
		t.Fatalf("main.pkl does not amend the starter's schema: %s", files[MainFile])
	}
	write := map[string]string{"dill.pkl": string(schema)}
	for name, content := range files {
		write[name] = strings.Replace(content, amends, `amends "dill.pkl"`, 1)
	}
	for name, content := range write {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func eval(t *testing.T, pkl, file string, into any) {
	t.Helper()
	cmd := exec.Command(pkl, "eval", "-f", "json", file)
	cmd.Env = append(os.Environ(), "RECIPE_CANARY=leaked")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("pkl eval: %v\n%s", err, err.(*exec.ExitError).Stderr)
	}
	if err := json.Unmarshal(out, into); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

type evaluated struct {
	Config struct {
		Name, Engine string
		Secrets      []struct{ Name string }
		Volumes      map[string]any
		Services     map[string]struct {
			Image   string
			Ports   []struct{ Target, Published int }
			Secrets []struct{ Name string }
		}
	}
}

// Every recipe is valid to the bundled Dill with its defaults and at the edges of
// what its form accepts, and the values arrive as they were given.
func TestRecipesEvaluateAgainstTheBundledSchema(t *testing.T) {
	pkl := pklPath(t)
	long := func(n int) string { return "a" + strings.Repeat("b", n-1) }
	edges := map[string]map[string]string{
		"lowest":  {"port": "1", "containerPort": "1", "dataVolume": "a", "password": "a", "image": "a"},
		"highest": {"port": "65535", "containerPort": "65535", "dataVolume": long(64), "password": long(63), "image": "registry.example.com:5000/" + long(200) + ":1.2"},
	}
	if got := len(All()); got != 3 {
		t.Fatalf("%d recipes", got)
	}
	for _, r := range All() {
		for _, edge := range []string{"defaults", "lowest", "highest"} {
			t.Run(r.ID+"/"+edge, func(t *testing.T) {
				values := map[string]string{}
				for _, f := range r.Fields {
					values[f.Name] = f.Value()
					if edge != "defaults" {
						values[f.Name] = edges[edge][f.Name]
					}
				}
				name, engine := "my-app", "docker"
				if edge == "highest" {
					name, engine = long(64), "podman"
					if r.UsesSecrets() {
						name = long(63)
					}
				}
				files, secrets, problems := r.Build(name, engine, func(f string) string { return values[f] })
				if len(problems) > 0 {
					t.Fatal(problems)
				}
				// Every field the form shows is one the stack uses.
				for _, f := range r.Fields {
					if !strings.Contains(files[MainFile], "inputs."+f.Name) || !strings.Contains(files[InputsFile], "\n"+f.Name+": ") {
						t.Errorf("field %s is not used", f.Name)
					}
				}
				dir := project(t, files)
				for file := range files {
					if out, err := exec.Command(pkl, "format", "--diff-name-only", filepath.Join(dir, file)).CombinedOutput(); err != nil {
						text, _ := exec.Command(pkl, "format", filepath.Join(dir, file)).CombinedOutput()
						t.Errorf("%s is not formatted: %s%s", file, out, text)
					}
				}
				result, err := host.Validate(context.Background(), host.ValidateOptions{PklPath: pkl, Stack: name},
					host.Recipe{Root: dir, Entrypoint: MainFile}, nil)
				if err != nil || !result.Valid {
					t.Fatalf("Dill: %v %+v", err, result)
				}
				var got evaluated
				eval(t, pkl, filepath.Join(dir, MainFile), &got)
				if got.Config.Name != name || got.Config.Engine != engine || len(got.Config.Services) != 1 || len(got.Config.Secrets) != len(secrets) {
					t.Fatalf("%+v", got.Config)
				}
				for _, s := range got.Config.Services {
					if len(s.Ports) != 1 || values["port"] != itoa(s.Ports[0].Published) {
						t.Errorf("ports %+v", s.Ports)
					}
					if image, ok := values["image"]; ok && s.Image != image {
						t.Errorf("image %s", s.Image)
					}
					if len(secrets) == 1 && (len(s.Secrets) != 1 || s.Secrets[0].Name != values["password"]) {
						t.Errorf("secrets %+v", s.Secrets)
					}
				}
				if v, ok := values["dataVolume"]; ok {
					if _, declared := got.Config.Volumes[v]; !declared {
						t.Errorf("volumes %v", got.Config.Volumes)
					}
				}
			})
		}
	}
}

// The databases say whether they answer, so that a failed update is noticed and
// rolled back, without a password on a command line. Brine cannot know a web
// image's path, so that recipe has no health check.
func TestRecipeHealthChecks(t *testing.T) {
	pkl := pklPath(t)
	want := map[string]string{
		"postgres": "CMD pg_isready -h 127.0.0.1 -U postgres",
		"redis":    `CMD-SHELL REDISCLI_AUTH="$(cat /run/secrets/password)" redis-cli ping | grep -qx PONG`,
		"web":      "",
	}
	for _, r := range All() {
		files, _, problems := r.Build("my-app", "docker", func(name string) string {
			for _, f := range r.Fields {
				if f.Name == name {
					return f.Value()
				}
			}
			return ""
		})
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		var got struct {
			Config struct {
				Services map[string]struct {
					Healthcheck *struct {
						Test []string
					}
				}
			}
		}
		eval(t, pkl, filepath.Join(project(t, files), MainFile), &got)
		for _, s := range got.Config.Services {
			check := ""
			if h := s.Healthcheck; h != nil {
				check = strings.Join(h.Test, " ")
			}
			if check != want[r.ID] {
				t.Errorf("%s health check %q, want %q", r.ID, check, want[r.ID])
			}
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// The one encoder keeps any string literal: nothing is interpolated or read.
func TestQuoteKeepsHostileStringsLiteral(t *testing.T) {
	pkl := pklPath(t)
	hostile := []string{
		`\(read("env:RECIPE_CANARY"))`, `\\(read("env:RECIPE_CANARY"))`, `\#(read("env:RECIPE_CANARY"))`,
		`"` + "\n" + `x: String = read("env:RECIPE_CANARY")`, `"#`, `#"a"#`, `"""`, `ends in \`, `\u{41}`, `\n`,
		"tab\t, return\r, nul\x00, bell\a, delete\x7f", "unicode é 日本 🎉 \u2028 \u0085", "${env:RECIPE_CANARY}",
	}
	var source strings.Builder
	for i, s := range hostile {
		source.WriteString("v" + itoa(i) + ": String = " + quote(s) + "\n")
	}
	file := filepath.Join(t.TempDir(), "q.pkl")
	if err := os.WriteFile(file, []byte(source.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	eval(t, pkl, file, &got)
	if len(got) != len(hostile) {
		t.Fatalf("%d values: %v", len(got), got)
	}
	for i, s := range hostile {
		if got["v"+itoa(i)] != s {
			t.Errorf("%q became %q", s, got["v"+itoa(i)])
		}
	}
}

// What a form does not allow is refused on the server, and nothing is built.
func TestBuildRefusesBadValues(t *testing.T) {
	bad := map[string][]string{
		"port":          {"", " ", "0", "65536", "-1", "+80", "80a", "8e3", "0x50", "999999999999999999999", `1\(read("env:X"))`},
		"containerPort": {"0", "65536"},
		"dataVolume":    {"", "../x", "/etc", ".hidden", "a b", "a\nb", `x"`, `\(read("env:X"))`, strings.Repeat("a", 65)},
		"password":      {"", "A", "1a", "a b", "a_b", "hunter2!", `\(read("env:X"))`, strings.Repeat("a", 64)},
		"image":         {"", "a b", "a\nb", `a"`, `a\`, "-rm", `\(read("env:X"))`, strings.Repeat("a", 256)},
	}
	for _, r := range All() {
		for _, f := range r.Fields {
			for _, value := range bad[f.Name] {
				files, secrets, problems := r.Build("x", "docker", func(name string) string {
					if name == f.Name {
						return value
					}
					for _, other := range r.Fields {
						if other.Name == name {
							return other.Value()
						}
					}
					return ""
				})
				if files != nil || secrets != nil || len(problems) != 1 || problems[0].Field != f.Name || !strings.Contains(problems[0].Why, f.Label) {
					t.Errorf("%s %s=%q: %v %v", r.ID, f.Name, value, problems, files)
				}
			}
		}
	}
}

// Dill deploys a stack that uses a secret only under such a name.
func TestBuildRefusesStackNamesDillCannotGiveASecret(t *testing.T) {
	for _, r := range All() {
		defaults := func(name string) string {
			for _, f := range r.Fields {
				if f.Name == name {
					return f.Value()
				}
			}
			return ""
		}
		for _, name := range []string{"My-db", "my_db", "1db", strings.Repeat("a", 64)} {
			files, _, problems := r.Build(name, "docker", defaults)
			if r.UsesSecrets() != (files == nil && len(problems) == 1) {
				t.Errorf("%s %s: %v", r.ID, name, problems)
			}
		}
	}
}

func TestParseRefusesWhatItDoesNotKnow(t *testing.T) {
	field := func(extra string) string {
		return `{"recipe":"x","version":1,"title":"X","summary":"x","fields":[` + extra + `]}`
	}
	port := `{"name":"port","label":"Port","help":"h","type":"port","default":80}`
	if _, err := parse([]byte(field(port))); err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]string{
		"unknown type":   field(`{"name":"p","label":"P","help":"h","type":"expression","default":"1"}`),
		"unknown key":    field(`{"name":"p","label":"P","help":"h","type":"port","default":1,"when":"x"}`),
		"unknown top":    `{"recipe":"x","run":"y"}`,
		"repeated":       field(port + "," + port),
		"bad default":    field(`{"name":"p","label":"P","help":"h","type":"port","default":0}`),
		"no pattern":     field(`{"name":"p","label":"P","help":"h","type":"string","default":"a"}`),
		"secret pattern": field(`{"name":"p","label":"P","help":"h","type":"secretName","pattern":".*","default":"a"}`),
		"field name":     field(`{"name":"p: Int = 1\nq","label":"P","help":"h","type":"port","default":1}`),
	} {
		if _, err := parse([]byte(form)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
