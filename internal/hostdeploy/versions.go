package hostdeploy

import (
	"context"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// ShortImageID is the first 12 characters of an image ID, as plans show it.
func ShortImageID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

// imageVersions reads what the images a plan names say their versions are: the
// ones it will run and, from the changes, the ones running. It only words what
// is shown, so a list that cannot be read leaves them out.
func imageVersions(ctx context.Context, c agentapi.HostServiceClient, plan *agentapi.DeployPlan) map[string]string {
	want := map[string]bool{}
	for _, image := range plan.GetImages().GetItems() {
		want[ShortImageID(image.GetId())] = true
	}
	for _, change := range plan.GetChanges() {
		for _, f := range change.GetFields() {
			if f.GetName() == "image_id" {
				want[ShortImageID(f.GetBefore())], want[ShortImageID(f.GetAfter())] = true, true
			}
		}
	}
	delete(want, "")
	if len(want) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	list, err := c.ListImages(ctx, &agentapi.ListImagesRequest{})
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, image := range list.GetImages() {
		if id := ShortImageID(image.GetId()); want[id] && image.GetVersion() != "" {
			out[id] = image.GetVersion()
		}
	}
	return out
}
