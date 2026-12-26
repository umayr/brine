//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func TestOpenLeavesStateMarker(t *testing.T) {
	t.Parallel()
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

// Apply leaves the marker again before it takes the stack's lock, and declines
// on an engine that refuses it.
func TestApplyRestoresStateMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine := newFakeEngine(t)
	h, err := host.Open(ctx, engineOptions(t, host.Docker, engine.Socket))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	var name string
	engine.set(func() {
		for volume := range engine.volumes {
			name = volume
		}
		delete(engine.volumes, name)
	})
	stop := host.Request{Action: host.Stop, Stack: "app"}
	// The fake engine lists no containers, so Apply ends after the marker; what
	// matters is that the marker is back.
	h.Apply(ctx, host.ApplyRequest{RequestID: strings.Repeat("1", 32), Request: stop, Digest: "d"}, nil)
	engine.mu.Lock()
	restored := engine.volumes[name]["dill.state-marker"] == "1"
	engine.mu.Unlock()
	if !restored {
		t.Fatal("Apply did not leave the marker again")
	}
	engine.set(func() { engine.volumes[name] = map[string]string{"owner": "someone"} })
	res, err := h.Apply(ctx, host.ApplyRequest{RequestID: strings.Repeat("2", 32), Request: stop, Digest: "d"}, nil)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonEngineUnavailable || res.Outcome != host.OutcomeDeclined {
		t.Fatal(res, err)
	}
}

// Reading a marker and creating it are two calls, and another program can leave
// one of the same name in between: another deploy of this Host after the volume
// was pruned, or a second Brine whose state folder has the same path. Neither is
// a reason to decline: the same marker is the marker, another's is replaced as
// it always was, and a volume that is not a marker is still left alone.
func TestMarkerLeftByAnotherInBetweenDeclinesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stop := host.Request{Action: host.Stop, Stack: "app"}
	for _, kind := range []host.EngineKind{host.Docker, host.Podman} {
		t.Run(string(kind), func(t *testing.T) {
			engine := newFakeEngine(t)
			h, err := host.Open(ctx, engineOptions(t, kind, engine.Socket))
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			var name string
			var ours map[string]string
			engine.set(func() {
				for volume, labels := range engine.volumes {
					name, ours = volume, labels
				}
			})
			others := map[string]string{"dill.state-marker": "1", "dill.state-dir": ours["dill.state-dir"], "dill.state-token": "another"}
			request := 0
			// apply removes the marker, as a prune does, and has rival act as this
			// request's create arrives.
			apply := func(rival func()) (host.Result, error) {
				t.Helper()
				request++
				engine.set(func() {
					delete(engine.volumes, name)
					engine.beforeCreate, engine.creates = rival, 0
				})
				return h.Apply(ctx, host.ApplyRequest{RequestID: strings.Repeat(strconv.Itoa(request), 32), Request: stop, Digest: "d"}, nil)
			}
			marker := func() map[string]string {
				engine.mu.Lock()
				defer engine.mu.Unlock()
				return engine.volumes[name]
			}
			declined := func(res host.Result, err error) bool {
				var failure *host.Error
				return res.Outcome == host.OutcomeDeclined && errors.As(err, &failure) && failure.Reason == host.ReasonEngineUnavailable
			}

			// Another deploy of this Host left the same marker first.
			if res, err := apply(func() { engine.volumes[name] = ours }); declined(res, err) || marker()["dill.state-token"] != ours["dill.state-token"] {
				t.Fatal("the same marker, left first by another request:", res, err, marker())
			}
			// Another program left its own: it is replaced, not kept in silence.
			if res, err := apply(func() { engine.volumes[name] = others }); declined(res, err) || marker()["dill.state-token"] != ours["dill.state-token"] {
				t.Fatal("another folder's marker, left in between:", res, err, marker())
			}
			// It left one and removed it again before this request looked.
			res, err := apply(func() {
				engine.volumes[name] = others
				engine.beforeCreate = func() { delete(engine.volumes, name) }
			})
			if declined(res, err) || marker()["dill.state-token"] != ours["dill.state-token"] {
				t.Fatal("a marker left and removed in between:", res, err, marker())
			}
			// A volume of the name that is not a marker stays, and nothing runs.
			res, err = apply(func() { engine.volumes[name] = map[string]string{"owner": "someone"} })
			if !declined(res, err) || marker()["owner"] != "someone" {
				t.Fatal("a volume that is no marker:", res, err, marker())
			}
			// A program that takes the name every time ends it, and is named.
			var again func()
			again = func() { engine.volumes[name], engine.beforeCreate = others, again }
			res, err = apply(again)
			var failure *host.Error
			if !declined(res, err) || !errors.As(err, &failure) || !strings.Contains(failure.Detail, name) {
				t.Fatal("a name taken every time:", res, err)
			}
			engine.mu.Lock()
			creates := engine.creates
			engine.mu.Unlock()
			if creates != 5 {
				t.Fatal("want five tries, made", creates)
			}
		})
	}
}
