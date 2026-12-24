package agenthost

import (
	"context"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/registrycheck"
)

// A login saved in Brine comes with the one request that needs it. It is held
// in memory while that request runs, and written and logged nowhere.

var loginStates = map[error]agentapi.LoginState{
	nil:                       agentapi.LoginState_LOGIN_STATE_WORKS,
	host.ErrLoginRefused:      agentapi.LoginState_LOGIN_STATE_REFUSED,
	registrycheck.ErrNotAsked: agentapi.LoginState_LOGIN_STATE_NOT_ASKED,
}

// CheckRegistryLogin tries a login from this host.
func (s *Service) CheckRegistryLogin(ctx context.Context, request *agentapi.CheckRegistryLoginRequest) (*agentapi.CheckRegistryLoginResponse, error) {
	login := request.GetLogin()
	// An address the login could not be used for is not one to send it to.
	if host.LoginRegistry(host.Docker, login.GetRegistry()+"/x") != login.GetRegistry() || !complete(login) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a registry, a user name and a password are required")
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	err := registrycheck.TryLogin(ctx, login.GetRegistry(), *checkLogin(login))
	if state, ok := loginStates[err]; ok {
		return &agentapi.CheckRegistryLoginResponse{State: state}, nil
	}
	if host.LoginBlock(err.Error()) != nil {
		return &agentapi.CheckRegistryLoginResponse{State: agentapi.LoginState_LOGIN_STATE_NOT_SENT, NotSent: err.Error()}, nil
	}
	return &agentapi.CheckRegistryLoginResponse{State: agentapi.LoginState_LOGIN_STATE_NO_ANSWER}, nil
}

// loginReference is host.LoginReference for this host's engine.
func (s *Service) loginReference(ref string) (registry, full string) {
	kind := host.Docker
	if s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN {
		kind = host.Podman
	}
	return host.LoginReference(kind, ref)
}

func complete(c *agentapi.RegistryCredentials) bool {
	return c.GetRegistry() != "" && c.GetUsername() != "" && c.GetPassword() != ""
}

func checkLogin(c *agentapi.RegistryCredentials) *registrycheck.Login {
	if c == nil {
		return nil
	}
	return &registrycheck.Login{Username: c.GetUsername(), Password: c.GetPassword()}
}

func hostLogins(in []*agentapi.RegistryCredentials) []host.Login {
	var out []host.Login
	for _, c := range in {
		out = append(out, host.Login{Registry: c.GetRegistry(), Username: c.GetUsername(), Password: c.GetPassword()})
	}
	return out
}
