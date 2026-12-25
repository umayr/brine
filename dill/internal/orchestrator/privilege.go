package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/umayr/brine/dill/internal/config"
	"net/http"
	"strings"
)

var ErrPrivilegeDenied = errors.New("privileged deployment requires local approval and a verified rootful Unix engine")

// Privilege is the leave AuthorizePrivileged gave one engine to start privileged
// containers. The zero value gives none.
type Privilege struct{ engine Engine }

// privilegeError names why the service needs privileged authorization.
func privilegeError(svc *config.Service) error {
	return fmt.Errorf("%s requires --allow-privileged: %w", svc.PrivilegeReason(), ErrPrivilegeDenied)
}

// AuthorizePrivileged gives leave for one verified, unwrapped local adapter.
func AuthorizePrivileged(ctx context.Context, engine Engine) (Privilege, error) {
	switch e := engine.(type) {
	case *DockerEngine:
		if !strings.HasPrefix(e.cli.DaemonHost(), "unix:///") {
			return Privilege{}, ErrPrivilegeDenied
		}
		info, err := e.cli.Info(ctx)
		if err != nil || info.OSType != "linux" || len(info.SecurityOptions) == 0 {
			return Privilege{}, ErrPrivilegeDenied
		}
		for _, s := range info.SecurityOptions {
			if strings.Contains(strings.ToLower(s), "rootless") {
				return Privilege{}, ErrPrivilegeDenied
			}
		}
	case *PodmanEngine:
		if !strings.HasPrefix(e.socket, "unix:///") {
			return Privilege{}, ErrPrivilegeDenied
		}
		if rootless, err := e.rootless(ctx); err != nil || rootless {
			return Privilege{}, ErrPrivilegeDenied
		}
	default:
		return Privilege{}, ErrPrivilegeDenied
	}
	return Privilege{engine}, nil
}

// rootless reads the engine's own report; an unstated value is an error.
func (p *PodmanEngine) rootless(ctx context.Context) (bool, error) {
	cctx := p.operationContext(ctx)
	c, err := bindings.GetClient(cctx)
	if err != nil {
		return false, err
	}
	r, err := c.DoRequest(cctx, nil, http.MethodGet, "/info", nil, nil)
	if err != nil {
		return false, err
	}
	defer r.Body.Close()
	var info struct {
		Host struct {
			Security struct {
				Rootless *bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}
	if r.Process(&info) != nil || info.Host.Security.Rootless == nil {
		return false, errors.New("cannot tell whether the engine is rootless")
	}
	return *info.Host.Security.Rootless, nil
}
