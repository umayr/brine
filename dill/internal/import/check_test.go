package importer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

var amendsLine = regexp.MustCompile(`\Aamends "[^\n]*"`)

// findPkl is the pinned Pkl: PKL, else the one in PATH.
var findPkl = sync.OnceValues(func() (string, error) {
	pkl, err := exec.LookPath(cmp.Or(os.Getenv("PKL"), "pkl"))
	if err != nil {
		return "", errors.New("pinned pkl not installed; set PKL")
	}
	pin, err := os.ReadFile(filepath.Join("..", "loader", "pkl-toolchain.json"))
	if err != nil {
		return "", err
	}
	var toolchain struct{ Version string }
	if json.Unmarshal(pin, &toolchain) != nil || toolchain.Version == "" {
		return "", errors.New("invalid Pkl toolchain pin")
	}
	version, err := exec.Command(pkl, "--version").Output()
	if err != nil || !strings.HasPrefix(string(version), "Pkl "+toolchain.Version+" ") {
		return "", errors.New("pkl is not the pinned version " + toolchain.Version + "; set PKL")
	}
	return pkl, nil
})

var (
	opened = regexp.MustCompile(`([{=(])\n *`)
	closed = regexp.MustCompile(`,?\n *([})])`)
	broken = regexp.MustCompile(`\n *`)
)

// has is whether the recipe holds want, as written or with its blocks on one
// line.
func has(recipe, want string) bool {
	flat := broken.ReplaceAllString(closed.ReplaceAllString(opened.ReplaceAllString(recipe, "$1 "), " $1"), "; ")
	return strings.Contains(recipe, want) || strings.Contains(flat, want)
}

// writeRecipe writes a recipe to a folder of its own, amending this build's
// schema, which is where dill:helpers is found.
func writeRecipe(t *testing.T, recipe []byte) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "compose.pkl")
	if err := os.WriteFile(file, amendsLine.ReplaceAll(recipe, []byte(`amends "dill:schema"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// evalWith loads a recipe with exactly the given variables of the stack, and
// returns what Pkl printed, or what Dill said.
func evalWith(t *testing.T, pkl, file string, variables ...string) ([]byte, error) {
	t.Helper()
	c := &config.Confined{Pkl: pkl, Root: filepath.Dir(file), Variables: map[string]string{}}
	for _, v := range variables {
		name, value, _ := strings.Cut(v, "=")
		c.Variables["DILL_VAR_"+name] = value
	}
	if _, err := c.Load(context.Background(), file); err != nil {
		return []byte(err.Error()), err
	}
	return c.Output, nil
}

// formatted fails for a recipe that pkl format would change.
func formatted(t *testing.T, pkl, file string) {
	t.Helper()
	if out, err := exec.Command(pkl, "format", file).CombinedOutput(); err != nil {
		recipe, _ := os.ReadFile(file)
		t.Errorf("pkl format changes the recipe: %v\n%s\nwritten:\n%s", err, out, recipe)
	}
}

// checked holds a recipe to what every one is: pkl format changes nothing in
// it, and Dill loads it against the schema, with a value for each variable it
// needs. Without the pinned Pkl nothing is checked.
func checked(t *testing.T, result Result) {
	t.Helper()
	pkl, err := findPkl()
	if err != nil {
		if os.Getenv("PKL") != "" {
			t.Fatal(err)
		}
		return
	}
	recipe := string(result.Pkl)
	var variables []string
	for i, v := range result.Variables {
		value, given := result.Values[v.Name]
		switch {
		case given:
		case !v.Required:
			continue
		case regexp.MustCompile(`folder\(\s*"` + v.Name + `"`).MatchString(recipe):
			value = "/srv/" + strings.ToLower(v.Name)
		case strings.Contains(recipe, `dill.required("`+v.Name+`").toInt()`):
			value = fmt.Sprint(1000 + i)
		default:
			value = "1" // a text, a part of a number or an image tag
		}
		variables = append(variables, v.Name+"="+value)
	}
	file := writeRecipe(t, result.Pkl)
	formatted(t, pkl, file)
	if out, err := evalWith(t, pkl, file, variables...); err != nil {
		t.Errorf("the recipe does not load: %s\n%s", out, recipe)
	}
}

// Convert is ConvertReport without options, for the recipe alone.
func Convert(t *testing.T, r io.Reader, schema string) ([]byte, error) {
	t.Helper()
	return convertWith(t, r, schema, Options{})
}

func convertWith(t *testing.T, r io.Reader, schema string, opts Options) ([]byte, error) {
	t.Helper()
	result, err := convertChecked(t, r, schema, opts)
	return result.Pkl, err
}

func convertChecked(t *testing.T, r io.Reader, schema string, opts Options) (Result, error) {
	t.Helper()
	result, err := ConvertReport(r, schema, opts)
	if err == nil {
		checked(t, result)
	}
	return result, err
}
