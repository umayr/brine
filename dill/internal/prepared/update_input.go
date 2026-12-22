// Package prepared contains bounded inputs for the planned managed update
// path. These inputs alone are neither an approved candidate nor an execution
// record. The target must independently qualify all live and image facts.
package prepared

import (
	"errors"
	"reflect"
	"sort"

	"github.com/distribution/reference"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/preflight"
)

const maxServices = 32

var ErrUnsupported = errors.New("configuration is outside the prepared update subset")

// UpdateInput is a narrow, non-secret, deterministic projection of already
// evaluated configuration. It does not carry the Pkl, paths or environment.
type UpdateInput struct {
	Stack    string
	Services []ServiceInput
}

type ServiceInput struct {
	Name          string
	ContainerName string
	Image         string // canonical repository@sha256; availability is not asserted here
}

// ProjectUpdateInput accepts the initial default-network, no-restart,
// digest-pinned Docker subset. An explicit pull policy of never is mandatory.
// Any meaningful field not projected into the typed input is rejected rather
// than silently changing runtime behavior.
func ProjectUpdateInput(cfg *config.DillConfig, stack string) (UpdateInput, error) {
	if cfg == nil || cfg.Engine != "docker" || cfg.Name != stack || !preflight.ValidName(stack) || len(cfg.Services) == 0 || len(cfg.Services) > maxServices {
		return UpdateInput{}, ErrUnsupported
	}
	unprojected := *cfg
	unprojected.Name, unprojected.Engine, unprojected.Services = "", "", nil
	if !emptyFields(reflect.ValueOf(unprojected)) {
		return UpdateInput{}, ErrUnsupported
	}
	result := UpdateInput{Stack: stack, Services: make([]ServiceInput, 0, len(cfg.Services))}
	for name, service := range cfg.Services {
		if !preflight.ValidName(name) || service == nil || service.PullPolicy != "never" ||
			(service.Restart != "no" && service.Restart != "") || !canonicalDigestImage(service.Image) {
			return UpdateInput{}, ErrUnsupported
		}
		unexpected := *service
		unexpected.Image, unexpected.PullPolicy, unexpected.Restart = "", "", ""
		// BaseDir is loader metadata. No path-bearing service field is accepted.
		unexpected.BaseDir = ""
		if !emptyFields(reflect.ValueOf(unexpected)) {
			return UpdateInput{}, ErrUnsupported
		}
		container := service.EffectiveContainerName(stack, name)
		if !preflight.ValidName(container) {
			return UpdateInput{}, ErrUnsupported
		}
		result.Services = append(result.Services, ServiceInput{Name: name, ContainerName: container, Image: service.Image})
	}
	sort.Slice(result.Services, func(i, j int) bool { return result.Services[i].Name < result.Services[j].Name })
	return result, nil
}

// Empty collections and zero fields may be supplied by normalization; future
// nonzero fields must be deliberately projected or they are rejected here.
func emptyFields(v reflect.Value) bool {
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Map, reflect.Slice:
			if f.Len() != 0 {
				return false
			}
		default:
			if !f.IsZero() {
				return false
			}
		}
	}
	return true
}

func canonicalDigestImage(s string) bool {
	if len(s) > 384 {
		return false
	}
	named, err := reference.ParseNormalizedNamed(s)
	if err != nil || named.String() != s {
		return false
	}
	digested, ok := named.(reference.Digested)
	_, tagged := named.(reference.Tagged)
	return ok && !tagged && preflight.ValidDigest(digested.Digest().String())
}
