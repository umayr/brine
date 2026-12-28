package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/internal/config"
)

// Every reason a volume or network stays.
func TestOwnedKeepReason(t *testing.T) {
	own := map[string]string{"dill.managed": "true", "dill.stack": "app"}
	with := func(k, v string) map[string]string {
		return map[string]string{"dill.managed": "true", "dill.stack": "app", k: v}
	}
	volume := func(name string, change ...func(*Stored)) *Stored {
		v := &Stored{Name: name, Driver: "local", Labels: own}
		for _, f := range change {
			f(v)
		}
		return v
	}
	recipe := recipeUse{
		external: map[string]bool{"ext": true}, networks: map[string]bool{"lan": true},
		snapshot: map[string]bool{"app_backups": true}, mounted: map[string]bool{"app_data": true},
		named: map[string]bool{"app_data": true, "app_backups": true, "app_old": true, "ext": true, "x": true},
	}
	for _, tc := range []struct {
		name      string
		kind      string
		v         *Stored
		snapshots bool
		want      string
	}{
		{name: "own", kind: "volume", v: volume("app_data")},
		{name: "state volume", kind: "volume", v: volume("dill-state-abc"), want: "state volume"},
		{name: "state marker label", kind: "volume", v: volume("x", func(v *Stored) { v.Labels = with(StateMarkerLabel, "1") }), want: "state volume"},
		{name: "restore marker", kind: "volume", v: volume("x", func(v *Stored) { v.Labels = with(SnapshotRunLabel, "r") }), want: "unfinished restore"},
		{name: "external", kind: "volume", v: volume("ext"), want: "external"},
		{name: "external network", kind: "network", v: volume("lan"), want: "external"},
		{name: "no labels", kind: "volume", v: volume("x", func(v *Stored) { v.Labels = nil }), want: "Dill did not make it"},
		{name: "not managed", kind: "volume", v: volume("x", func(v *Stored) { v.Labels = map[string]string{"dill.stack": "app"} }), want: "Dill did not make it"},
		{name: "another stack", kind: "volume", v: volume("x", func(v *Stored) { v.Labels = with("dill.stack", "other") }), want: "belongs to stack other"},
		{name: "driver", kind: "volume", v: volume("x", func(v *Stored) { v.Driver = "nfs" }), want: "driver is nfs"},
		{name: "bind through options", kind: "volume", v: volume("x", func(v *Stored) { v.Options = map[string]string{"o": "bind", "device": "/srv"} }), want: "driver options"},
		{name: "snapshot store", kind: "volume", v: volume("app_backups"), want: "snapshot commands"},
		{name: "may hold snapshots", kind: "volume", v: volume("app_old"), snapshots: true, want: "stored snapshots"},
		{name: "mounted with snapshots", kind: "volume", v: volume("app_data"), snapshots: true},
		{name: "in use", kind: "volume", v: volume("app_data", func(v *Stored) { v.Users = []StoredUser{{"c9", "stopped_one"}} }), want: "in use by stopped_one"},
		// Teardown with data: a take-over's stopped container still has it, and is named.
		{name: "kept by a take-over", kind: "volume", v: volume("app_data", func(v *Stored) {
			v.Users = []StoredUser{{"gone", "app_web"}, {"old", TakenName("app-web-1")}}
		}), want: "in use by app-web-1.dill-taken-over"},
		{name: "used only by what leaves", kind: "volume", v: volume("app_data", func(v *Stored) { v.Users = []StoredUser{{"gone", "app_web"}} })},
	} {
		scope := OwnedScope{Stack: "app", Leaving: map[string]bool{"gone": true}, Snapshots: tc.snapshots}
		got := scope.keepReason(tc.kind, tc.v, recipe)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Docker and Podman alike: a reviewed volume is removed only if it is still
// that volume and no container has it, never forced, and an answer that did not
// come is unknown.
func TestOwnedVolumeRemove(t *testing.T) {
	const labels = `{"dill.managed":"true","dill.stack":"app"}`
	for _, adapter := range []string{"docker", "podman"} {
		for _, tc := range []struct {
			name          string
			labels, used  string
			inspectStatus int
			deleteStatus  int // 0 is no answer
			deleted       bool
			kept          string
			unknown       bool
		}{
			{name: "removed", labels: labels, inspectStatus: 200, deleteStatus: 204, deleted: true},
			{name: "gone already", inspectStatus: 404},
			{name: "labels changed", labels: `{"dill.managed":"true","dill.stack":"other"}`, inspectStatus: 200, kept: "changed since the review"},
			{name: "a stopped container has it", labels: labels, used: "c9", inspectStatus: 200, kept: "in use by"},
			{name: "inspect fails", inspectStatus: 500, kept: "could not be inspected"},
			{name: "engine refuses", labels: labels, inspectStatus: 200, deleteStatus: 409, deleted: true, kept: "the engine refused"},
			{name: "no answer", labels: labels, inspectStatus: 200, deleted: true, unknown: true},
		} {
			t.Run(adapter+"/"+tc.name, func(t *testing.T) {
				deleted := false
				transport := contextTransport(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.Method == http.MethodDelete:
						deleted = true
						if r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true" {
							t.Error("the removal was forced")
						}
						if tc.deleteStatus == 0 {
							return nil, errors.New("connection reset by peer")
						}
						return contextResponse(r, tc.deleteStatus, `{"message":"volume is in use","response":409}`), nil
					case strings.HasSuffix(r.URL.Path, "/version"):
						return contextResponse(r, 200, `{}`), nil
					case strings.HasSuffix(r.URL.Path, "/volumes/json"):
						if deleted && tc.deleteStatus == 204 {
							return contextResponse(r, 200, `[]`), nil
						}
						return contextResponse(r, 200, `[{"Name":"app_data"}]`), nil
					case strings.HasSuffix(r.URL.Path, "/containers/json"):
						if tc.used == "" {
							return contextResponse(r, 200, `[]`), nil
						}
						return contextResponse(r, 200, `[{"Id":"c9","Names":["old"],"State":"exited","Mounts":`+map[string]string{"docker": `[{"Type":"volume","Name":"app_data"}]`, "podman": `["/data"]`}[adapter]+`}]`), nil
					}
					return contextResponse(r, tc.inspectStatus, map[bool]string{true: `{"Name":"app_data","Driver":"local","Labels":` + tc.labels + `}`, false: `{"message":"no","response":` + map[int]string{404: "404", 500: "500"}[tc.inspectStatus] + `}`}[tc.inspectStatus == 200]), nil
				})
				var engine Engine
				if adapter == "docker" {
					cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
					if err != nil {
						t.Fatal(err)
					}
					defer cli.Close()
					engine = &DockerEngine{cli: cli}
				} else {
					p, conn := newContextTestEngine(t, context.Background())
					conn.Client.Transport = transport
					engine = p
				}
				reviewed := Owned{Kind: "volume", Name: "app_data", Driver: "local", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}
				if adapter == "podman" {
					reviewed.Created = "0001-01-01T00:00:00Z"
				}
				kept, err := reviewed.Remove(context.Background(), engine, OwnedScope{Stack: "app", Recipe: &config.DillConfig{Volumes: map[string]config.VolumeDeclaration{"data": {}}}})
				if (err != nil) != tc.unknown || (tc.kept == "") != (kept == "") || !strings.Contains(kept, tc.kept) || deleted != tc.deleted {
					t.Fatalf("kept %q, err %v, deleted %t", kept, err, deleted)
				}
			})
		}
	}
}
