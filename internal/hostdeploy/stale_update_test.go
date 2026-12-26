package hostdeploy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// tagEngine is the little of a Docker API Dill plans a deploy from: one running
// container of the stack, and a tag whose image can be moved.
type tagEngine struct {
	mu      sync.Mutex
	image   string // the ID the tag names now
	changes []string
	unknown []string
	volumes map[string]map[string]any // Dill's own state marker
}

var apiVersion = regexp.MustCompile(`^/v[0-9.]+`)

func imageID(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func (e *tagEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	path := apiVersion.ReplaceAllString(r.URL.Path, "")
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	labels := map[string]string{"dill.managed": "true", "dill.stack": "b4b-tag", "dill.service": "web"}
	id := strings.Repeat("d", 64)
	switch {
	case path == "/volumes/create":
		var v map[string]any
		_ = json.NewDecoder(r.Body).Decode(&v)
		if e.volumes == nil {
			e.volumes = map[string]map[string]any{}
		}
		name, _ := v["Name"].(string)
		e.volumes[name] = v
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	case strings.HasPrefix(path, "/volumes/") && e.volumes[strings.TrimPrefix(path, "/volumes/")] != nil:
		reply(e.volumes[strings.TrimPrefix(path, "/volumes/")])
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		e.changes = append(e.changes, r.Method+" "+path)
		w.WriteHeader(http.StatusInternalServerError)
	case path == "/_ping":
		w.Header().Set("Api-Version", "1.47")
	case path == "/info":
		reply(map[string]any{"ID": "ENGINE-TAG", "Name": "fake", "Architecture": "x86_64", "OSType": "linux", "DockerRootDir": "/var/lib/docker"})
	case path == "/version":
		reply(map[string]any{"Version": "29.0.0", "ApiVersion": "1.47"})
	case path == "/containers/json":
		reply([]map[string]any{{"Id": id, "Names": []string{"/b4b-tag_web"}, "Image": "registry.example.com/web:1", "ImageID": imageID("a"), "State": "running", "Status": "Up", "Labels": labels}})
	case path == "/containers/b4b-tag_web/json" || path == "/containers/"+id+"/json":
		reply(map[string]any{"Id": id, "Name": "/b4b-tag_web", "Image": imageID("a"), "Created": "2026-01-02T03:04:05Z",
			"State":      map[string]any{"Status": "running", "Running": true},
			"Config":     map[string]any{"Image": "registry.example.com/web:1", "Labels": labels},
			"HostConfig": map[string]any{}, "NetworkSettings": map[string]any{"Ports": map[string]any{}, "Networks": map[string]any{}}, "Mounts": []any{}})
	case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		reply(map[string]any{"Id": e.image, "RepoTags": []string{"registry.example.com/web:1"}, "Os": "linux", "Architecture": "amd64"})
	case path == "/networks" || path == "/volumes":
		if path == "/volumes" {
			reply(map[string]any{"Volumes": []any{}})
			return
		}
		reply([]any{})
	default:
		e.unknown = append(e.unknown, path)
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]string{"message": "no such thing"})
	}
}

// An update is applied only as reviewed: when the tag moves on the host between
// the review and the apply, Dill refuses the review and changes nothing.
func TestStaleUpdateReviewIsRefusedWhenTheTagMoves(t *testing.T) {
	t.Parallel()
	fake := &tagEngine{image: imageID("b")}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	rig := startPairedOn(t, "tcp://"+strings.TrimPrefix(server.URL, "http://"), "docker")

	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"dill.pkl": string(schema), "main.pkl": "amends \"dill.pkl\"\nconfig {\n  engine = \"docker\"\n  services {\n    [\"web\"] { image = \"registry.example.com/web:1\" }\n  }\n}\n"}
	svc := hostdeploy.Bare(t, rig.manager, hostdeploy.NewStore(t.TempDir()), nil)
	rec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: "b4b-tag", Host: rig.hostID, Actor: "owner", Entrypoint: "main.pkl",
		Action: hostdeploy.ActionUpdate, DeployOptions: hostdeploy.DeployOptions{Pulled: true}, Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
		}}})
	if err != nil {
		t.Fatalf("plan: %v (unanswered: %v)", err, fake.unknown)
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	shown := ""
	for _, c := range plan.GetChanges() {
		for _, f := range c.GetFields() {
			if f.GetName() == "image_id" {
				shown = f.GetBefore() + " " + f.GetAfter()
			}
		}
	}
	if shown != strings.Repeat("a", 12)+" "+strings.Repeat("b", 12) {
		t.Fatalf("image change %q in %v", shown, plan)
	}

	fake.mu.Lock()
	fake.image = imageID("c")
	fake.mu.Unlock()
	run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: rec.Stack, RequestID: rec.RequestID, Host: rig.hostID, Actor: "owner", TakeOver: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	p := run.Wait(ctx, 0)
	for !p.Done && ctx.Err() == nil {
		p = run.Wait(ctx, p.Next)
	}
	reason := p.Refusal.GetReason() + p.Result.GetReason()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if reason != "review_changed" || len(fake.changes) != 0 {
		t.Fatalf("reason %q, outcome %q, engine changes %v", reason, p.Result.GetOutcome(), fake.changes)
	}
}
