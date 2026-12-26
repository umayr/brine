package catalog

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/umayr/brine/internal/pkl"
)

// sample is a value every input of the type takes.
var sample = map[string]string{
	TypeText: "nas.local:3010", TypeNumber: "4", TypePort: "8123", TypeFolder: "/srv/media",
	TypeAddress: "https://app.example.com", TypeYesNo: "false", TypeSecret: "correct horse battery",
}

// Every built-in app evaluates with only what its form requires and with every
// input given, reads nothing its app.json does not name, and keeps to what the
// catalog promises.
func TestBuiltinApps(t *testing.T) {
	bin, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	// The command has no reader for dill:helpers, so the file is named.
	helpers, err := filepath.Abs("../../dill/helpers.pkl")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if len(Builtin()) != 12 {
		t.Fatalf("%d built-in apps", len(Builtin()))
	}
	for _, app := range Builtin() {
		for _, all := range []bool{false, true} {
			t.Run(app.ID+map[bool]string{false: "/required", true: "/all"}[all], func(t *testing.T) {
				answers, problems := app.Answer(func(name string) string {
					i := slices.IndexFunc(app.Inputs, func(in Input) bool { return in.Name == name })
					in := app.Inputs[i]
					switch {
					case in.Default != "":
						return in.Default
					case !all && (!in.Required || in.Generate):
						return ""
					case in.Type == TypeChoice:
						return in.Choices[0]
					}
					return sample[in.Type]
				}, true)
				if len(problems) > 0 {
					t.Fatal(problems)
				}
				dir := t.TempDir()
				recipe := strings.Replace(pkl.WithStackName(pkl.AmendingNewest(app.Recipe), "my-stack"), pkl.SchemaURI, "dill.pkl", 1)
				recipe = strings.Replace(recipe, `"dill:helpers"`, strconv.Quote(helpers), 1)
				for name, content := range map[string]string{"dill.pkl": string(schema), RecipeFile: recipe} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command(bin, "eval", "-f", "json", filepath.Join(dir, RecipeFile))
				cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
				for k, v := range answers.Variables {
					cmd.Env = append(cmd.Env, "DILL_VAR_"+k+"="+v)
				}
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v\n%s", err, err.(*exec.ExitError).Stderr)
				}
				var got struct {
					Config struct {
						Name     string
						Secrets  []struct{ Name string }
						Services map[string]struct {
							Image       string
							Privileged  bool
							Healthcheck map[string]any
						}
					}
				}
				if err := json.Unmarshal(out, &got); err != nil {
					t.Fatal(err)
				}
				c := got.Config
				if c.Name != "my-stack" {
					t.Errorf("name %q", c.Name)
				}
				var secrets []string
				for _, s := range c.Secrets {
					secrets = append(secrets, s.Name)
				}
				want := app.SecretNames()
				slices.Sort(secrets)
				slices.Sort(want)
				if !slices.Equal(secrets, want) {
					t.Errorf("recipe secrets %v, inputs %v", secrets, want)
				}
				for name, s := range c.Services {
					_, tag, _ := strings.Cut(s.Image[strings.LastIndex(s.Image, "/")+1:], ":")
					if tag == "" || tag == "latest" || s.Privileged || s.Healthcheck == nil {
						t.Errorf("%s: image %q, privileged %v, health check %v", name, s.Image, s.Privileged, s.Healthcheck != nil)
					}
				}
			})
		}
	}
}

const goodRecipe = `import "dill:helpers" as dill
name = "my-app"; x = dill.optional("PORT")`

func folder(meta, recipe string) fstest.MapFS {
	return fstest.MapFS{
		"app/app.json":    {Data: []byte(meta)},
		"app/compose.pkl": {Data: []byte(recipe)},
	}
}

func meta(inputs string) string {
	return `{"format":1,"name":"App","about":"An app.","inputs":[` + inputs + `]}`
}

const portInput = `{"name":"port","label":"Port","type":"port","variable":"PORT","default":"80","required":true}`

// What another's catalog holds is bounded and checked before it is offered.
func TestReadRefuses(t *testing.T) {
	long := strings.Repeat("a", 300)
	for name, files := range map[string]fstest.MapFS{
		"unknown format": folder(`{"format":2,"name":"App","new":true}`, goodRecipe),
		"unknown key":    folder(`{"format":1,"name":"App","run":"x","inputs":[]}`, goodRecipe),
		"no recipe":      {"app/app.json": {Data: []byte(meta(portInput))}},
		"long name":      folder(`{"format":1,"name":"`+long+`"}`, goodRecipe),
		"two lines":      folder(`{"format":1,"name":"a\nb"}`, goodRecipe),
		"script website": folder(`{"format":1,"name":"A","website":"javascript:alert(1)"}`, goodRecipe),
		"unnamed read":   folder(meta(""), goodRecipe),
		"file read":      folder(meta(portInput), goodRecipe+` y = read("file:/etc/passwd")`),
		"computed read":  folder(meta(portInput), goodRecipe+` y = read("env:" + "HOME")`),
		"glob read":      folder(meta(portInput), goodRecipe+` y = read*("env:**")`),
		"other env":      folder(meta(portInput), goodRecipe+` y = read("env:HOME")`),
		"fixed name": folder(meta(portInput), `import "dill:helpers" as dill
name = "other"; x = dill.required("PORT")`),
		"hidden read":      folder(meta(portInput), goodRecipe+` y = dill.required /* c */ ("OTHER")`),
		"unknown type":     folder(meta(`{"name":"e","label":"E","type":"script","variable":"PORT"}`), goodRecipe),
		"secret default":   folder(meta(portInput+`,{"name":"s","label":"S","type":"secret","secret":"s","default":"x","required":true}`), goodRecipe),
		"secret variable":  folder(meta(`{"name":"s","label":"S","type":"secret","variable":"PORT","required":true}`), goodRecipe),
		"optional secret":  folder(meta(portInput+`,{"name":"s","label":"S","type":"secret","secret":"s"}`), goodRecipe),
		"bad default":      folder(meta(`{"name":"port","label":"Port","type":"port","variable":"PORT","default":"x"}`), goodRecipe),
		"choice without":   folder(meta(`{"name":"c","label":"C","type":"choice","variable":"PORT"}`), goodRecipe),
		"large app.json":   folder(meta(portInput)+strings.Repeat(" ", maxMeta), goodRecipe),
		"large recipe":     folder(meta(portInput), goodRecipe+strings.Repeat(" ", maxRecipe)),
		"recipe is a link": {"app/app.json": {Data: []byte(meta(portInput))}, "app/compose.pkl": {Data: []byte("/etc/passwd"), Mode: fs.ModeSymlink}},
	} {
		apps, broken, err := Read(files)
		if err != nil || len(apps) != 0 || len(broken) != 1 {
			t.Errorf("%s: apps %v, broken %v, %v", name, apps, broken, err)
		}
	}
	apps, broken, err := Read(folder(meta(portInput), goodRecipe))
	if err != nil || len(apps) != 1 || len(broken) != 0 {
		t.Fatal(apps, broken, err)
	}
}

func TestAnswer(t *testing.T) {
	app := App{Inputs: []Input{
		{Name: "port", Label: "Port", Type: TypePort, Variable: "PORT", Required: true},
		{Name: "media", Label: "Media", Type: TypeFolder, Variable: "MEDIA"},
		{Name: "url", Label: "Address", Type: TypeAddress, Variable: "URL"},
		{Name: "key", Label: "Key", Type: TypeSecret, Secret: "key", Required: true, Generate: true},
		{Name: "password", Label: "Password", Type: TypeSecret, Secret: "password", Required: true},
	}}
	values := map[string]string{"port": " 8080 ", "password": " p w "}
	got, problems := app.Answer(func(n string) string { return values[n] }, true)
	if len(problems) > 0 || got.Variables["PORT"] != "8080" || len(got.Variables) != 1 {
		t.Fatal(got.Variables, problems)
	}
	if len(got.Secrets) != 2 || len(got.Secrets[0].Value) != 43 || string(got.Secrets[1].Value) != " p w " {
		t.Fatal(len(got.Secrets))
	}
	// Without secrets none is read or made up.
	got, _ = app.Answer(func(n string) string { return values[n] }, false)
	if len(got.Secrets) != 2 || got.Secrets[0].Value != nil || got.Secrets[1].Value != nil {
		t.Fatal("a secret was taken")
	}
	// Every refused value is reported, and none is repeated.
	bad := map[string]string{"port": "70000", "media": "../x", "url": "https://u:hunter2@host"}
	_, problems = app.Answer(func(n string) string { return bad[n] }, true)
	if len(problems) != 4 || strings.Contains(fmt.Sprint(problems), "hunter2") {
		t.Fatal(problems)
	}
}
