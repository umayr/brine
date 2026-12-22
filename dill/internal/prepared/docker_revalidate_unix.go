//go:build linux || darwin

package prepared

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

// RevalidateNativeDockerUpdate compares saved actions with the current owned
// inventory on one retained Docker connection. It does not reconstruct the
// preview, evaluate Pkl, pull, admit, or execute anything. The caller must hold
// the target/stack coordination locks across this check, durable admission, and
// execution, preserve the qualified runtime/ownership guards, and separately
// check expiry, policy, stage and the exact journal predecessor. Its return
// value is not an execution authorization.
func RevalidateNativeDockerUpdate(ctx context.Context, target *coordination.Target, update BoundUpdate, owned operation.ManagedExpectation) error {
	if !matchesNativeTarget(target, update.Target) || !update.MatchesOwnership(owned) {
		return ErrEvidence
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !nativePreparedMembership(ctx, target, update) || !nativeNetwork(ctx, target, update.Stack, update.NetworkID) {
		return ErrEvidence
	}
	seen := make(map[string]bool, len(update.Replacements))
	for _, replacement := range update.Replacements {
		if !nativeContainer(ctx, target, update.Stack, replacement.ContainerName, replacement.OldID, update.NetworkID, "") {
			return ErrEvidence
		}
		if !seen[replacement.Image] {
			if nativeImage(ctx, target, replacement.Image) != replacement.ImageID {
				return ErrEvidence
			}
			seen[replacement.Image] = true
		}
	}
	if ctx.Err() != nil {
		return ErrEvidence
	}
	return nil
}

// VerifyNativeDockerReplacements returns exact new ownership only if the
// retained connection proves the complete new membership, original network,
// and immutable image in each replacement. This is not a health check.
func VerifyNativeDockerReplacements(ctx context.Context, target *coordination.Target, update BoundUpdate, ids []string) ([]operation.ManagedResource, error) {
	if !update.valid() || !matchesNativeTarget(target, update.Target) || len(ids) != len(update.Replacements) {
		return nil, ErrEvidence
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	seen := map[string]bool{update.NetworkID: true}
	for _, action := range update.Replacements {
		seen[action.OldID] = true
	}
	replaced := update
	replaced.Replacements = slices.Clone(update.Replacements)
	owned := []operation.ManagedResource{{Kind: "network", Name: update.Stack, ID: update.NetworkID}}
	for i, id := range ids {
		if !preflight.ValidID(id) || seen[id] {
			return nil, ErrEvidence
		}
		seen[id] = true
		replaced.Replacements[i].OldID = id
		owned = append(owned, operation.ManagedResource{Kind: "container", Name: update.Replacements[i].ContainerName, ID: id})
	}
	if !nativePreparedMembership(ctx, target, replaced) || !nativeNetwork(ctx, target, update.Stack, update.NetworkID) {
		return nil, ErrEvidence
	}
	for i, action := range update.Replacements {
		if !nativeContainer(ctx, target, update.Stack, action.ContainerName, ids[i], update.NetworkID, action.ImageID) {
			return nil, ErrEvidence
		}
	}
	if ctx.Err() != nil {
		return nil, ErrEvidence
	}
	operation.SortManaged(owned)
	return owned, nil
}

// MatchesOwnership checks the entire saved scope against trusted journal rows.
func (update BoundUpdate) MatchesOwnership(owned operation.ManagedExpectation) bool {
	if !update.valid() || owned.Mode != "update" || len(owned.Resources) != len(update.Replacements)+1 || !owned.Valid() {
		return false
	}
	containers := make(map[string]string, len(update.Replacements))
	for _, replacement := range update.Replacements {
		containers[replacement.ContainerName] = replacement.OldID
	}
	for _, resource := range owned.Resources {
		switch resource.Kind {
		case "network":
			if resource.Name != update.Stack || resource.ID != update.NetworkID {
				return false
			}
		case "container":
			if containers[resource.Name] != resource.ID {
				return false
			}
		}
	}
	return true
}

func nativePreparedMembership(ctx context.Context, target *coordination.Target, update BoundUpdate) bool {
	// Filter only by stack: an unexpected or unlabeled-as-managed member of
	// that stack still contradicts the complete reviewed inventory.
	filters, err := json.Marshal(map[string][]string{"label": {"dill.stack=" + update.Stack}})
	if err != nil {
		return false
	}
	query := url.Values{"all": {"1"}, "filters": {string(filters)}}
	var live []struct {
		ID     string `json:"Id"`
		Names  []string
		Labels map[string]string
	}
	if !inspect(ctx, target, "/containers/json?"+query.Encode(), &live) || len(live) != len(update.Replacements) {
		return false
	}
	remaining := make(map[string]string, len(update.Replacements))
	for _, replacement := range update.Replacements {
		remaining[replacement.OldID] = "/" + replacement.ContainerName
	}
	for _, row := range live {
		if len(row.Names) != 1 || remaining[row.ID] != row.Names[0] || !nativeOwned(row.Labels, update.Stack) {
			return false
		}
		delete(remaining, row.ID)
	}
	return len(remaining) == 0
}
