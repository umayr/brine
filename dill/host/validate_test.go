//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/config"
)

const schema = `
class Service { image: String; environment: Mapping<String, String> = new {}; dependsOn: Listing<String> = new {} }
class Config { name: String = "app"; engine: String = "docker"; services: Mapping<String, Service> = new {} }
config: Config
output { renderer = new JsonRenderer {} }
`

func pklOptions(t *testing.T) host.ValidateOptions {
	t.Helper()
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	return host.ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
}

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func validate(t *testing.T, root, entrypoint string, variables map[string]string, text *string) host.Validation {
	t.Helper()
	got, err := host.Validate(context.Background(), pklOptions(t), host.Recipe{Root: root, Entrypoint: entrypoint, Variables: variables}, text)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

const valid = `config { services { ["web"] { image = read("env:IMAGE") } } }`

func TestValidateReadsOnlyTheRecipe(t *testing.T) {
	t.Setenv("HOST_ONLY", "from-the-process")
	root := project(t, map[string]string{
		"dill/main.pkl":    "amends \"base.pkl\"\n" + valid,
		"dill/base.pkl":    schema,
		"dill/process.pkl": "amends \"base.pkl\"\nconfig { services { [\"web\"] { image = read(\"env:HOST_ONLY\") } } }",
	})
	variables := map[string]string{"IMAGE": "busybox"}
	if got := validate(t, root, "dill/main.pkl", variables, nil); !got.Valid {
		t.Fatal(got)
	}
	if got := validate(t, root, "dill/process.pkl", variables, nil); got.Valid || got.Reason != host.ReasonEvaluationFailed {
		t.Fatal("read the process environment", got)
	}
	// The same files are outside a narrower root.
	narrow := project(t, map[string]string{"main.pkl": "amends \"" + filepath.Join(root, "dill/base.pkl") + "\"\n" + valid})
	if got := validate(t, narrow, "main.pkl", variables, nil); got.Valid {
		t.Fatal("imported from outside Root")
	}
}

func TestValidateIgnoresProjectSettingsAndParentProjects(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	reader := filepath.Join(t.TempDir(), "reader")
	if err := os.WriteFile(reader, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := "amends \"pkl:Project\"\nevaluatorSettings { externalResourceReaders { [\"x\"] { executable = \"" + reader + "\" } } }\n"
	root := project(t, map[string]string{
		"PklProject":         "this is not valid Pkl",
		"inner/PklProject":   settings,
		"inner/base.pkl":     schema,
		"inner/main.pkl":     "amends \"base.pkl\"\n" + valid + "\nprobe = read?(\"x:y\")",
		"plain/base.pkl":     schema,
		"plain/main.pkl":     "amends \"base.pkl\"\n" + valid,
		"plain/sub/.keep":    "",
		"inner/sub/.keepalt": "",
	})
	variables := map[string]string{"IMAGE": "busybox"}
	validate(t, root, "inner/main.pkl", variables, nil)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("started an external reader")
	}
	// A PklProject above Root is not looked for.
	if got := validate(t, filepath.Join(root, "plain"), "main.pkl", variables, nil); !got.Valid {
		t.Fatal(got)
	}
}

func TestValidateReplacementText(t *testing.T) {
	root := project(t, map[string]string{"app/base.pkl": schema, "app/main.pkl": "amends \"base.pkl\"\n" + valid})
	variables := map[string]string{"IMAGE": "busybox"}
	broken := "amends \"base.pkl\"\nconfig { name = 1 }\n"
	got := validate(t, root, "app/main.pkl", variables, &broken)
	if got.Valid || got.Reason != host.ReasonEvaluationFailed || len(got.Diagnostics) == 0 {
		t.Fatal(got)
	}
	for _, d := range got.Diagnostics {
		if d.File != "app/main.pkl" && d.File != "app/base.pkl" {
			t.Fatal("diagnostic names", d.File)
		}
	}
	if strings.Contains(got.Detail, "dill-validate-") {
		t.Fatal("temporary name in", got.Detail)
	}
	on, err := os.ReadFile(filepath.Join(root, "app/main.pkl"))
	if err != nil || string(on) != "amends \"base.pkl\"\n"+valid {
		t.Fatal("entrypoint changed", err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "app", "dill-validate-*")); len(left) != 0 {
		t.Fatal("left", left)
	}
	replacement := "amends \"base.pkl\"\n" + valid
	if got := validate(t, root, "app/absent.pkl", variables, &replacement); !got.Valid {
		t.Fatal(got)
	}
}

func TestValidateRedactsKnownValues(t *testing.T) {
	root := project(t, map[string]string{
		"base.pkl":    schema,
		"thrown.pkl":  "amends \"base.pkl\"\nconfig { name = throw(\"bad \" + read(\"env:TOKEN\")) }",
		"invalid.pkl": "amends \"base.pkl\"\nconfig { services { [\"web-service\"] { image = \"busybox\"; environment { [\"K\"] = \"web-service\" }; dependsOn { \"other\" } } } }",
	})
	got := validate(t, root, "thrown.pkl", map[string]string{"TOKEN": "planted-variable"}, nil)
	text := got.Detail
	for _, d := range got.Diagnostics {
		text += d.Message
	}
	if strings.Contains(text, "planted-variable") || !strings.Contains(text, "[redacted]") {
		t.Fatal(text)
	}
	got = validate(t, root, "invalid.pkl", nil, nil)
	// An environment value that is a service's own name is shown, as the name is
	// everywhere; TestKnownValuesLeaveTheNamesOfTheStack has the others hidden.
	if got.Valid || got.Reason != host.ReasonInvalidConfig || !strings.Contains(got.Detail, "web-service") || strings.Contains(got.Detail, "[redacted]") {
		t.Fatal(got)
	}
}

func TestValidateRefusals(t *testing.T) {
	options := pklOptions(t)
	root := project(t, map[string]string{"base.pkl": schema, "main.pkl": "amends \"base.pkl\""})
	outside := project(t, map[string]string{"main.pkl": schema})
	if err := os.Symlink(filepath.Join(outside, "main.pkl"), filepath.Join(root, "link.pkl")); err != nil {
		t.Fatal(err)
	}
	binds := t.TempDir()
	shared := filepath.Join(binds, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binds, filepath.Join(root, "binds")); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, test := range map[string]struct {
		ctx    context.Context
		recipe host.Recipe
		reason host.Reason
	}{
		"escape":        {recipe: host.Recipe{Root: root, Entrypoint: "../main.pkl"}, reason: host.ReasonInvalidRequest},
		"symlink":       {recipe: host.Recipe{Root: root, Entrypoint: "link.pkl"}, reason: host.ReasonInvalidRequest},
		"relative root": {recipe: host.Recipe{Root: ".", Entrypoint: "main.pkl"}, reason: host.ReasonInvalidRequest},
		"reserved":      {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", Variables: map[string]string{"DILL_X": "1"}}, reason: host.ReasonInvalidRequest},
		"cancelled":     {ctx: cancelled, recipe: host.Recipe{Root: root, Entrypoint: "main.pkl"}, reason: host.ReasonCancelled},
		// BindRoot names an existing directory only its owner can write.
		"relative bind root":   {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: "binds"}, reason: host.ReasonInvalidRequest},
		"unclean bind root":    {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: binds + "/"}, reason: host.ReasonInvalidRequest},
		"missing bind root":    {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: filepath.Join(binds, "none")}, reason: host.ReasonInvalidRequest},
		"file bind root":       {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: filepath.Join(root, "main.pkl")}, reason: host.ReasonInvalidRequest},
		"symlink bind root":    {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: filepath.Join(root, "binds")}, reason: host.ReasonInvalidRequest},
		"group-writable binds": {recipe: host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: shared}, reason: host.ReasonInvalidRequest},
	} {
		if test.ctx == nil {
			test.ctx = context.Background()
		}
		_, err := host.Validate(test.ctx, options, test.recipe, nil)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != test.reason {
			t.Error(name, err)
		}
	}
}

func TestFormat(t *testing.T) {
	options := pklOptions(t)
	got, err := host.Format(context.Background(), options, "a   =  1\n")
	if err != nil || got != "a = 1\n" {
		t.Fatal(got, err)
	}
	if again, err := host.Format(context.Background(), options, got); err != nil || again != got {
		t.Fatal(again, err)
	}
	var failure *host.Error
	if _, err := host.Format(context.Background(), options, "a = {{"); !errors.As(err, &failure) || failure.Reason != host.ReasonEvaluationFailed {
		t.Fatal(err)
	}
}

// dependency is a PklProject that another can depend on by path.
const dependency = `amends "pkl:Project"
package {
  name = "dep"
  baseUri = "package://example.com/dep"
  version = "1.0.0"
  packageZipUrl = "https://example.com/dep@1.0.0.zip"
}`

func TestValidateProjectStaysInsideRoot(t *testing.T) {
	options := pklOptions(t)
	all := project(t, map[string]string{
		"dep/PklProject":   dependency,
		"dep/base.pkl":     schema,
		"app/PklProject":   "amends \"pkl:Project\"\ndependencies { [\"dep\"] = import(\"../dep/PklProject\") }",
		"app/main.pkl":     "amends \"@dep/base.pkl\"\n" + valid,
		"reads/PklProject": "amends \"pkl:Project\"\nlocal x = read(\"file://OUTSIDE\").text\ndependencies { [x] { uri = \"package://example.com/x@1.0.0\" } }",
		"reads/base.pkl":   schema,
		"reads/main.pkl":   "amends \"base.pkl\"\n" + valid,
		"outside.txt":      "outside",
	})
	resolve := exec.Command(options.PklPath, "project", "resolve", "--cache-dir", options.PklCacheDir, filepath.Join(all, "app"))
	if out, err := resolve.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	variables := map[string]string{"IMAGE": "busybox"}
	if got := validate(t, all, "app/main.pkl", variables, nil); !got.Valid {
		t.Fatal("dependency inside Root", got)
	}
	if got := validate(t, filepath.Join(all, "app"), "main.pkl", variables, nil); got.Valid {
		t.Fatal("dependency outside Root was read")
	}

	// A project that reads a file outside its root is refused.
	file := filepath.Join(all, "reads", "PklProject")
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(filepath.Join(all, "outside.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(body), "OUTSIDE", real, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	got := validate(t, filepath.Join(all, "reads"), "main.pkl", variables, nil)
	if got.Valid || !strings.Contains(got.Detail, "root directory") {
		t.Fatal("PklProject read outside Root", got)
	}

	// Nor is one that is a symlink to outside.
	linked := project(t, map[string]string{"base.pkl": schema, "main.pkl": "amends \"base.pkl\"\n" + valid})
	if err := os.Symlink(filepath.Join(all, "dep", "PklProject"), filepath.Join(linked, "PklProject")); err != nil {
		t.Fatal(err)
	}
	got = validate(t, linked, "main.pkl", variables, nil)
	if got.Valid || !strings.Contains(got.Detail, "root directory") {
		t.Fatal("symlinked PklProject was read", got)
	}
}

// The command says only that a configuration with secrets is unavailable.
// Validate reports it invalid with the same fixed text and nothing else.
func TestValidateSecretRecipeIsMasked(t *testing.T) {
	schema, err := filepath.Abs("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	amends := "amends \"" + schema + "\"\n"
	const declared = `  secrets { new { name = "db" } }
`
	const granted = `secrets { new { name = "db"; target = "/run/secrets/db" } }`
	for name, body := range map[string]string{
		// Rejected by the loader, after decoding.
		"dependency": `config {
  name = "x"
  engine = "docker"
` + declared + `  services { ["planted-service"] { image = "planted-image"; environment { ["K"] = "planted-value" }; dependsOn { new { service = "planted-missing" } }; ` + granted + ` } }
}`,
		// Only granted, never declared.
		"undeclared": `config {
  name = "x"
  engine = "docker"
  services { ["planted-service"] { image = "planted-image"; dependsOn { new { service = "planted-missing" } }; ` + granted + ` } }
}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{"main.pkl": amends + body})
			entrypoint, err := filepath.Rel("/", filepath.Join(root, "main.pkl"))
			if err != nil {
				t.Fatal(err)
			}
			got := validate(t, "/", entrypoint, map[string]string{"TOKEN": "planted-variable"}, nil)
			if got.Valid || got.Reason != host.ReasonSecretUnavailable || got.Detail != "Secret configuration or source unavailable." || len(got.Diagnostics) != 0 {
				t.Fatal(got)
			}
		})
	}
}

// The planted type error of the masking tests. Without secrets it is reported in
// full; the values they plant are the variables', which never appear.
func TestValidateMaskingFixture(t *testing.T) {
	schema, err := filepath.Abs("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	root := project(t, map[string]string{"compose.pkl": "amends \"" + schema + "\"\nconfig { name = \"s\"; services { [\"a\"] { image = 42 } } }\n"})
	entrypoint, err := filepath.Rel("/", filepath.Join(root, "compose.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	got := validate(t, "/", entrypoint, nil, nil)
	if got.Valid || got.Reason != host.ReasonEvaluationFailed || len(got.Diagnostics) == 0 {
		t.Fatal(got)
	}
}

// Container names are checked against Stack when it is given, as Plan checks
// them against the request's Stack; otherwise against the recipe's name, or the
// one dill validate derives from the entrypoint's path when there is none.
func TestValidateChecksContainerNamesAgainstTheStack(t *testing.T) {
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	named := ` name = "named";`
	derived := "derived"
	for _, tc := range []struct {
		about, name, container, stack string
		valid                         bool
	}{
		{"the stack's own web clashes", named, "deployed_web", "deployed", false},
		{"the recipe's name is not used when a stack is given", named, "named_web", "deployed", true},
		{"a stack is used for a recipe without a name", "", "deployed_web", "deployed", false},
		{"without a stack, the recipe's name", named, "named_web", "", false},
		{"without a stack, not a stack's name", named, "deployed_web", "", true},
		{"without a stack or a name, the derived name", "", derived, "", false},
	} {
		t.Run(tc.about, func(t *testing.T) {
			root := project(t, map[string]string{"dill.pkl": string(schema)})
			container := tc.container
			if container == derived {
				container = config.DerivedStackName(filepath.Join(root, "main.pkl")) + "_web"
			}
			main := "amends \"dill.pkl\"\nconfig {" + tc.name + "\n  services {\n    [\"web\"] { image = \"busybox\" }\n    [\"proxy\"] { image = \"busybox\"; containerName = \"" + container + "\" }\n  }\n}\n"
			if err := os.WriteFile(filepath.Join(root, "main.pkl"), []byte(main), 0o600); err != nil {
				t.Fatal(err)
			}
			options := pklOptions(t)
			options.Stack = tc.stack
			got, err := host.Validate(context.Background(), options, host.Recipe{Root: root, Entrypoint: "main.pkl"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Valid != tc.valid || !tc.valid && (got.Reason != host.ReasonInvalidConfig || !strings.Contains(got.Detail, "conflicts")) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A BindRoot that passes its checks changes nothing else about validation.
func TestValidateAcceptsBindRoot(t *testing.T) {
	root := project(t, map[string]string{"base.pkl": schema, "app/main.pkl": "amends \"../base.pkl\"\nconfig { services { [\"web\"] { image = \"busybox\" } } }"})
	got, err := host.Validate(context.Background(), pklOptions(t), host.Recipe{Root: root, Entrypoint: "app/main.pkl", BindRoot: t.TempDir()}, nil)
	if err != nil || !got.Valid {
		t.Fatal(got, err)
	}
}
