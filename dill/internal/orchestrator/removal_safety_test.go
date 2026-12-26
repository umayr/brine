package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/internal/config"
)

// prefixVolumes holds volumes and resolves a name as Podman does: the exact
// one, or else the only one that starts with it.
type prefixVolumes struct {
	names []string
	// status answers a DELETE; 0 is a connection that fails after the volume
	// is gone.
	status  int
	also    string // goes along with whatever is deleted
	deletes []string
	// lost makes the listing fail after a DELETE.
	lost  bool
	cause string // of a DELETE's failure; an input/output error when empty
}

func (f *prefixVolumes) resolve(name string) string {
	if slices.Contains(f.names, name) {
		return name
	}
	var found []string
	for _, n := range f.names {
		if strings.HasPrefix(n, name) {
			found = append(found, n)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}

func (f *prefixVolumes) serve(docker bool) contextTransport {
	const labels = `{"dill.managed":"true","dill.stack":"app"}`
	volume := func(name string) string {
		return `{"Name":"` + name + `","Driver":"local","Labels":` + labels + `}`
	}
	return func(r *http.Request) (*http.Response, error) {
		path := r.URL.Path
		_, rest, isVolume := strings.Cut(path, "/volumes")
		name := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/json")
		switch {
		case strings.HasSuffix(path, "/version"):
			return contextResponse(r, 200, `{"Components":[{"Name":"Podman Engine"}]}`), nil
		case strings.HasSuffix(path, "/containers/json"):
			return contextResponse(r, 200, `[]`), nil
		case !isVolume:
			return contextResponse(r, 404, `{"message":"no","response":404}`), nil
		case r.Method == http.MethodDelete:
			f.deletes = append(f.deletes, name)
			if target := f.resolve(name); target != "" {
				f.names = slices.DeleteFunc(f.names, func(n string) bool { return n == target || n == f.also })
			}
			if f.status == 0 {
				return nil, errors.New("connection reset by peer")
			}
			cause := cmp.Or(f.cause, "input/output error")
			failed := contextResponse(r, f.status, `{"message":"`+cause+`","cause":"`+cause+`","response":500}`)
			failed.Header.Set("Content-Type", "application/json")
			return failed, nil
		case name == "" || name == "json" && !docker:
			if f.lost && len(f.deletes) > 0 {
				return contextResponse(r, 500, `{"message":"no","response":500}`), nil
			}
			sort.Strings(f.names)
			var list []string
			for _, n := range f.names {
				list = append(list, volume(n))
			}
			if docker {
				return contextResponse(r, 200, `{"Volumes":[`+strings.Join(list, ",")+`]}`), nil
			}
			return contextResponse(r, 200, "["+strings.Join(list, ",")+"]"), nil
		}
		if target := f.resolve(name); target != "" {
			return contextResponse(r, 200, volume(target)), nil
		}
		return contextResponse(r, 404, `{"message":"no such volume","response":404}`), nil
	}
}

func (f *prefixVolumes) engine(t *testing.T, adapter string) Engine {
	t.Helper()
	if adapter == "podman" {
		p, conn := newContextTestEngine(t, context.Background())
		conn.Client.Transport = f.serve(false)
		return p
	}
	cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: f.serve(true)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}
}

// Removing a volume never removes another, and says so when another goes.
func TestVolumeRemovalActsOnOneName(t *testing.T) {
	recipe := &config.DillConfig{Volumes: map[string]config.VolumeDeclaration{"data": {}}}
	for _, adapter := range []string{"podman", "docker"} {
		for _, tc := range []struct {
			name          string
			fake          prefixVolumes
			kept, unknown string
			sent          int
			left          []string
		}{
			{name: "removed", fake: prefixVolumes{names: []string{"app_data"}, status: 204}, sent: 1},
			{name: "a longer name keeps it", fake: prefixVolumes{names: []string{"app_data", "app_data_backup"}, status: 204},
				kept: "starts with this one (app_data_backup)", left: []string{"app_data", "app_data_backup"}},
			{name: "only the longer name is left", fake: prefixVolumes{names: []string{"app_data_backup"}, status: 204}, left: []string{"app_data_backup"}},
			{name: "a lost answer is not sent again", fake: prefixVolumes{names: []string{"app_data", "other"}},
				unknown: "partly gone", sent: 1, left: []string{"other"}},
			{name: "a failure is not a removal", fake: prefixVolumes{names: []string{"app_data"}, status: 500},
				unknown: "input/output error", sent: 1},
			{name: "a volume Podman could take for it went too", fake: prefixVolumes{names: []string{"app_data", "app-Data-old"}, status: 204, also: "app-Data-old"},
				unknown: "other volumes are gone too: app-Data-old", sent: 1},
			{name: "someone else removed another volume meanwhile", fake: prefixVolumes{names: []string{"app_data", "other"}, status: 204, also: "other"}, sent: 1},
			{name: "the listing after fails", fake: prefixVolumes{names: []string{"app_data"}, status: 204, lost: true},
				unknown: "could not be listed", sent: 1},
		} {
			// A Docker daemon that is not Podman is covered by TestOwnedVolumeRemove.
			t.Run(adapter+"/"+tc.name, func(t *testing.T) {
				fake := tc.fake
				engine := fake.engine(t, adapter)
				reviewed := Owned{Kind: "volume", Name: "app_data", Driver: "local", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}
				if adapter == "podman" {
					reviewed.Created = "0001-01-01T00:00:00Z"
				}
				kept, err := reviewed.Remove(context.Background(), engine, OwnedScope{Stack: "app", Recipe: recipe})
				got := ""
				if err != nil {
					got = err.Error()
				}
				if (tc.unknown == "") != (err == nil) || !strings.Contains(got, tc.unknown) || (tc.kept == "") != (kept == "") || !strings.Contains(kept, tc.kept) {
					t.Errorf("kept %q, err %v", kept, err)
				}
				if len(fake.deletes) != tc.sent || !slices.Equal(fake.names, tc.left) && len(fake.names)+len(tc.left) > 0 {
					t.Errorf("sent %v, left %v", fake.deletes, fake.names)
				}
			})
		}
	}
}

// Podman finds a volume and then fails to remove it, as a server error, when
// another program removes it in between: it is gone all the same.
func TestPodmanVolumeRemovedInBetween(t *testing.T) {
	fake := prefixVolumes{names: []string{"app_data", "other"}, status: 500, cause: "no such volume"}
	kept, err := fake.engine(t, "podman").(*PodmanEngine).DeleteVolume(context.Background(), "app_data")
	if kept != "" || err != nil || !slices.Equal(fake.names, []string{"other"}) {
		t.Errorf("kept %q, err %v, left %v", kept, err, fake.names)
	}
}

// As Podman 4.9 with SQLite answered: asked for zztest_a, it removed each of the
// first four.
func TestWhatPodmanCouldTakeForAVolume(t *testing.T) {
	for other, want := range map[string]bool{
		"zztest_ab": true, "zztest-ab": true, "ZZTEST_ab": true, "ZZTEST_A": true,
		"zztest": false, "my-zztest_a": false, "zztest_b": false,
	} {
		if got := couldTake("zztest_a", other); got != want {
			t.Errorf("%s: %v", other, got)
		}
	}
}

// The check right before the removal, of the listing the DELETE follows, keeps a
// volume even when the inspection missed the longer name; and Dill's markers are
// removed the same way.
func TestMarkerRemovalActsOnOneName(t *testing.T) {
	marker := func(f *prefixVolumes) Engine {
		base := f.serve(false)
		p, conn := newContextTestEngine(t, context.Background())
		conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/volumes/dill-snap/json") {
				body, _ := json.Marshal(map[string]any{"Name": "dill-snap", "Driver": "local", "Labels": map[string]string{SnapshotRunLabel: "r"}})
				return contextResponse(r, 200, string(body)), nil
			}
			return base(r)
		})
		return p
	}
	for _, tc := range []struct {
		name  string
		fake  prefixVolumes
		sent  int
		fails bool
	}{
		{name: "a longer name", fake: prefixVolumes{names: []string{"dill-snap", "dill-snapshot"}, status: 204}, fails: true},
		{name: "gone, with a longer name left", fake: prefixVolumes{names: []string{"dill-snapshot"}, status: 204}},
		{name: "a lost answer", fake: prefixVolumes{names: []string{"dill-snap"}}, sent: 1, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := tc.fake
			err := marker(&fake).(*PodmanEngine).RemoveSnapshotMarker(context.Background(), "dill-snap")
			if (err != nil) != tc.fails || len(fake.deletes) != tc.sent {
				t.Fatalf("err %v, sent %v", err, fake.deletes)
			}
		})
	}
}

// Containers go by full ID, images by ID or full name, and every removal is
// sent once, whatever becomes of the answer.
func TestPodmanRemovalsAreSentOnceAndExact(t *testing.T) {
	id := strings.Repeat("ab", 32)
	image := strings.Repeat("cd", 32)
	var deletes []string
	p, conn := newContextTestEngine(t, context.Background())
	conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			deletes = append(deletes, r.URL.Path[strings.Index(r.URL.Path, "/libpod/")+8:]+" "+strings.Join(r.URL.Query()["images"], ","))
			return nil, errors.New("connection reset by peer")
		}
		switch {
		case strings.Contains(r.URL.Path, "/containers/"):
			// "abab" is nothing's name: Podman finds this container by its ID.
			return contextResponse(r, 200, `{"Id":"`+id+`","Name":"web"}`), nil
		case strings.Contains(r.URL.Path, "/images/"):
			return contextResponse(r, 200, `{"Id":"`+image+`","RepoTags":["docker.io/library/nginx:latest","quay.io/x/nginx:latest","quay.io/x/app:1"]}`), nil
		}
		return contextResponse(r, 404, `{"message":"no","response":404}`), nil
	})
	ctx := context.Background()
	if err := p.RemoveService(ctx, "abab"); err != nil || len(deletes) != 0 {
		t.Fatalf("a name that is the start of an ID removed %v (%v)", deletes, err)
	}
	for _, step := range []struct {
		do   func() error
		want string
	}{
		{func() error { return p.RemoveService(ctx, "web") }, "containers/" + id + " "},
		{func() error { return p.RemoveImage(ctx, "nginx", false) }, "images/remove docker.io/library/nginx:latest"},
		{func() error { return p.RemoveImage(ctx, "app:1", false) }, "images/remove quay.io/x/app:1"},
		{func() error { return p.RemoveImage(ctx, "sha256:"+image, false) }, "images/remove " + image},
		{func() error { return p.DeleteNetwork(ctx, id) }, "networks/" + id + " "},
		{func() error { return p.RemoveJob(ctx, id) }, "containers/" + id + " "},
	} {
		deletes = nil
		if err := step.do(); err == nil {
			t.Error("a lost answer passed for success:", step.want)
		}
		if !slices.Equal(deletes, []string{step.want}) {
			t.Errorf("sent %q, want %q", deletes, step.want)
		}
	}
	deletes = nil
	if err := p.RemoveImage(ctx, "other:2", false); !errors.Is(err, ErrImageKept) || len(deletes) != 0 {
		t.Fatalf("a name the image does not have: %v %v", err, deletes)
	}
}

// Behind the Docker API, an answer for a longer name is not the volume asked for.
func TestDockerVolumeStateWantsTheExactName(t *testing.T) {
	fake := &prefixVolumes{names: []string{"app_data_backup"}}
	engine := fake.engine(t, "docker").(*DockerEngine)
	if v, err := engine.VolumeState(context.Background(), "app_data"); err != nil || v != nil {
		t.Fatalf("%+v %v", v, err)
	}
}

// A volume the recipe does not name stays; one its snapshot commands also mount
// is deleted with a warning.
func TestReviewOwnedRecipeNames(t *testing.T) {
	d := recipeUse{named: map[string]bool{"app_data": true}}
	scope := OwnedScope{Stack: "app"}
	stray := &Stored{Name: "family_photos", Driver: "local", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app"}}
	if got := scope.keepReason("volume", stray, d); got != "not in the recipe; remove it by hand if you do not need it" {
		t.Fatal(got)
	}
}
