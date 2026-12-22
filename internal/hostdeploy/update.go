package hostdeploy

import (
	"errors"
	"fmt"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
)

// ServiceImage is what a project says about one service's image that Dill's
// plan does not.
type ServiceImage struct {
	PullPolicy, Platform string
}

// UpdatePulls says what an update does about each image Dill would pull.
type UpdatePulls struct {
	Images []string // to pull before the plan
	Kept   []string // services whose pull policy is never
	// NotPulled are those of Kept whose image no other service or job has
	// pulled.
	NotPulled []string
	// Platform names services whose platform a pull through the agent cannot
	// ask for. When there is one, nothing is pulled beforehand, so that the
	// wrong image is never fetched.
	Platform []string
}

// ErrUnknownService means the plan and the project do not name the same
// services, so what may be pulled is not known.
var ErrUnknownService = errors.New("the plan names a service the project does not")

// PullsOf reads the images to pull from a plan made with pull policy always.
func PullsOf(plan *agentapi.DeployPlan, services map[string]ServiceImage) (UpdatePulls, error) {
	var out UpdatePulls
	for _, c := range plan.GetChanges() {
		if c.GetVerb() != "pull" {
			continue
		}
		// A job's image is listed only when the job itself would pull it.
		pull := len(c.GetJobs()) > 0
		var never []string
		for _, name := range c.GetServices() {
			service, ok := services[name]
			switch {
			case !ok:
				return out, fmt.Errorf("%w: %s", ErrUnknownService, name)
			case service.PullPolicy == "never":
				never = append(never, name)
				continue
			case service.Platform != "":
				out.Platform = append(out.Platform, name)
			}
			pull = true
		}
		out.Kept = append(out.Kept, never...)
		if pull {
			out.Images = append(out.Images, c.GetResource().GetName())
		} else {
			out.NotPulled = append(out.NotPulled, never...)
		}
	}
	slices.Sort(out.Kept)
	slices.Sort(out.NotPulled)
	slices.Sort(out.Platform)
	return out, nil
}
