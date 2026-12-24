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
	// The date is asked for once: these images say none.
	request.WantMade = true
	if out := ask(request); !out.MadeAsked || out.Made != 0 {
		t.Fatal(out)
	}
	request.Dated = []string{second}
	if out := ask(request); out.MadeAsked {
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

func TestCheckImageVersions(t *testing.T) {
	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	repo := strings.TrimPrefix(server.URL, "http://") + "/app"
	digests := map[string]string{}
	for _, tag := range []string{"1.4.2", "1.4.3", "1.5.0", "1.5.0-alpine", "2.0.0-rc1", "latest"} {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := name.ParseReference(repo + ":" + tag)
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		digests[tag] = d.String()
	}
	web := engine.ContainerInfo{Stack: "shop", ImageID: "sha256:run", Labels: map[string]string{"dill.service": "web"}}
	eng := originEngine{Engine: hosttest.NewEngine("one", web), origins: map[string]registrycheck.Local{
		"sha256:run": {RepoDigests: []string{repo + "@" + digests["1.4.2"]}, Source: "https://github.com/acme/app"}}}
	service := &agenthost.Service{Engine: eng}
	ask := func(service_, ref string) *agentapi.CheckImageVersionsResponse {
		t.Helper()
		out, err := service.CheckImageVersions(context.Background(), &agentapi.CheckImageVersionsRequest{Stack: "shop", Service: service_, Reference: ref})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, ref := range []string{repo + ":1.4.2", repo + ":1.4.2@" + digests["1.4.2"]} {
		out := ask("web", ref)
		if out.State != agentapi.UpdateState_UPDATE_STATE_AVAILABLE || out.Source != "https://github.com/acme/app" || len(out.Newer) != 2 ||
			out.Newer[0].Tag != "1.4.3" || out.Newer[0].Digest != digests["1.4.3"] || out.Newer[1].Step != "minor" || out.Newer[1].Tag != "1.5.0" {
			t.Fatal(ref, out)
		}
	}
	if out := ask("web", repo+":1.5.0"); out.State != agentapi.UpdateState_UPDATE_STATE_CURRENT || len(out.Newer) != 0 {
		t.Fatal(out)
	}
	// An earlier tag is answered while the registry lists it.
	out, err := service.CheckImageVersions(context.Background(), &agentapi.CheckImageVersionsRequest{Stack: "shop", Service: "web", Reference: repo + ":1.4.2", AlsoTags: []string{"1.4.3", "1.4.9", "latest"}, WantMade: true})
	if err != nil || len(out.Also) != 1 || out.Also[0].Tag != "latest" || !out.Also[0].MadeAsked || !out.Newer[0].MadeAsked {
		t.Fatal(out, err)
	}
	if out := ask("web", repo+":latest"); out.Reason != agentapi.UpdateReason_UPDATE_REASON_TAG_UNCLEAR {
		t.Fatal(out)
	}
	// Nothing is listed for a repository the running image did not come from.
	if out := ask("web", "elsewhere.invalid/app:1.0"); out.Reason != agentapi.UpdateReason_UPDATE_REASON_LOCAL_IMAGE {
		t.Fatal(out)
	}
	if out := ask("gone", repo+":1.4.2"); out.State != agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING {
		t.Fatal(out)
	}
	if _, err := service.CheckImageVersions(context.Background(), &agentapi.CheckImageVersionsRequest{Stack: "shop"}); err == nil {
		t.Fatal("a request without a service is answered")
	}
}
