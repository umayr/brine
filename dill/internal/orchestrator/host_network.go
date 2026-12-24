package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"runtime"
	"strings"
)

var containerMarkers = []string{"/.dockerenv", "/run/.containerenv", "/run/systemd/container"}

// SameHost reports whether this process is shown to be in the engine's network
// namespace. A container can be given the host's name, so a marker decides.
func SameHost(goos, hostname, kernel, engineHostname, engineKernel string, contained bool) bool {
	return goos == "linux" && !contained && hostname != "" && kernel != "" &&
		hostname == engineHostname && kernel == engineKernel
}

func inContainer() bool {
	for _, marker := range containerMarkers {
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// SharesHostNetwork is SameHost for this process and an engine. It is false for
// whatever cannot be read.
func SharesHostNetwork(ctx context.Context, engine any) bool {
	source, ok := engine.(interface {
		HostIdentity(context.Context) (string, string, error)
	})
	if !ok || runtime.GOOS != "linux" {
		return false
	}
	engineHostname, engineKernel, err := source.HostIdentity(ctx)
	if err != nil {
		return false
	}
	hostname, err := os.Hostname()
	if err != nil {
		return false
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && SameHost(runtime.GOOS, hostname, strings.TrimSpace(string(kernel)), engineHostname, engineKernel, inContainer())
}
