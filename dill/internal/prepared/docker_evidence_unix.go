//go:build linux || darwin

package prepared

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

const maxInspectBytes = 2 << 20

// BindNativeDockerUpdate reads evidence using only the supplied retained target.
// The caller must generate the preview under its coordination lock with this
// same Target; matching digests do not prove which session generated a preview.
// This function does not admit, execute, or maintain the lock for the caller.
func BindNativeDockerUpdate(ctx context.Context, target *coordination.Target, input UpdateInput, preview preflight.Result, owned operation.ManagedExpectation) (BoundUpdate, error) {
	count := len(input.Services)
	if preview.Target == nil || !matchesNativeTarget(target, *preview.Target) ||
		!preflight.ValidName(input.Stack) || count == 0 || count > maxServices || len(preview.Resources) != count+1 ||
		preview.Validate(0) != nil || owned.Mode != "update" || len(owned.Resources) != count+1 || !owned.Matches(preview.Resources) {
		return BoundUpdate{}, ErrEvidence
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var networkID string
	for _, resource := range preview.Resources {
		if resource.Kind == "network" && resource.Name == input.Stack && resource.Presence == "present" && preflight.ValidID(resource.Identity) {
			networkID = resource.Identity
		}
	}
	if networkID == "" || !nativeNetwork(ctx, target, input.Stack, networkID) {
		return BoundUpdate{}, ErrEvidence
	}
	containers := make([]ContainerEvidence, 0, count)
	for _, resource := range preview.Resources {
		if resource.Kind == "network" {
			continue
		}
		if resource.Kind != "container" || resource.Action != "recreate" || resource.Presence != "present" || !preflight.ValidID(resource.Identity) ||
			!nativeContainer(ctx, target, input.Stack, resource.Name, resource.Identity, networkID, "") {
			return BoundUpdate{}, ErrEvidence
		}
		containers = append(containers, ContainerEvidence{ID: resource.Identity, MountFree: true})
	}
	images := make([]ImageEvidence, 0, count)
	seen := make(map[string]bool, count)
	for _, service := range input.Services {
		if seen[service.Image] {
			continue
		}
		if !canonicalDigestImage(service.Image) {
			return BoundUpdate{}, ErrEvidence
		}
		id := nativeImage(ctx, target, service.Image)
		if id == "" {
			return BoundUpdate{}, ErrEvidence
		}
		seen[service.Image] = true
		images = append(images, ImageEvidence{Reference: service.Image, ID: id, MountFree: true})
	}
	if ctx.Err() != nil {
		return BoundUpdate{}, ErrEvidence
	}
	return BindUpdate(input, preview, owned, containers, images)
}

func matchesNativeTarget(target *coordination.Target, expected preflight.Target) bool {
	endpoint := target.NativeLinuxSocketDigest()
	return endpoint != "" && expected.Engine == "docker" &&
		(expected.EndpointDigest == endpoint || expected.EndpointDigest == target.EndpointDigest()) && expected.QualifiedIdentityDigest == "sha256:"+target.Identity()
}

func nativeNetwork(ctx context.Context, target *coordination.Target, stack, id string) bool {
	var data struct {
		ID                  string `json:"Id"`
		Name, Driver, Scope string
		Labels              map[string]string
	}
	return inspect(ctx, target, "/networks/"+id, &data) && data.ID == id && data.Name == stack && data.Driver == "bridge" && data.Scope == "local" && nativeOwned(data.Labels, stack)
}

func nativeContainer(ctx context.Context, target *coordination.Target, stack, name, id, networkID, expectedImageID string) bool {
	var data struct {
		ID     string `json:"Id"`
		Name   string
		Image  string
		Mounts json.RawMessage
		Config *struct {
			Labels  map[string]string
			Volumes json.RawMessage
		}
		HostConfig *struct {
			Binds, VolumesFrom []string
			Mounts             []json.RawMessage
			Tmpfs              map[string]string
		}
		NetworkSettings *struct {
			Networks map[string]*struct{ NetworkID string }
		}
	}
	if !inspect(ctx, target, "/containers/"+id+"/json", &data) || data.ID != id || data.Name != "/"+name || (expectedImageID != "" && data.Image != expectedImageID) ||
		data.Config == nil || data.HostConfig == nil || data.NetworkSettings == nil || !nativeOwned(data.Config.Labels, stack) ||
		!emptyCollection[[]json.RawMessage](data.Mounts) || !emptyCollection[map[string]json.RawMessage](data.Config.Volumes) ||
		len(data.HostConfig.Binds)+len(data.HostConfig.Mounts)+len(data.HostConfig.VolumesFrom)+len(data.HostConfig.Tmpfs) != 0 || len(data.NetworkSettings.Networks) != 1 {
		return false
	}
	if expectedImageID != "" && data.Config.Labels["dill.service"] != strings.TrimPrefix(name, stack+"_") {
		return false
	}
	attached := data.NetworkSettings.Networks[stack]
	return attached != nil && attached.NetworkID == networkID
}

func nativeImage(ctx context.Context, target *coordination.Target, name string) string {
	var data struct {
		ID          string `json:"Id"`
		RepoDigests []string
		Config      *struct{ Volumes map[string]json.RawMessage }
	}
	if !inspect(ctx, target, "/images/"+url.PathEscape(name)+"/json", &data) || !preflight.ValidDigest(data.ID) || data.Config == nil || len(data.Config.Volumes) != 0 {
		// Docker's OCI image configuration omits an empty Volumes map.
		// The Config object itself is required; malformed fields fail inspect.
		return ""
	}
	for _, candidate := range data.RepoDigests {
		normalized, err := reference.ParseNormalizedNamed(candidate)
		if err == nil && normalized.String() == name {
			return data.ID
		}
	}
	return ""
}

func nativeOwned(labels map[string]string, stack string) bool {
	return labels["dill.managed"] == "true" && labels["dill.stack"] == stack
}

func emptyCollection[T ~[]json.RawMessage | ~map[string]json.RawMessage](raw json.RawMessage) bool {
	var value T
	return len(raw) > 0 && json.Unmarshal(raw, &value) == nil && len(value) == 0
}

func inspect(ctx context.Context, target *coordination.Target, path string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coordination.Endpoint+path, nil)
	if err != nil {
		return false
	}
	resp, err := target.Client().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInspectBytes+1))
	return err == nil && len(data) <= maxInspectBytes && json.Unmarshal(data, out) == nil
}
