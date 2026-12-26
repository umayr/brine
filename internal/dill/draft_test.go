package dill

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const draftSchema = `module schema
class Service { image: String }
name: String = "app"
engine: String = "docker"
services: Mapping<String, Service> = new {}
output {
  value = new Dynamic { config { name = module.name; engine = module.engine; services = module.services } }
  renderer = new JsonRenderer {}
}
`

// What a draft must not reach is refused, and its error text holds no value it
// was not given.
func TestCheckDraftReachesNothing(t *testing.T) {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("Pkl unavailable")
	}
	const planted = "planted-value-of-the-server"
	t.Setenv("DILL_VAR_OTHER", planted)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte(planted), 0o600); err != nil {
		t.Fatal(err)
	}
	// Private folders are made beside this one, so a relative path finds it too.
	t.Setenv("TMPDIR", outside)
	r := New()
	r.InProcess = &host.ValidateOptions{PklPath: pkl}
	check := func(files map[string]string) host.Validation {
		t.Helper()
		files["schema.pkl"] = draftSchema
		got, err := r.CheckDraft(t.Context(), "app", "compose.pkl", files, map[string]string{"DILL_VAR_GIVEN": "given-value-1"})
		if err != nil {
			got.Detail = err.Error()
		}
		all := got.Detail
		for _, d := range got.Diagnostics {
			all += d.Message
		}
		if strings.Contains(all, planted) {
			t.Errorf("the answer has what it must not: %s", all)
		}
		return got
	}
	service := func(image string) string {
		return "amends \"schema.pkl\"\nservices { [\"web\"] { image = " + image + " } }\n"
	}
	if got := check(map[string]string{"compose.pkl": service(`read("env:DILL_VAR_GIVEN")`)}); !got.Valid || len(got.Needs) != 1 {
		t.Fatalf("got %+v", got)
	}
	for name, image := range map[string]string{
		"network":           `read("https://127.0.0.1:1/x").text`,
		"package":           `read("package://127.0.0.1:1/x@1.0.0#/x").text`,
		"built package":     `read("package://127.0.0.1:1/" + read("env:DILL_VAR_GIVEN") + "@1.0.0#/x").text`,
		"absolute file":     `read("file://` + outside + `/secret").text`,
		"relative file":     `read("../../secret").text`,
		"variable":          `read("env:DILL_VAR_OTHER")`,
		"process variable":  `read("env:HOME")`,
		"property":          `read("prop:x")`,
		"thrown":            `throw("x" + (read?("env:DILL_VAR_OTHER") ?? "absent"))`,
		"thrown file":       `throw("x" + (read?("file://` + outside + `/secret")?.text ?? "absent"))`,
		"thrown given":      `throw(read("env:DILL_VAR_GIVEN"))`,
		"imported":          `import("file://` + outside + `/secret").x`,
		"imported anywhere": `import("../../secret").x`,
	} {
		got := check(map[string]string{"compose.pkl": service(image)})
		if got.Valid {
			t.Errorf("%s: passed", name)
		}
		if strings.Contains(got.Detail, "given-value-1") {
			t.Errorf("%s: %s", name, got.Detail)
		}
	}
	// read? is null, or refused; never the value.
	for name, image := range map[string]string{
		"variable": `read?("env:DILL_VAR_OTHER") ?? "absent"`,
		"glob":     `read*("env:*").keys.join(",") + ":x"`,
	} {
		got := check(map[string]string{"compose.pkl": service(image)})
		for _, need := range got.Needs {
			if strings.Contains(need.Value, "OTHER") || strings.Contains(need.Value, planted) {
				t.Errorf("%s: %+v", name, got)
			}
		}
	}
	if left, err := filepath.Glob(filepath.Join(outside, "brine-draft-*")); err != nil || len(left) != 0 {
		t.Errorf("left %v %v", left, err)
	}
}

func TestCheckDraftNeedsTheHostPackage(t *testing.T) {
	if _, err := New().CheckDraft(t.Context(), "app", "compose.pkl", nil, nil); err == nil {
		t.Fatal("checked without Dill")
	}
}
