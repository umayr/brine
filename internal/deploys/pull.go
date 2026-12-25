package deploys

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hostengine"
)

// The images of an update, pulled on the stack's host through its agent.

// PullError is an update stopped at an image, before any plan. Unknown is set
// when whether the image was pulled is not known, and Login when the registry
// definitely refused for a missing or wrong login.
type PullError struct {
	Image   string
	Unknown bool
	Login   bool
	// Registry is who was asked, where that is known. Saved and Given say which
	// login was used, if any.
	Registry     string
	Saved, Given bool
	// NotSent is why the host did not send the saved login, so nothing was pulled.
	NotSent error
}

// Refusal says which registry refused, and whether a saved login was used.
func (e *PullError) Refusal() string {
	who := cmp.Or(e.Registry, "the registry")
	switch {
	case e.Saved:
		return who + " refused the saved login, or it has no access to this image"
	case e.Given:
		return who + " refused the login you gave, or it has no access to this image; no saved login was used"
	}
	return who + " refused it, and no saved login was used"
}

func (e *PullError) Error() string {
	if e.NotSent != nil {
		return "the login for " + cmp.Or(e.Registry, "the registry of "+e.Image) + " was not sent: " + e.NotSent.Error()
	}
	if e.Login {
		return "the pull of " + e.Image + " was refused: " + e.Refusal()
	}
	if e.Unknown {
		return "the pull of " + e.Image + " could not be confirmed"
	}
	return "the pull of " + e.Image + " failed"
}

// ErrRegistryLogin refuses credentials that are not for the registry of an
// image the update pulls. Nothing is pulled.
var ErrRegistryLogin = errors.New("registry credentials need a registry named by one of the images, a username and a password or token; Docker Hub is not accepted")

// PlatformNeverError refuses an update that could only pull as it applies, for
// a service's platform, while another service must never be pulled: that pull
// policy would be overridden for every service.
type PlatformNeverError struct{ Platform, Never []string }

func (e *PlatformNeverError) Error() string {
	return "platform set by " + strings.Join(e.Platform, ", ") + "; pull policy never on " + strings.Join(e.Never, ", ")
}

// PlatformLoginError refuses an update that could only pull as it applies, for
// a service's platform, while an image needs a login: an agent that cannot pull
// a platform is older than saved logins, so a review of it could never be
// applied.
type PlatformLoginError struct{ Platform, Login []string }

func (e *PlatformLoginError) Error() string {
	return "platform set by " + strings.Join(e.Platform, ", ") + "; registry login needed by " + strings.Join(e.Login, ", ") +
		"; pull the images on the host first, then deploy"
}

// pull fetches the images of an update, unless it has them already, before its
// plan, which then pulls nothing. Where the agent cannot pull a platform the
// project sets, nothing is pulled beforehand: the plan pulls when it is applied,
// unless a service's policy is never or an image needs a login, which refuse the
// update.
func (s *Service) pull(ctx context.Context, u *Update, logins []engine.RegistryPullCredentials, progress func(string)) error {
	if u.In.Pulled {
		return nil
	}
	if len(u.Pulls.Platform) > 0 && len(u.Pulls.Kept) > 0 {
		return &PlatformNeverError{Platform: u.Pulls.Platform, Never: u.Pulls.Kept}
	}
	if err := checkLogins(u.Pulls.Refs(), logins); err != nil {
		return err
	}
	if progress == nil {
		progress = func(string) {}
	}
	host := hostengine.New(s.Requests.Dir, u.In.Host)
	if len(u.Pulls.Platform) > 0 {
		if need := loginNeeded(ctx, host, u.Pulls, logins); len(need) > 0 {
			return &PlatformLoginError{Platform: u.Pulls.Platform, Login: need}
		}
		// A login for an image that needs none has nothing to be used for.
		if len(logins) > 0 {
			return ErrRegistryLogin
		}
		return nil
	}
	support, err := s.Requests.Supports(ctx, u.In.Host)
	if err != nil {
		return err
	}
	// All of them before the first pull, so that saved logins that cannot be
	// read stop the update while nothing was pulled.
	used, err := s.logins(u.In.Host, support, u.Pulls.Refs(), logins)
	if err != nil {
		return err
	}
	checked := map[string]bool{} // registries the host asked before their first pull
	for i, pull := range u.Pulls.Images {
		position := fmt.Sprintf("%d of %d: %s", i+1, len(u.Pulls.Images), pull.Name())
		login := used[pull.Ref]
		if login != nil && login.Saved {
			progress("Pulling " + position + " with the saved login for " + login.Registry)
			login.Checked = checked[login.Registry]
			checked[login.Registry] = true
		} else {
			progress("Pulling " + position)
		}
		if err := pullImage(ctx, host, pull, login, progress); err != nil {
			if refused := (*PullError)(nil); errors.As(err, &refused) {
				refused.Registry = support.Registry(pull.Ref)
			}
			return err
		}
		progress("Pulled " + position)
	}
	u.In.Pulled = true
	return nil
}

// logins are the login each image is pulled with: the one given for its
// registry, or else the one saved in Brine.
func (s *Service) logins(host string, support hostdeploy.Support, refs []string, given []engine.RegistryPullCredentials) (map[string]*engine.RegistryPullCredentials, error) {
	out := map[string]*engine.RegistryPullCredentials{}
	for _, ref := range refs {
		if i := slices.IndexFunc(given, func(c engine.RegistryPullCredentials) bool { return c.Registry == registryOf(ref) }); i >= 0 {
			out[ref] = &given[i]
			continue
		}
		saved, err := s.Requests.PullLogin(host, support, ref)
		if err != nil {
			return nil, err
		}
		if saved != nil {
			out[ref] = &engine.RegistryPullCredentials{Registry: saved.GetRegistry(), Username: saved.GetUsername(), Password: saved.GetPassword(), Saved: true}
		}
	}
	return out, nil
}

// imageAccessTimeout bounds each question about whether an image needs a login.
const imageAccessTimeout = 30 * time.Second

// Registries are, of the images an update pulls, those pulled from with a login
// saved in Brine, and those that can take one given for this update.
func (s *Service) Registries(ctx context.Context, u *Update) (saved, open []string, err error) {
	support, err := s.Requests.Supports(ctx, u.In.Host)
	if err != nil {
		return nil, nil, err
	}
	logins, err := s.logins(u.In.Host, support, u.Pulls.Refs(), nil)
	if err != nil {
		return nil, nil, err
	}
	for _, ref := range u.Pulls.Refs() {
		// Nothing to type where a login is saved.
		if login := logins[ref]; login != nil {
			if !slices.Contains(saved, login.Registry) {
				saved = append(saved, login.Registry)
			}
			continue
		}
		registry := registryOf(ref)
		probe := engine.RegistryPullCredentials{Registry: registry, Username: "u", Password: "p"}
		if !slices.Contains(open, registry) && engine.ValidRegistryPull(ref, probe) {
			open = append(open, registry)
		}
	}
	return saved, open, nil
}

// loginNeeded names the services and jobs whose image the host's engine cannot
// read without a login. An image nothing clear is known about counts only when
// a login was given for its registry.
func loginNeeded(ctx context.Context, host *hostengine.Engine, pulls hostdeploy.UpdatePulls, logins []engine.RegistryPullCredentials) []string {
	var out []string
	for _, ref := range pulls.Refs() {
		probe, cancel := context.WithTimeout(ctx, imageAccessTimeout)
		access := host.CheckImageAccess(probe, ref)
		cancel()
		given := slices.ContainsFunc(logins, func(c engine.RegistryPullCredentials) bool { return c.Registry == registryOf(ref) })
		if access == engine.ImageAccessLoginRequired || (access == engine.ImageAccessUnknown && given) {
			out = append(out, pulls.Users[ref]...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func registryOf(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}
	return reference.Domain(named)
}

// checkLogins refuses, before anything is pulled, a login that no image of the
// update can take.
func checkLogins(images []string, logins []engine.RegistryPullCredentials) error {
	seen := map[string]bool{}
	for _, login := range logins {
		if seen[login.Registry] || !slices.ContainsFunc(images, func(ref string) bool {
			return registryOf(ref) == login.Registry && engine.ValidRegistryPull(ref, login)
		}) {
			return ErrRegistryLogin
		}
		seen[login.Registry] = true
	}
	return nil
}

// pullImage makes one pull. Only progress that ended cleanly is a success.
func pullImage(ctx context.Context, host *hostengine.Engine, pull hostdeploy.Pull, login *engine.RegistryPullCredentials, progress func(string)) error {
	var stream io.ReadCloser
	var err error
	ref := pull.Ref
	switch {
	case pull.Platform != "":
		stream, err = host.PullImagePlatform(ctx, ref, pull.Platform, login)
	case login != nil:
		stream, err = host.PullImageWithRegistryCredentials(ctx, ref, *login)
	default:
		stream, err = host.PullImage(ctx, ref)
	}
	if err != nil {
		// These say the agent or engine refused, or was never reached.
		refused := errors.Is(err, cerrdefs.ErrPermissionDenied) || errors.Is(err, cerrdefs.ErrInvalidArgument) || errors.Is(err, cerrdefs.ErrNotFound) ||
			errors.Is(err, cerrdefs.ErrConflict) || (errors.Is(err, cerrdefs.ErrUnavailable) && !hostengine.TimedOut(err))
		return &PullError{Image: ref, Unknown: !refused || errors.Is(err, hostengine.ErrResultUnknown) || ctx.Err() != nil}
	}
	defer stream.Close()
	steps := &layerProgress{emit: progress}
	said, complete := engine.ReadPullProgress(io.TeeReader(stream, steps))
	switch {
	case said == "" && complete && ctx.Err() == nil:
		return nil
	case said == "":
		return &PullError{Image: ref, Unknown: true}
	case steps.notSent != nil:
		return &PullError{Image: ref, NotSent: steps.notSent}
	case steps.login:
		return &PullError{Image: ref, Login: true, Saved: login != nil && login.Saved, Given: login != nil && !login.Saved}
	}
	return &PullError{Image: ref}
}

// layerProgress passes on the engine's steps for each layer. Only fixed status
// words and a short hex ID are repeated, never other text of the registry's.
type layerProgress struct {
	emit  func(string)
	line  []byte
	login bool // the agent reported that the registry needs a login
	// notSent is why the agent did not send the login.
	notSent error
}

func (p *layerProgress) Write(b []byte) (int, error) {
	for _, c := range b {
		if c != '\n' {
			if len(p.line) < 4096 {
				p.line = append(p.line, c)
			}
			continue
		}
		var record struct{ Status, ID, Error string }
		err := json.Unmarshal(p.line, &record)
		p.login = p.login || (err == nil && record.Error == agentapi.PullLoginText)
		if why, ok := strings.CutPrefix(record.Error, agentapi.PullNotSentText); err == nil && ok {
			p.notSent = hostdeploy.LoginNotSent(why)
		}
		if err == nil && slices.Contains([]string{"Pulling fs layer", "Download complete", "Pull complete", "Already exists"}, record.Status) && len(record.ID) <= 64 && strings.Trim(record.ID, "0123456789abcdef") == "" {
			p.emit("  " + record.Status + " " + record.ID)
		}
		p.line = p.line[:0]
	}
	return len(b), nil
}
