package dill

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/dill/host"
)

const inProcessStack = "brine-parity"

// Synthetic recipes that every validation path must answer alike.
var inProcessCases = map[string]string{
	"valid": `amends "dill.pkl"
config {
  name = "brine-parity"
  engine = "docker"
  services {
    ["web"] { image = "nginx:alpine" }
  }
}
`,
	"syntax": "broken =\n",
	"type": `amends "dill.pkl"
config {
  name = "brine-parity"
  engine = "docker"
  services {
    ["web"] { image = 42 }
  }
}
`,
	"names": `amends "dill.pkl"
config {
  name = "brine-parity"
  engine = "docker"
  services {
    ["a"] { image = "nginx:alpine"; containerName = "same" }
    ["b"] { image = "nginx:alpine"; containerName = "same" }
  }
}
`,
	// Container names are checked against the name Brine deploys the stack
	// as, not the recipe's own name.
	"stack clash": `amends "dill.pkl"
config {
  name = "recipe-name"
  engine = "docker"
  services {
    ["web"] { image = "nginx:alpine" }
    ["proxy"] { image = "nginx:alpine"; containerName = "brine-parity_web" }
  }
}
`,
	"recipe name unused": `amends "dill.pkl"
config {
  name = "recipe-name"
  engine = "docker"
  services {
    ["web"] { image = "nginx:alpine" }
    ["proxy"] { image = "nginx:alpine"; containerName = "recipe-name_web" }
  }
}
`,
	"secrets": `amends "dill.pkl"
config {
  name = "brine-parity"
  engine = "docker"
  secrets { new { name = "token" } }
  services {
    ["web"] {
      image = "nginx:alpine"
      secrets { new { name = "token"; target = "/run/secrets/token" } }
    }
  }
}
`,
	"variable": `amends "dill.pkl"
config {
  name = "brine-parity"
  engine = "docker"
  services {
    ["web"] { image = read("env:BRINE_VAR_PARITY_IMAGE") }
  }
}
`,
}

// inProcessProject writes the Dill schema beside a compose.pkl and returns the
// entrypoint's path.
func inProcessProject(t *testing.T, schema, text string) string {
	t.Helper()
	data, err := os.ReadFile(schema)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dill.pkl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "compose.pkl")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func inProcessRunner(t *testing.T, pkl string) *Runner {
	t.Helper()
	r := New("dill-is-not-run")
	r.ResolveStack = func(string) (string, error) { return inProcessStack, nil }
	r.InProcess = &host.ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
	return r
}

// inProcessSchema is the Dill schema the tests amend: the released one when
// given, else the one in the Dill module Brine builds with.
func inProcessSchema(t *testing.T) string {
	t.Helper()
	if schema := os.Getenv("BRINE_TEST_DILL_SCHEMA"); schema != "" {
		return schema
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
	if err != nil {
		t.Skipf("the Dill module's schema is unavailable: %v", err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), "dill.pkl")
}

func inProcessPkl(t *testing.T) string {
	t.Helper()
	pkl, err := resolveIntegrationPkl()
	if err != nil {
		t.Skip(err)
	}
	return pkl
}

func TestInProcessValidation(t *testing.T) {
	pkl, schema := inProcessPkl(t), inProcessSchema(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("valid", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["valid"])
		r := inProcessRunner(t, pkl)
		if err := r.Validate(ctx, path); err != nil {
			t.Fatal(err)
		}
		if err := r.ValidateContent(ctx, path, inProcessCases["valid"]); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a draft is located in the entrypoint and nothing is written", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["valid"])
		err := inProcessRunner(t, pkl).ValidateContent(ctx, path, inProcessCases["type"])
		var evaluation *EvaluatorError
		if !errors.As(err, &evaluation) || len(evaluation.Diagnostics) == 0 {
			t.Fatalf("got %v", err)
		}
		if !slices.ContainsFunc(evaluation.Diagnostics, func(d Diagnostic) bool { return d.File == "compose.pkl" && d.Line == 6 }) {
			t.Fatalf("diagnostics %+v", evaluation.Diagnostics)
		}
		entries, _ := os.ReadDir(filepath.Dir(path))
		if len(entries) != 2 {
			t.Fatalf("files left beside the entrypoint: %v", entries)
		}
		if saved, _ := os.ReadFile(path); string(saved) != inProcessCases["valid"] {
			t.Fatal("the draft was saved")
		}
	})
	t.Run("an invalid configuration is not located", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["names"])
		err := inProcessRunner(t, pkl).Validate(ctx, path)
		var evaluation *EvaluatorError
		if err == nil || errors.As(err, &evaluation) || !strings.Contains(err.Error(), "same") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("container names are checked against the stack Brine deploys", func(t *testing.T) {
		r := inProcessRunner(t, pkl)
		if err := r.Validate(ctx, inProcessProject(t, schema, inProcessCases["stack clash"])); err == nil || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("clash with the deployed stack's container: %v", err)
		}
		if err := r.Validate(ctx, inProcessProject(t, schema, inProcessCases["recipe name unused"])); err != nil {
			t.Fatalf("the recipe's own name was used: %v", err)
		}
	})
	t.Run("a Git stack in a subfolder is checked under its stack name", func(t *testing.T) {
		// The recipe sits in apps/web, whose derived name would be web, but the
		// CLI deploys the stack as its Brine name, so that is the name Validate
		// must use.
		st, err := store.NewFSStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		repo, err := st.RepoDir("brine-parity")
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(repo, "apps", "web")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(schema)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dill.pkl"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "compose.pkl"), []byte(inProcessCases["valid"]), 0o600); err != nil {
			t.Fatal(err)
		}
		stack, err := st.CreateFromGit("brine-parity", &store.GitSource{URL: "https://example.invalid/repo.git", Folder: "apps/web"}, "compose.pkl")
		if err != nil {
			t.Fatal(err)
		}
		if stack.PklPath != filepath.Join(dir, "compose.pkl") {
			t.Fatalf("the recipe is not in the subfolder: %s", stack.PklPath)
		}
		r := inProcessRunner(t, pkl)
		r.ResolveStack = func(path string) (string, error) {
			if path != stack.PklPath {
				return "", errors.New("unknown stack")
			}
			return stack.Name, nil
		}
		write := func(text string) {
			t.Helper()
			if err := os.WriteFile(stack.PklPath, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(inProcessCases["stack clash"])
		if err := r.Validate(ctx, stack.PklPath); err == nil || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("clash with the stack's container: %v", err)
		}
		write(strings.ReplaceAll(inProcessCases["recipe name unused"], "recipe-name_web", "web_web"))
		if err := r.Validate(ctx, stack.PklPath); err != nil {
			t.Fatalf("the folder's name was used: %v", err)
		}
	})
	t.Run("variables are the stack's and their values are not shown", func(t *testing.T) {
		data := t.TempDir()
		st, err := store.NewFSStore(data)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Create(inProcessStack, "config {}"); err != nil {
			t.Fatal(err)
		}
		vars, err := configvars.New(data, st)
		if err != nil {
			t.Fatal(err)
		}
		path := inProcessProject(t, schema, inProcessCases["variable"])
		r := inProcessRunner(t, pkl)
		if err := r.Validate(ctx, path); err == nil {
			t.Fatal("an unset variable was read")
		}
		r.Variables = vars
		if err := vars.Set(inProcessStack, "PARITY_IMAGE", "nginx:alpine", false); err != nil {
			t.Fatal(err)
		}
		if err := r.Validate(ctx, path); err != nil {
			t.Fatalf("with the stack's variable: %v", err)
		}
		// An image reference cannot hold a space, so Pkl quotes the value.
		if err := vars.Set(inProcessStack, "PARITY_IMAGE", "synthetic canary-value", false); err != nil {
			t.Fatal(err)
		}
		err = r.Validate(ctx, path)
		if err == nil || strings.Contains(err.Error(), "canary-value") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("an import from outside the folder fails", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["valid"])
		outside := filepath.Join(filepath.Dir(filepath.Dir(path)), "outside.pkl")
		if err := os.WriteFile(outside, []byte("image = \"nginx:alpine\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(outside) })
		text := strings.Replace(inProcessCases["valid"], `"nginx:alpine"`, `import("../outside.pkl").image`, 1)
		err := inProcessRunner(t, pkl).ValidateContent(ctx, path, text)
		if err == nil {
			t.Fatal("an import from outside the project was evaluated")
		}
		// Brine's words: the stack's folder and the import.
		if want := "The recipe reads a file outside its stack's folder, " + filepath.Dir(path) + ", in: "; !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "../outside.pkl") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("format", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["valid"])
		r := inProcessRunner(t, pkl)
		formatted, err := r.Fmt(ctx, path, "config {\n      name = \"x\"\n}\n")
		if err != nil || formatted != "config {\n  name = \"x\"\n}\n" {
			t.Fatalf("formatted %q, %v", formatted, err)
		}
		if _, err := r.Fmt(ctx, path, "config {\n"); err == nil {
			t.Fatal("broken text was formatted")
		}
	})
}

// The checks in front of the dill program stay in front of Dill's host
// package: a refused file is never evaluated.
func TestInProcessValidationKeepsTheChecks(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	pkl := filepath.Join(t.TempDir(), "pkl")
	if err := os.WriteFile(pkl, []byte("#!/bin/sh\ntouch "+ran+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, []byte("config {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	for name, configure := range map[string]func(*Runner){
		"source":        func(r *Runner) { r.CheckSource = func(string) error { return refused } },
		"secret record": func(r *Runner) { r.BeforeLegacyValidate = func(context.Context, string) error { return refused } },
		"stack":         func(r *Runner) { r.ResolveStack = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := inProcessRunner(t, pkl)
			configure(r)
			for call, validate := range map[string]func() error{
				"file":  func() error { return r.Validate(context.Background(), path) },
				"draft": func() error { return r.ValidateContent(context.Background(), path, "config {}\n") },
			} {
				if err := validate(); err == nil || (name != "stack" && !errors.Is(err, refused)) {
					t.Errorf("%s: %v", call, err)
				}
			}
			if name == "source" {
				if _, err := r.Fmt(context.Background(), path, "config {}\n"); !errors.Is(err, refused) {
					t.Errorf("format: %v", err)
				}
			}
			if _, err := os.Stat(ran); !os.IsNotExist(err) {
				t.Fatal("Pkl ran for a refused file")
			}
		})
	}
}

func TestInProcessErrorWording(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&host.Error{Reason: host.ReasonEvaluationFailed, Detail: "Pkl said no"}, "Pkl said no"},
		{&host.Error{Reason: host.ReasonTimeout}, "Dill took too long to validate"},
		{&host.Error{Reason: host.ReasonCancelled}, "stopped before Dill could validate"},
		{&host.Error{Reason: host.ReasonInvalidRequest, Detail: "Entrypoint leads outside Root"}, "Dill cannot validate this file: Entrypoint leads outside Root"},
		{&host.Error{Reason: host.ReasonInternal, Detail: "boom"}, "Dill could not validate: boom"},
		{&host.Error{Reason: host.ReasonInternal}, "Dill could not validate (internal)"},
		{errors.New("other"), "Dill could not validate"},
	} {
		if got := inProcessError("validate", c.err).Error(); got != c.want {
			t.Errorf("%v: got %q, want %q", c.err, got, c.want)
		}
	}
}

// Dill's host package answers as the released dill program does for the same
// files, so moving the editor to it changes nothing Dill reports.
func TestInProcessMatchesReleasedDill(t *testing.T) {
	binary, schema := os.Getenv("BRINE_TEST_DILL"), os.Getenv("BRINE_TEST_DILL_SCHEMA")
	if binary == "" || schema == "" {
		t.Skip("set BRINE_TEST_DILL and BRINE_TEST_DILL_SCHEMA to opt in")
	}
	pkl := inProcessPkl(t)
	t.Setenv("DILL_PKL_PATH", pkl)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	program := func(t *testing.T) *Runner {
		r := New(binary)
		r.PklBinary = pkl
		r.Engine = "docker"
		r.Socket = filepath.Join(t.TempDir(), "nonexistent-disposable.sock")
		r.SecretsDir = t.TempDir()
		r.ResolveStack = func(string) (string, error) { return inProcessStack, nil }
		return r
	}
	same := func(t *testing.T, call string, released, inProcess error) {
		t.Helper()
		t.Logf("%s:\n  dill program: %v\n  in process:   %v", call, released, inProcess)
		if (released == nil) != (inProcess == nil) {
			t.Fatalf("%s: dill program %v, in process %v", call, released, inProcess)
		}
		if released == nil {
			return
		}
		var a, b *EvaluatorError
		errors.As(released, &a)
		errors.As(inProcess, &b)
		if (a == nil) != (b == nil) {
			t.Fatalf("%s: located differently: dill program %#v, in process %#v", call, released, inProcess)
		}
		if a == nil {
			if released.Error() != inProcess.Error() {
				t.Fatalf("%s: messages differ", call)
			}
			return
		}
		if !reflect.DeepEqual(a.Diagnostics, b.Diagnostics) {
			t.Fatalf("%s: locations differ: dill program %+v, in process %+v", call, a.Diagnostics, b.Diagnostics)
		}
	}
	for name, text := range inProcessCases {
		t.Run(name, func(t *testing.T) {
			path := inProcessProject(t, schema, text)
			same(t, "file", program(t).Validate(ctx, path), inProcessRunner(t, pkl).Validate(ctx, path))
			draftPath := inProcessProject(t, schema, inProcessCases["valid"])
			same(t, "draft", program(t).ValidateContent(ctx, draftPath, text), inProcessRunner(t, pkl).ValidateContent(ctx, draftPath, text))
		})
	}
	t.Run("format", func(t *testing.T) {
		path := inProcessProject(t, schema, inProcessCases["valid"])
		for _, text := range []string{"config {\n      name = \"x\"\n}\n", inProcessCases["names"], "config {\n"} {
			released, releasedErr := program(t).Fmt(ctx, path, text)
			inProcess, inProcessErr := inProcessRunner(t, pkl).Fmt(ctx, path, text)
			if released != inProcess || (releasedErr == nil) != (inProcessErr == nil) {
				t.Fatalf("format %q: dill program %q, %v; in process %q, %v", text, released, releasedErr, inProcess, inProcessErr)
			}
		}
	})
}
