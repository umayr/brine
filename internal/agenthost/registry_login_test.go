package agenthost_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrycheck"
)

const loginPassword = "recognisable-7c21"

// passwordRegistry is a registry that wants the login itself, and names the
// token service at realm if that is not empty.
func passwordRegistry(t *testing.T, realm string) string {
	t.Helper()
	hosttest.Network(t, map[string]http.HandlerFunc{"https://registry.example.com": func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != loginPassword {
			challenge := `Basic realm="test"`
			if realm != "" {
				challenge = `Bearer realm="` + realm + `"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "not "+password, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
		w.Header().Set("Content-Length", "2")
	}})
	return "registry.example.com"
}

func TestCheckRegistryLogin(t *testing.T) {
	registry := passwordRegistry(t, "")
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
		{login("silent.example.com", loginPassword), agentapi.LoginState_LOGIN_STATE_NO_ANSWER},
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

func TestCheckRegistryLoginSaysWhyItWasNotSent(t *testing.T) {
	for realm, want := range map[string]string{
		"http://auth.example.net/token": "its token service uses http",
		"https://192.168.1.5/token":     "its token service is at a private address, which cannot be checked",
	} {
		registry := passwordRegistry(t, realm)
		service := &agenthost.Service{Engine: hosttest.NewEngine("one")}
		out, err := service.CheckRegistryLogin(context.Background(), &agentapi.CheckRegistryLoginRequest{Login: &agentapi.RegistryCredentials{Registry: registry, Username: "reader", Password: loginPassword}})
		if err != nil || out.GetState() != agentapi.LoginState_LOGIN_STATE_NOT_SENT || out.GetNotSent() != want {
			t.Error(out, err)
		}
	}
}

// pullStream is the caller of PullImage.
type pullStream struct {
	grpc.ServerStream
	said strings.Builder
}

func (*pullStream) Context() context.Context     { return context.Background() }
func (*pullStream) SendHeader(metadata.MD) error { return nil }
func (s *pullStream) Send(m *agentapi.PullImageResponse) error {
	s.said.Write(m.GetProgress())
	return nil
}

// The agent's own pull takes a saved login by the same rule as Dill's, and asks
// the registry first unless that was done for the same update.
func TestPullImageAsksBeforeItUsesASavedLogin(t *testing.T) {
	const docker, podman = agentapi.EngineKind_ENGINE_KIND_DOCKER, agentapi.EngineKind_ENGINE_KIND_PODMAN
	for name, c := range map[string]struct {
		kind                   agentapi.EngineKind
		ref, registry          string
		realm, password        string
		checked, pulls, wanted bool
		says                   string
	}{
		"works":         {docker, "registry.example.com/app:1", "registry.example.com", "", loginPassword, false, true, true, ""},
		"refused":       {docker, "registry.example.com/app:1", "registry.example.com", "", "wrong", false, false, false, agentapi.PullLoginText},
		"unsafe":        {docker, "registry.example.com/app:1", "registry.example.com", "http://auth.example.net/token", loginPassword, false, false, false, "the login was not sent: its token service uses http"},
		"asked already": {docker, "registry.example.com/app:1", "registry.example.com", "http://auth.example.net/token", loginPassword, true, true, true, ""},
		"short name":    {podman, "docker.io", "docker.io", "", loginPassword, true, false, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			passwordRegistry(t, c.realm)
			eng := hosttest.NewEngine("one")
			service := &agenthost.Service{Engine: eng, Kind: c.kind}
			stream := &pullStream{}
			err := service.PullImage(&agentapi.PullImageRequest{Reference: c.ref, Credentials: &agentapi.RegistryCredentials{Registry: c.registry, Username: "reader", Password: c.password, Saved: true, Checked: c.checked}}, stream)
			if (err == nil) != c.wanted || (len(eng.CredentialPulls()) == 1) != c.pulls || !strings.Contains(stream.said.String(), c.says) || strings.Contains(stream.said.String(), loginPassword) {
				t.Errorf("%v, %d pulls: %s", err, len(eng.CredentialPulls()), stream.said.String())
			}
		})
	}
}

func TestCheckImageUpdateUsesTheLogin(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	registry := passwordRegistry(t, "")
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

// A listing takes the login by the same rules as an update check, and a page
// link to another address does not take it along.
func TestCheckImageVersionsUsesTheLogin(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	const registry = "registry.example.com"
	digest, next, leaked := "sha256:"+strings.Repeat("a", 64), "", false
	hosttest.Network(t, map[string]http.HandlerFunc{
		"https://" + registry: func(w http.ResponseWriter, r *http.Request) {
			if _, password, _ := r.BasicAuth(); password != loginPassword {
				w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/tags/list") {
				if next != "" {
					w.Header().Set("Link", "<"+next+`>; rel="next"`)
				}
				_, _ = w.Write([]byte(`{"name":"app","tags":["1.0","1.1"]}`))
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", digest)
			w.Header().Set("Content-Length", "2")
		},
		"https://elsewhere.example.com": func(w http.ResponseWriter, r *http.Request) {
			leaked = leaked || r.Header.Get("Authorization") != ""
			_, _ = w.Write([]byte(`{"name":"app","tags":[]}`))
		},
	})
	web := engine.ContainerInfo{Stack: "shop", ImageID: "sha256:run", Labels: map[string]string{"dill.service": "web"}}
	service := &agenthost.Service{Engine: originEngine{Engine: hosttest.NewEngine("one", web),
		origins: map[string]registrycheck.Local{"sha256:run": {RepoDigests: []string{registry + "/app@" + digest}}}}}
	ask := func(login *agentapi.RegistryCredentials) (*agentapi.CheckImageVersionsResponse, error) {
		return service.CheckImageVersions(context.Background(), &agentapi.CheckImageVersionsRequest{Stack: "shop", Service: "web", Reference: registry + "/app:1.0", Login: login})
	}
	login := func(password string) *agentapi.RegistryCredentials {
		return &agentapi.RegistryCredentials{Registry: registry, Username: "reader", Password: password}
	}
	if out, err := ask(nil); err != nil || out.GetReason() != agentapi.UpdateReason_UPDATE_REASON_LOGIN_REQUIRED {
		t.Error("without a login: ", out, err)
	}
	if out, err := ask(login(loginPassword)); err != nil || len(out.GetNewer()) != 1 || out.GetNewer()[0].GetTag() != "1.1" {
		t.Error("with it: ", out, err)
	}
	if out, err := ask(login("wrong")); err != nil || out.GetReason() != agentapi.UpdateReason_UPDATE_REASON_LOGIN_REFUSED {
		t.Error("with a wrong one: ", out, err)
	}
	other := login(loginPassword)
	other.Registry = "ghcr.io"
	if _, err := ask(other); agentapi.ReasonOf(err) != agentapi.ReasonInvalidArgument {
		t.Error("another registry's login was taken: ", err)
	}
	next = "https://elsewhere.example.com/v2/app/tags/list"
	if out, err := ask(login(loginPassword)); err != nil || leaked || strings.Contains(out.String(), loginPassword) {
		t.Error("the login went to another address: ", out, err)
	}
}
