package agenthost_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrycheck"
)

const loginPassword = "recognisable-7c21"

func passwordRegistry(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != loginPassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "not "+password, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
		w.Header().Set("Content-Length", "2")
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func TestCheckRegistryLogin(t *testing.T) {
	registry := passwordRegistry(t)
	service := &agenthost.Service{Engine: hosttest.NewEngine("one")}
	login := func(registry, password string) *agentapi.CheckRegistryLoginRequest {
		return &agentapi.CheckRegistryLoginRequest{Login: &agentapi.RegistryCredentials{Registry: registry, Username: "reader", Password: password}}
	}
	for _, c := range []struct {
		request *agentapi.CheckRegistryLoginRequest
		want    agentapi.LoginState
	}{
		{login(registry, loginPassword), agentapi.LoginState_LOGIN_STATE_WORKS},
		{login(registry, "wrong"), agentapi.LoginState_LOGIN_STATE_REFUSED},
		{login("127.0.0.1:1", loginPassword), agentapi.LoginState_LOGIN_STATE_NO_ANSWER},
	} {
		if out, err := service.CheckRegistryLogin(context.Background(), c.request); err != nil || out.GetState() != c.want {
			t.Error(c.want, out, err)
		}
	}
	for _, bad := range []*agentapi.CheckRegistryLoginRequest{{}, login("", "p"), login(registry, ""), login("evil/x", "p")} {
		if _, err := service.CheckRegistryLogin(context.Background(), bad); agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
			t.Error(bad.GetLogin().GetRegistry(), err)
		}
	}
}

func TestCheckImageUpdateUsesTheLogin(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	registry := passwordRegistry(t)
	digest := "sha256:" + strings.Repeat("a", 64)
	web := engine.ContainerInfo{Stack: "shop", ImageID: "sha256:run", Labels: map[string]string{"dill.service": "web"}}
	service := &agenthost.Service{Engine: originEngine{Engine: hosttest.NewEngine("one", web),
		origins: map[string]registrycheck.Local{"sha256:run": {RepoDigests: []string{registry + "/app@" + digest}, OS: "linux", Architecture: "amd64"}}}}
	ask := func(login *agentapi.RegistryCredentials) (*agentapi.CheckImageUpdateResponse, error) {
		return service.CheckImageUpdate(context.Background(), &agentapi.CheckImageUpdateRequest{Stack: "shop", Service: "web", Reference: registry + "/app:1", Login: login})
	}
	if out, err := ask(nil); err != nil || out.GetReason() != agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED {
		t.Error("without a login: ", out, err)
	}
	if out, err := ask(&agentapi.RegistryCredentials{Registry: registry, Username: "reader", Password: loginPassword}); err != nil || out.GetState() != agentapi.UpdateState_UPDATE_STATE_CURRENT {
		t.Error("with it: ", out, err)
	}
	if out, err := ask(&agentapi.RegistryCredentials{Registry: registry, Username: "reader", Password: "wrong"}); err != nil || out.GetReason() != agentapi.UpdateReason_UPDATE_REASON_LOGIN_REFUSED {
		t.Error("with a wrong one: ", out, err)
	}
	if _, err := ask(&agentapi.RegistryCredentials{Registry: "ghcr.io", Username: "reader", Password: loginPassword}); agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
		t.Error("another registry's login was taken: ", err)
	}
}

type mirrorEngine struct {
	agenthost.Engine
	mirrors bool
}

func (e mirrorEngine) ReadHostDetails(context.Context) (engine.HostDetails, error) {
	return engine.HostDetails{ID: "one", RegistryMirrors: e.mirrors}, nil
}

// An engine with mirrors would send them the Docker Hub login.
func TestDescribeOffersSavedLogins(t *testing.T) {
	for _, c := range []struct {
		access     agentapi.Access
		mirrors    bool
		saved, hub bool
	}{
		{agentapi.Access_ACCESS_DEPLOY, false, true, true},
		{agentapi.Access_ACCESS_DEPLOY, true, true, false},
		{agentapi.Access_ACCESS_READ_ONLY, false, false, false},
	} {
		service := &agenthost.Service{Engine: mirrorEngine{hosttest.NewEngine("one"), c.mirrors}, Access: func() agentapi.Access { return c.access }, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}
		d, err := service.Describe(context.Background(), nil)
		if err != nil || slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_SAVED_LOGINS) != c.saved || slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_SAVED_HUB_LOGIN) != c.hub {
			t.Error(c, d.GetFeatures(), err)
		}
	}
}
