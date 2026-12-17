package main

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/remoteui"
	"github.com/umayr/brine/internal/web"
)

const fixtureContainer = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// fixtureRemote is a synthetic remote backend. It never opens a connection, reads
// no registry record and cannot reach a host. Hosts with other names have an
// unavailable inventory so error states render too.
type fixtureRemote struct{}

func (fixtureRemote) AcquireRead(ctx context.Context, host string) (context.Context, func() error, error) {
	if host != "alpha-box" && host != "empty-box" {
		return nil, nil, errors.New("synthetic unavailable target")
	}
	return ctx, func() error { return nil }, nil
}
func (fixtureRemote) Hosts(context.Context) ([]remoteui.Host, error) {
	return []remoteui.Host{
		{ID: "alpha-box", Name: "alpha-box", State: "enrolled"},
		{ID: "empty-box", Name: "empty-box", State: "enrolled"},
		{ID: "offline-box", Name: "offline-box", State: "unreachable"},
		{ID: "retired-box", Name: "retired-box", State: "revoked"},
		{ID: "mystery-box", Name: "mystery-box", State: ""},
		{ID: "ssh-box", Name: "ssh-box", State: "SSH, unsupported", Legacy: true},
	}, nil
}
func (fixtureRemote) Inventory(_ context.Context, host string) ([]remoteui.Container, error) {
	if host == "empty-box" {
		return []remoteui.Container{}, nil
	}
	// Synthetic restart reporting: a measured count, a measured zero, a count the
	// agent reported as unavailable, and a container from a page the agent did not
	// report counts for (an unsupported agent, or a 413 fallback in the same poll).
	three, zero := uint64(3), uint64(0)
	return []remoteui.Container{
		{ID: fixtureContainer, Name: "web-1", Stack: "homepage", Service: "web", State: "running", Image: "nginx:alpine", RestartReported: true, RestartCount: &three},
		{ID: strings.Repeat("b", 64), Name: "worker-1", Stack: "homepage", Service: "worker", State: "exited", Image: "busybox:latest", RestartReported: true},
		{ID: strings.Repeat("c", 64), Name: "cron-1", Stack: "homepage", Service: "cron", State: "running", Image: "busybox:latest", RestartReported: true, RestartCount: &zero},
		{ID: strings.Repeat("d", 64), Name: "legacy-1", Stack: "homepage", Service: "legacy", State: "running", Image: "busybox:latest"},
	}, nil
}
func (fixtureRemote) Inspect(_ context.Context, _, id string) (remoteui.Inspection, error) {
	created, user, policy, health := "2025-01-15T12:00:00Z", "app", "unless-stopped", "healthy"
	mem := int64(268435456)
	return remoteui.Inspection{
		ID: id, Name: "web-1", Stack: "homepage", Service: "web", Image: "nginx:alpine", ImageID: "sha256:" + strings.Repeat("c", 64), State: "running",
		ObservedAt: "2025-01-15T12:30:00Z", CreatedAt: &created, User: &user, RestartPolicy: &policy,
		Command: []string{"nginx", "-g", "daemon off;"}, EnvKeys: []string{"APP_DOMAIN", "TOKEN"}, Networks: []string{"homepage_default"},
		Ports:     []remoteui.InspectionPort{{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 8080, ContainerPort: 80}},
		Mounts:    []remoteui.InspectionMount{{Type: "bind", Source: "/srv/site", Destination: "/usr/share/nginx/html", ReadOnly: true}},
		Health:    remoteui.InspectionHealth{Status: &health, Test: []string{"CMD", "true"}},
		Resources: remoteui.InspectionResources{MemoryBytes: &mem},
		Labels:    map[string]string{"dill.managed": "true", "dill.stack": "homepage", "dill.service": "web"},
	}, nil
}
func (fixtureRemote) Logs(context.Context, string, string, int, bool) (remoteui.LogStream, error) {
	return nil, errors.New("synthetic fixture has no logs")
}
func (fixtureRemote) Audit(context.Context, string, bool) {}

// enableFixtureRemote mounts the real remote pages over synthetic data. Only GET
// reaches them: the fixture stays read-only, so no pairing, forget or
// deployment request can run.
func enableFixtureRemote(authn *auth.Authenticator, webHandler *web.Handler, local http.Handler) (http.Handler, error) {
	backend := fixtureRemote{}
	reads, err := remoteui.New(backend, authn)
	if err != nil {
		return nil, err
	}
	reads.SetShell(webHandler)
	routes, err := remoteui.ProtectedRoutes(reads)
	if err != nil {
		return nil, err
	}
	webHandler.EnableRemoteTargets(func(ctx context.Context) ([]web.RemoteTarget, error) {
		hosts, err := backend.Hosts(ctx)
		out := make([]web.RemoteTarget, 0, len(hosts))
		for _, h := range hosts {
			out = append(out, web.RemoteTarget{ID: h.ID, Name: h.Name, State: h.State, Legacy: h.Legacy})
		}
		return out, err
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/remote" || strings.HasPrefix(r.URL.Path, "/remote/") {
			if r.Method != http.MethodGet {
				http.Error(w, "fixture is read-only", http.StatusMethodNotAllowed)
				return
			}
			routes.ServeHTTP(w, r)
			return
		}
		local.ServeHTTP(w, r)
	}), nil
}
