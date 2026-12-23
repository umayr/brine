package agenthost_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrycheck"
)

type originEngine struct {
	agenthost.Engine
	origins map[string]registrycheck.Local
}

func (e originEngine) ImageOrigin(_ context.Context, id string) (registrycheck.Local, error) {
	return e.origins[id], nil
}

func TestCheckImageUpdate(t *testing.T) {
	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	repo := strings.TrimPrefix(server.URL, "http://") + "/app"
	push := func() string {
		t.Helper()
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := name.ParseReference(repo + ":1")
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		return d.String()
	}
	first := push()
	web := engine.ContainerInfo{Stack: "shop", ImageID: "sha256:run", Labels: map[string]string{"dill.service": "web"}}
	eng := originEngine{Engine: hosttest.NewEngine("one", web),
		origins: map[string]registrycheck.Local{"sha256:run": {RepoDigests: []string{repo + "@" + first}, OS: "linux", Architecture: "amd64"}}}
	service := &agenthost.Service{Engine: eng}
	ask := func(r *agentapi.CheckImageUpdateRequest) *agentapi.CheckImageUpdateResponse {
		t.Helper()
		out, err := service.CheckImageUpdate(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	request := &agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "web", Reference: repo + ":1"}
	if out := ask(request); out.State != agentapi.UpdateState_UPDATE_STATE_CURRENT || out.Digest != first || out.ImageId != "sha256:run" {
		t.Fatal(out)
	}
	request.KnownDigest, request.KnownImageId = first, "sha256:run"
	if out := ask(request); out.State != agentapi.UpdateState_UPDATE_STATE_UNCHANGED {
		t.Fatal(out)
	}
	second := push()
	if out := ask(request); out.State != agentapi.UpdateState_UPDATE_STATE_AVAILABLE || out.Digest != second {
		t.Fatal(out)
	}
	if out := ask(&agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "gone", Reference: repo}); out.State != agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING {
		t.Fatal(out)
	}
	// A written digest is compared with the tag, and says so when the tag moved.
	pinned := func(d string) *agentapi.CheckImageUpdateResponse {
		return ask(&agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "web", Reference: repo + ":1@" + d})
	}
	if out := pinned(first); out.State != agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED || out.Digest != second {
		t.Fatal(out)
	}
	if out := pinned(second); out.State != agentapi.UpdateState_UPDATE_STATE_CURRENT {
		t.Fatal(out)
	}
	if out := ask(&agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "web", Reference: repo + "@" + first}); out.Reason != agentapi.UpdateReason_UPDATE_REASON_PINNED {
		t.Fatal(out)
	}
	if out := ask(&agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "web", Reference: "built-here"}); out.Reason != agentapi.UpdateReason_UPDATE_REASON_LOCAL_IMAGE {
		t.Fatal(out)
	}
}
