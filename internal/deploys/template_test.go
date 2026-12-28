package deploys

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// The template and stacks of dill/examples/templates, over two files.
const (
	baseTemplate = `open module base
extends "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"
import "dill:helpers" as dill

hidden cacheImage: ImageReference = "redis:7"
engine = "docker"
services { ["web"] { environment { ["TZ"] = dill.variable("ZONE", "America/Toronto") } } }
`
	plainStack = `amends "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"
name = "alone"
engine = "docker"
services { ["web"] { image = "busybox" } }
`
	webTemplate = `open module web
extends "base.pkl"

hidden appImage: ImageReference

services { ["web"] { image = appImage } }
`
)

func TestStacksOfATemplate(t *testing.T) {
	stack := func(name string) string {
		return "amends \"../shared/web.pkl\"\nname = \"" + name + "\"\nappImage = \"nginx:alpine\"\n"
	}
	r := newRepoRig(t, map[string]string{
		"shared/base.pkl": baseTemplate, "shared/main.pkl": webTemplate, "shared/web.pkl": webTemplate,
		"blog/compose.pkl": stack("blog"), "wiki/compose.pkl": stack("wiki"), "alone/compose.pkl": plainStack,
	})
	// The stack's modules are its own and its templates, whose variables are its.
	for name, want := range map[string][]string{"blog": {"blog/compose.pkl", "shared/base.pkl", "shared/web.pkl"}, "alone": {"alone/compose.pkl"}} {
		got, _, err := r.RepositoryModules(t.Context(), store.StackID(name), r.stacks.ReadEditorFile)
		if err != nil || !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
			t.Fatal(name, got, err)
		}
	}
	// An image that a template names is found there, by its path in the
	// repository, and one the stack's file names is not called shared.
	for ref, want := range map[string][]Place{"redis:7": {{"shared/base.pkl", 5}}, "nginx:alpine": nil} {
		if got, err := r.SharedImage(t.Context(), "blog", ref); err != nil || !slices.Equal(got, want) {
			t.Fatal(ref, got, err)
		}
	}
	both := []string{"blog", "wiki"}
	deploy := func() {
		t.Helper()
		for _, name := range []string{"alone", "blog", "wiki"} {
			if out, err := r.Run(t.Context(), store.StackID(name), "admin", hostdeploy.ActionUp, "", nil); err != nil || !out.Record.Succeeded() {
				t.Fatal(name, out.Record, err)
			}
		}
		if differs, unknown := r.changed(t); differs != nil || unknown != nil {
			t.Fatal("after a deploy:", differs, unknown)
		}
	}
	deploy()
	// A commit of the template alone, two steps up, changes each of its stacks.
	r.commit(map[string]string{"shared/base.pkl": strings.Replace(baseTemplate, "Toronto", "Halifax", 1)})
	if moved := r.sync(t); !slices.Equal(moved, both) {
		t.Fatal("a template changed:", moved)
	}
	if differs, unknown := r.changed(t); !slices.Equal(differs, both) || unknown != nil {
		t.Fatal("a template changed:", differs, unknown)
	}
	deploy()
}
