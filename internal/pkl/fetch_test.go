package pkl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// What asks for a schema chooses among Brine's own, and never gets anything of
// its own evaluated with the network.
func TestFetchSchemaAsksOnlyForItsOwn(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	stub := filepath.Join(dir, "pkl")
	script := "#!/bin/sh\necho run >> '" + log + "'\nfor f; do :; done\ncat \"$f\" >> '" + log + "' 2>/dev/null\nexit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	options := host.ValidateOptions{PklPath: stub, PklCacheDir: filepath.Join(dir, "cache")}
	runs := func() int {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "agent-wrote") {
			t.Fatal("a draft's text was evaluated")
		}
		return strings.Count(string(data), "run\n")
	}
	for _, text := range []string{"", `amends "package://pkg.ushd.ca/dill@9.9.9#/dill.pkl"`, `amends "package://example.test/dill@` + PublishedSchema + `#/dill.pkl"`, "// " + SchemaURI} {
		FetchSchema(t.Context(), options, text+"\nlocal x = \"agent-wrote\"")
	}
	if n := runs(); n != 0 {
		t.Fatal(n)
	}
	own := `amends "` + SchemaURI + "\"\nlocal x = \"agent-wrote\""
	FetchSchema(t.Context(), options, own)
	first := runs()
	FetchSchema(t.Context(), options, own) // one that failed is left alone for a while
	if first == 0 || runs() != first {
		t.Fatal(first, runs())
	}
}
