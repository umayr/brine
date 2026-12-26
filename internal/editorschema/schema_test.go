// Package editorschema holds schema.json, the data that the stack editor's
// suggestions, help and quick checks work from. reflect.pkl makes it of
// dill/dill.pkl, and the editor bundle holds it.
package editorschema

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"testing"
)

var update = flag.Bool("update", false, "rewrite schema.json from dill/dill.pkl")

func TestBuiltSchemaMatchesDill(t *testing.T) {
	pkl := os.Getenv("PKL")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	cmd := exec.Command(pkl, "eval", "--no-project", "reflect.pkl")
	cmd.Stderr = os.Stderr
	got, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("schema.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	built, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, built) {
		t.Fatal("schema.json is stale: run `make schema` and `npm run build:web`, and commit both")
	}
}

// The editor's help is the schema's own comments, so every setting needs one.
func TestEverySettingIsDocumented(t *testing.T) {
	var schema struct {
		Classes map[string]struct {
			Props map[string]struct {
				Doc   string
				Fixed bool
			}
		}
	}
	built, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(built, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Classes) == 0 {
		t.Fatal("no classes")
	}
	for class, c := range schema.Classes {
		for name, p := range c.Props {
			if p.Doc == "" && !p.Fixed {
				t.Errorf("%s.%s has no doc comment in dill/dill.pkl", class, name)
			}
		}
	}
}
