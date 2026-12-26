package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	logger "github.com/umayr/brine/dill/internal/log"
)

// CarriedVolumesLabel marks a container holding the data of the container it
// replaced. An engine that creates one does not remove it if it fails to
// start, and up's teardown keeps it too. The label is there for people: nothing
// reads it.
const CarriedVolumesLabel = config.SystemLabelPrefix + "carried-volumes"

// ErrVolumesUnread refuses to replace a container whose volumes the engine did
// not describe: an anonymous one would be lost.
var ErrVolumesUnread = errors.New("cannot tell which of the container's volumes are anonymous")

// Docker labels the volumes it names itself with this.
const dockerAnonymousLabel = "com.docker.volume.anonymous"

// dockerAnonymous reports a volume Docker named itself. Docker before 23 set no
// label and a later one never adds it, so such a volume is known by its name:
// 64 hex digits. Carrying a volume a recipe once gave such a name is harmless.
func dockerAnonymous(name string, labels map[string]string) bool {
	if _, ok := labels[dockerAnonymousLabel]; ok {
		return true
	}
	return len(name) == 64 && strings.Trim(name, "0123456789abcdef") == ""
}

// CarriedVolumes returns the anonymous volumes of the live container that its
// replacement mounts by name: those the service mounts nothing over.
func CarriedVolumes(svc *config.Service, live *LiveConfig) ([]config.VolumeMount, error) {
	if live == nil {
		return nil, nil
	}
	if live.VolumesUnread {
		return nil, ErrVolumesUnread
	}
	if len(live.AnonymousVolumes) == 0 {
		return nil, nil
	}
	mounts, err := svc.NormalizedVolumes()
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, m := range mounts {
		taken[path.Clean(m.Target)] = true
	}
	for _, secret := range svc.Secrets {
		taken[path.Clean(secret.Target)] = true
	}
	var carried []config.VolumeMount
	for _, m := range live.AnonymousVolumes {
		if !taken[path.Clean(m.Target)] {
			carried = append(carried, m)
		}
	}
	return carried, nil
}

// DescribeVolumes names volumes so that they can be found by hand.
func DescribeVolumes(volumes []config.VolumeMount) string {
	var text strings.Builder
	for i, v := range volumes {
		if i > 0 {
			text.WriteString(", ")
		}
		text.WriteString(fmt.Sprintf("data volume %s at %s", v.Source, v.Target))
	}
	return text.String()
}

// KeptError is a failed start of a container that holds carried data, and so
// was not removed.
type KeptError struct{ Err error }

func (e *KeptError) Error() string {
	return e.Err.Error() + "; " + KeptMessage
}
func (e *KeptError) Unwrap() error { return e.Err }

// KeptMessage says what became of a failed container that holds data.
const KeptMessage = "the container was kept because it holds data, and the next up continues from it"

// stopKept stops a container that is kept, so that its restart policy does not
// go on trying. It may already be stopped.
func stopKept(ctx context.Context, stop func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedStartCleanupTimeout)
	defer cancel()
	if err := stop(ctx); err != nil {
		logger.Warn("could not stop the kept container", "err", err)
	}
}
