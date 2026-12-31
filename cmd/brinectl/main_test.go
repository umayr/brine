package main

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// brinectl is a small program: of Brine's module it links its own package only,
// so no Dill, engine, server or store, and of others golang.org/x.
func TestBrinectlLinksNothingOfTheServer(t *testing.T) {
	const module = "github.com/umayr/brine/"
	allowed := []string{module + "cmd/brinectl", module + "internal/cli"}
	for _, system := range []string{"linux", "darwin"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
		cmd.Env = append(cmd.Environ(), "GOOS="+system, "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(system, err)
		}
		linked := strings.Fields(string(out))
		for _, p := range linked {
			if !slices.Contains(allowed, p) && !strings.HasPrefix(p, "golang.org/x/") {
				t.Errorf("%s: links %s", system, p)
			}
		}
		if !slices.Contains(linked, module+"internal/cli") {
			t.Errorf("%s: the list is not of brinectl: %v", system, linked)
		}
	}
}
