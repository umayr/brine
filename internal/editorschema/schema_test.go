package editorschema

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	module, err := filepath.Abs("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Reflect(context.Background(), pkl, t.TempDir(), (&url.URL{Scheme: "file", Path: module}).String())
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("schema.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(got, Built) {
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
	if err := json.Unmarshal(Built, &schema); err != nil {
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
