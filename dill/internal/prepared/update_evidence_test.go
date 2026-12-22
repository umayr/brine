package prepared

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

type evidenceFixture struct {
	input      UpdateInput
	preview    preflight.Result
	owned      operation.ManagedExpectation
	containers []ContainerEvidence
	images     []ImageEvidence
}

func fixtureEvidence(t *testing.T) evidenceFixture {
	t.Helper()
	id := func(symbol string) string { return strings.Repeat(symbol, 64) }
	digest := func(symbol string) string { return "sha256:" + id(symbol) }
	p := preflight.NewResult("op_"+strings.Repeat("a", 32), "up")
	p.Target = &preflight.Target{Engine: "docker", EndpointDigest: digest("b"), QualifiedIdentityDigest: digest("c")}
	p.Stack, p.Outcome, p.CoordinationEffects = "stack", "succeeded", "written"
	input, selection := digest("d"), digest("e")
	p.InputDigest, p.SelectionDigest = &input, &selection
	p.Resources = []preflight.Resource{
		{Kind: "container", Name: "stack_web", Identity: id("1"), IdentityKind: "immutable-id", Presence: "present", Action: "recreate", Retention: "not-applicable"},
		{Kind: "network", Name: "stack", Identity: id("2"), IdentityKind: "immutable-id", Presence: "present", Action: "ensure", Retention: "preserve"},
		{Kind: "container", Name: "stack_api", Identity: id("3"), IdentityKind: "immutable-id", Presence: "present", Action: "recreate", Retention: "not-applicable"},
	}
	var err error
	p.Coverage, err = preflight.CoverageFor(p.Resources)
	if err != nil || p.Validate(0) != nil {
		t.Fatal("invalid synthetic qualified preview")
	}
	owned := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{}}
	for _, r := range p.Resources {
		owned.Resources = append(owned.Resources, operation.ManagedResource{Kind: r.Kind, Name: r.Name, ID: r.Identity})
	}
	i, err := ProjectUpdateInput(fixtureConfig(), "stack")
	if err != nil {
		t.Fatal(err)
	}
	return evidenceFixture{i, p, owned, []ContainerEvidence{{id("1"), true}, {id("3"), true}}, []ImageEvidence{{pinned, digest("f"), true}}}
}

func TestBindUpdateRetainsExactSortedIdentities(t *testing.T) {
	f := fixtureEvidence(t)
	r, err := BindUpdate(f.input, f.preview, f.owned, f.containers, f.images)
	if err != nil || len(r.Replacements) != 2 || r.NetworkID != strings.Repeat("2", 64) || r.Replacements[0].Service != "api" || r.Replacements[0].OldID != strings.Repeat("3", 64) || r.Replacements[0].ImageID != f.images[0].ID {
		t.Fatal("failed to project exact evidence", err)
	}
	original := r.Target
	f.preview.Target.QualifiedIdentityDigest = "changed"
	f.images[0].ID = "changed"
	if r.Target != original || r.Replacements[0].ImageID == "changed" {
		t.Fatal("projection retained mutable evidence")
	}
}

func TestBindUpdateRejectsInexactEvidence(t *testing.T) {
	for name, mutate := range map[string]func(*evidenceFixture){
		"wrong target kind":               func(f *evidenceFixture) { f.preview.Target.Engine = "podman" },
		"old container from another head": func(f *evidenceFixture) { f.owned.Resources[0].ID = strings.Repeat("0", 64) },
		"old container mount":             func(f *evidenceFixture) { f.containers[0].MountFree = false },
		"new image mount":                 func(f *evidenceFixture) { f.images[0].MountFree = false },
		"missing image":                   func(f *evidenceFixture) { f.images = nil },
		"wrong image reference": func(f *evidenceFixture) {
			f.images[0].Reference = "docker.io/library/other@sha256:" + strings.Repeat("a", 64)
		},
		"malformed image id":         func(f *evidenceFixture) { f.images[0].ID = "alpine:latest" },
		"mixed actions":              func(f *evidenceFixture) { f.preview.Resources[0].Action = "ensure-started" },
		"missing network":            func(f *evidenceFixture) { f.preview.Resources = f.preview.Resources[:1] },
		"wrong service mapping":      func(f *evidenceFixture) { f.input.Services[0].ContainerName = "stack_web" },
		"missing container evidence": func(f *evidenceFixture) { f.containers[0].ID = strings.Repeat("a", 64) },
		"cross-stack":                func(f *evidenceFixture) { f.input.Stack = "different" },
	} {
		t.Run(name, func(t *testing.T) {
			f := fixtureEvidence(t)
			mutate(&f)
			r, err := BindUpdate(f.input, f.preview, f.owned, f.containers, f.images)
			if !errors.Is(err, ErrEvidence) || r.Replacements != nil || r.NetworkID != "" {
				t.Fatal("invalid input retained prepared evidence")
			}
		})
	}
}
