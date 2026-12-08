//go:build linux

package secrets

import (
	"context"
	"github.com/umayr/brine/internal/testutil/infisicalfixture"
	"os"
	"testing"
)

func TestDisposableInfisical(t *testing.T) {
	if os.Getenv("BRINE_DISPOSABLE_INFISICAL_SETUP") == "" {
		t.Skip("requires disposable, uninitialized Infisical namespace")
	}
	f := infisicalfixture.Start(t)
	registry, err := New(Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{"fixture": {Infisical: &InfisicalConfig{Endpoint: f.Endpoint, ProjectID: f.ProjectID, Environment: "dev", Folder: "/", ClientIDFile: FileRef{Path: f.ClientIDFile}, ClientSecretFile: FileRef{Path: f.ClientSecretFile}}}}})
	if err != nil {
		t.Fatal(err)
	}
	sel := Selector{Version: SchemaVersion, Connection: "fixture", Infisical: &InfisicalSelector{Folder: "/", Key: "BRINE_FIXTURE", Revision: 1}}
	assertAcquisition(t, registry, context.Background(), sel, f.Value, nil)
	// A revision-1 read against a single-version provider cannot establish
	// that a pinned consumer survives rotation. Change the real upstream value.
	rotated := f.Rotate()
	sel.Infisical.Revision = 0
	assertAcquisition(t, registry, context.Background(), sel, rotated, nil)
	sel.Infisical.Revision = 2
	assertAcquisition(t, registry, context.Background(), sel, rotated, nil)
	sel.Infisical.Revision = 1
	assertAcquisition(t, registry, context.Background(), sel, f.Value, nil)
	t.Log("real rotation: latest and revision 2 return new value; revision 1 retains original")
	sel.Infisical.Key = "BRINE_MISSING"
	assertAcquisition(t, registry, context.Background(), sel, "", ErrNotFound)
	f.Revoke()
	sel.Infisical.Key = "BRINE_FIXTURE"
	assertAcquisition(t, registry, context.Background(), sel, "", ErrDenied)
}
