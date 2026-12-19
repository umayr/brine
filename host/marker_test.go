//go:build linux || darwin

package host_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/dill/host"
)

func TestOpenLeavesStateMarker(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []host.EngineKind{host.Docker, host.Podman} {
		t.Run(string(kind), func(t *testing.T) {
			engine := newFakeEngine(t)
			options := engineOptions(t, kind, engine.Socket)
			open := func() error {
				h, err := host.Open(ctx, options)
				if err == nil {
					h.Close()
				}
				return err
			}
			if err := open(); err != nil {
				t.Fatal(err)
			}
			marker := func() (string, map[string]string) {
				t.Helper()
				engine.mu.Lock()
				defer engine.mu.Unlock()
				if len(engine.volumes) != 1 {
					t.Fatal("want one volume, have", engine.volumes)
				}
				for name, labels := range engine.volumes {
					return name, labels
				}
				return "", nil
			}
			name, labels := marker()
			if !strings.HasPrefix(name, "dill-state-") || labels["dill.state-marker"] != "1" || labels["dill.state-dir"] != options.StateDir ||
				labels["dill.state-uid"] != strconv.Itoa(os.Geteuid()) || len(labels["dill.state-token"]) != 64 {
				t.Fatal(name, labels)
			}
			// Opening again leaves the same marker.
			if err := open(); err != nil {
				t.Fatal(err)
			}
			if again, againLabels := marker(); again != name || againLabels["dill.state-token"] != labels["dill.state-token"] {
				t.Fatal(again, againLabels)
			}
			// A marker that names the folder wrongly is replaced, and a deleted one comes back.
			engine.set(func() {
				engine.volumes[name] = map[string]string{"dill.state-marker": "1", "dill.state-token": "stale"}
			})
			if err := open(); err != nil {
				t.Fatal(err)
			}
			if _, replaced := marker(); replaced["dill.state-token"] != labels["dill.state-token"] {
				t.Fatal(replaced)
			}
			engine.set(func() { delete(engine.volumes, name) })
			if err := open(); err != nil {
				t.Fatal(err)
			}
			marker()
			// A volume of that name that is not a marker is left alone, and Open fails.
			engine.set(func() { engine.volumes[name] = map[string]string{"owner": "someone"} })
			if err := open(); err == nil {
				t.Fatal("opened over a volume that is not a marker")
			}
			if _, kept := marker(); kept["owner"] != "someone" {
				t.Fatal(kept)
			}
		})
	}
}
