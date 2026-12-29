package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	dill "github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// dockerHub is what dill.LoginRegistry calls Docker Hub.
const dockerHub = "docker.io"

// Registry is the registry whose login a pull of the image takes on the host,
// or empty where only the host's own settings say who is asked.
func (s Support) Registry(image string) string {
	if s.Podman {
		return dill.LoginRegistry(dill.Podman, image)
	}
	return dill.LoginRegistry(dill.Docker, image)
}

// PullLogin is the saved login the host may use to pull the image, or nil when
// there is none or the host does not take one.
func (s *Service) PullLogin(host string, support Support, image string) (*agentapi.RegistryCredentials, error) {
	registry := support.Registry(image)
	if registry == dockerHub && !support.SavedHubLogin {
		return nil, nil
	}
	return s.savedLogin(host, support, registry)
}

// CheckLogin is PullLogin for asking the image's registry. The agent asks it
// itself, whatever the engine's settings are.
func (s *Service) CheckLogin(host string, support Support, image string) (*agentapi.RegistryCredentials, error) {
	return s.savedLogin(host, support, dill.LoginRegistry(dill.Docker, image))
}

// LoginRegistries names the registry of each image that a pull on the host would
// use a saved login for. A host that does not answer counts as taking them all.
func (s *Service) LoginRegistries(ctx context.Context, host string, images []string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	support, err := s.Supports(ctx, host)
	if err != nil {
		support = Support{Deploy: true, SavedHubLogin: true}
	}
	out := map[string]string{}
	for _, image := range images {
		login, err := s.PullLogin(host, support, image)
		if err != nil {
			return nil, err
		}
		if login != nil {
			out[image] = login.GetRegistry()
		}
	}
	return out, nil
}

func (s *Service) savedLogin(host string, support Support, registry string) (*agentapi.RegistryCredentials, error) {
	if s.Login == nil || !support.Deploy || registry == "" {
		return nil, nil
	}
	return s.Login(host, registry)
}

// planLogins are the saved logins to apply the plan with, one for each
// registry.
func (s *Service) planLogins(host string, support Support, plan *agentapi.DeployPlan) ([]*agentapi.RegistryCredentials, error) {
	var out []*agentapi.RegistryCredentials
	for _, image := range pulledBy(plan) {
		login, err := s.PullLogin(host, support, image)
		if err != nil {
			return nil, err
		}
		if login != nil && !slices.ContainsFunc(out, func(l *agentapi.RegistryCredentials) bool { return l.GetRegistry() == login.GetRegistry() }) {
			out = append(out, login)
		}
	}
	return out, nil
}

// pulledBy are the images that applying the plan may pull. Its changes have
// those of the services and hook jobs of an up, but not those of its snapshot
// commands, nor any of a job run.
func pulledBy(plan *agentapi.DeployPlan) []string {
	var out []string
	for _, c := range plan.GetChanges() {
		if c.GetVerb() == "pull" {
			out = append(out, c.GetResource().GetName())
		}
	}
	for _, image := range plan.GetImages().GetItems() {
		pulls := image.GetPull() == "always" || (image.GetPull() == "missing" && image.GetId() == "")
		// A save goes by what an earlier deploy saw, whose image may be gone
		// since: see Service.pullPlan.
		if Action(plan.GetAction()) == ActionSave {
			pulls = image.GetPull() != "never"
		}
		if pulls && (len(image.GetSnapshots()) > 0 || Action(plan.GetAction()) == ActionJob) {
			out = append(out, image.GetReference())
		}
	}
	return out
}

// LoginNotSent is why a host did not send a saved login, by the word its agent
// gave.
func LoginNotSent(why string) error {
	return cmp.Or(dill.LoginBlock(why), errors.New("the host found it unsafe"))
}
