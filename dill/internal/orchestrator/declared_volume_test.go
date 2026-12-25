package orchestrator

import (
	"context"
	"github.com/umayr/brine/dill/internal/config"
	"testing"
)

type declarationFixture struct {
	v       *volumeEvidence
	creates int
}

func (f *declarationFixture) inspectDeclaration(context.Context, string) (*volumeEvidence, error) {
	return f.v, nil
}
func (f *declarationFixture) createDeclaration(_ context.Context, n, s string, d config.VolumeDeclaration) error {
	f.creates++
	f.v = &volumeEvidence{n, "local", d.DriverOptions, declarationLabels(s, d), ""}
	return nil
}

type declarationPlanner struct {
	Engine
	*declarationFixture
}

func (p declarationPlanner) PlanVolume(ctx context.Context, name, stack string, d config.VolumeDeclaration) (string, error) {
	return declared(ctx, p, name, stack, d, false)
}

// A volume that a move brings is planned as there, unless one of the name is
// there already that is not the stack's.
func TestAwaitingVolumes(t *testing.T) {
	f := new(declarationFixture)
	e := Awaiting{Engine: declarationPlanner{declarationFixture: f}, Volumes: []string{"db"}}
	m, x := config.VolumeDeclaration{Ownership: config.VolumeManaged}, config.VolumeDeclaration{Ownership: config.VolumeExternal}
	check := func(name string, d config.VolumeDeclaration, want string) {
		t.Helper()
		a, err := e.PlanVolume(context.Background(), name, "stack", d)
		if a != want || (err != nil) != (want == "") {
			t.Fatalf("%q %v, want %q", a, err, want)
		}
	}
	check("db", m, "reuse managed")
	check("db", x, "reuse external")
	check("other", m, "create managed")
	check("other", x, "")
	f.v = &volumeEvidence{name: "db", driver: "local", labels: declarationLabels("another", m)}
	check("db", m, "")
}

func TestDeclaredVolumeOwnership(t *testing.T) {
	f := new(declarationFixture)
	ctx := context.Background()
	m := config.VolumeDeclaration{Ownership: config.VolumeManaged, Labels: map[string]string{"project": "demo"}}
	x := config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "db"}
	check := func(d config.VolumeDeclaration, create bool, want string) {
		t.Helper()
		a, err := declared(ctx, f, "db", "stack", d, create)
		if a != want || (err != nil) != (want == "") {
			t.Fatalf("%q %v, want %q", a, err, want)
		}
	}
	check(x, true, "")
	check(m, false, "create managed")
	if f.creates != 0 {
		t.Fatal("preview or external created data")
	}
	check(m, true, "reuse managed")
	check(m, false, "reuse managed")
	f.v.labels["dill.stack"] = "other"
	check(m, true, "")
	check(x, false, "reuse external")
	if f.creates != 1 {
		t.Fatal("unexpected create count")
	}
}
