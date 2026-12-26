package hostdeploy

import (
	"slices"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
)

// Pull is one image an update pulls. Platform is empty for the engine's own.
type Pull struct{ Ref, Platform string }

// Name is the image as people are told of it, with the platform a service sets.
func (p Pull) Name() string {
	if p.Platform != "" {
		return p.Ref + " (" + p.Platform + ")"
	}
	return p.Ref
}

// UpdatePulls says what an update does about each image of the stack.
type UpdatePulls struct {
	Images []Pull   // to pull before the plan
	Kept   []string // services whose pull policy is never
	// NotPulled are those of Kept whose image no other service or job has
	// pulled.
	NotPulled []string
	// Users names, for each of Images, the services and jobs it is pulled for.
	Users map[string][]string
}

// Refs are the images to pull, each once.
func (p UpdatePulls) Refs() []string {
	var out []string
	for _, pull := range p.Images {
		out = append(out, pull.Ref)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ErrNoImages means the host's plan does not say which images the stack runs,
// so what may be pulled is not known.
var ErrNoImages = NamedForAPI("project_images_unavailable", NewNotSent("the host's plan does not say which images the stack runs"))

// ErrImageName refuses a plan that names an image by something no registry has.
var ErrImageName = NamedForAPI("project_images_unavailable", NewNotSent("the host's plan has an image with no valid image name"))

// PullsOf reads the images to pull from a plan made with the project's own pull
// policies. A service's image is pulled unless its policy is never. A job keeps
// its policy when it runs, so its image is pulled here when that is always, or
// when the image is not there.
func PullsOf(plan *agentapi.DeployPlan) (UpdatePulls, error) {
	var out UpdatePulls
	images := plan.GetImages()
	if images == nil {
		return out, ErrNoImages
	}
	pulled := map[Pull]bool{}
	var never []*agentapi.PlannedImage
	for _, image := range images.GetItems() {
		pull := Pull{image.GetReference(), image.GetPlatform()}
		kept := image.GetPull() == "never"
		if kept {
			out.Kept = append(out.Kept, image.GetServices()...)
			never = append(never, image)
		}
		// The services of an image with policy never are not why it would be
		// pulled; a job that needs it is.
		services := !kept && len(image.GetServices()) > 0
		job := !kept && len(image.GetJobs()) > 0 && (image.GetPull() == "always" || image.GetId() == "")
		if !services && !job {
			continue
		}
		if _, err := reference.ParseNormalizedNamed(pull.Ref); err != nil {
			return UpdatePulls{}, ErrImageName
		}
		var users []string
		for _, job := range image.GetJobs() {
			users = append(users, "job "+job)
		}
		if services {
			users = append(users, image.GetServices()...)
		}
		if out.Users == nil {
			out.Users = map[string][]string{}
		}
		out.Users[pull.Ref] = append(out.Users[pull.Ref], users...)
		if !pulled[pull] {
			pulled[pull] = true
			out.Images = append(out.Images, pull)
		}
	}
	for _, image := range never {
		if !pulled[Pull{image.GetReference(), image.GetPlatform()}] {
			out.NotPulled = append(out.NotPulled, image.GetServices()...)
		}
	}
	slices.Sort(out.Kept)
	out.Kept = slices.Compact(out.Kept)
	slices.Sort(out.NotPulled)
	out.NotPulled = slices.Compact(out.NotPulled)
	return out, nil
}
