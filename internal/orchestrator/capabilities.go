package orchestrator

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/dill/internal/config"
)

// Capabilities describes adapter-level support, not host permissions or runtime
// availability. It is an in-process contract, not a versioned operation protocol.
type Capabilities struct {
	Engine           string   `json:"engine"`
	Devices          bool     `json:"devices"`
	UnpublishedPorts bool     `json:"unpublishedPorts"`
	NetworkModes     []string `json:"networkModes"` // empty means engine-native modes
	LogDrivers       []string `json:"logDrivers"`
	LogRotation      bool     `json:"logRotation"` // logging maxFile and compress
}

// DiscoverCapabilities returns a fresh snapshot of the adapter's known limits.
func DiscoverCapabilities(engine string) (Capabilities, error) {
	switch engine {
	case "docker":
		return Capabilities{Engine: "docker", Devices: true, UnpublishedPorts: true, LogDrivers: []string{"json-file", "local", "journald", "none"}, LogRotation: true}, nil
	case "", "podman":
		return Capabilities{Engine: "podman", NetworkModes: []string{"host", "none"}, LogDrivers: []string{"json-file", "journald", "none"}}, nil
	default:
		return Capabilities{}, fmt.Errorf("unknown engine %q", engine)
	}
}

// ValidateCapabilities rejects unsupported intent before any deployment mutation.
// It does not replace configuration validation or target-side checks.
func ValidateCapabilities(engine string, services map[string]*config.Service) error {
	caps, err := DiscoverCapabilities(engine)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		svc := services[name]
		if svc == nil {
			return fmt.Errorf("service %q: nil service", name)
		}
		if !caps.Devices && len(svc.Devices) > 0 {
			return fmt.Errorf("service %q: %s adapter does not support device mappings", name, caps.Engine)
		}
		if caps.Engine == "podman" && svc.NetworkMode != "" && svc.NetworkMode != "host" && svc.NetworkMode != "none" {
			return fmt.Errorf("service %q: podman adapter does not support network mode %q (supported: host, none)", name, svc.NetworkMode)
		}
		if l := svc.Logging; l != nil {
			if !slices.Contains(caps.LogDrivers, l.Driver) {
				return fmt.Errorf("service %q: %s adapter does not support the %q log driver (supported: %s)", name, caps.Engine, l.Driver, strings.Join(caps.LogDrivers, ", "))
			}
			if !caps.LogRotation && (l.MaxFile != nil || l.Compress != nil) {
				return fmt.Errorf("service %q: %s adapter supports only logging maxSize; maxFile and compress are not supported", name, caps.Engine)
			}
		}
		if !caps.UnpublishedPorts {
			ports, err := config.NormalizePorts(svc.Ports)
			if err != nil {
				return fmt.Errorf("service %q: %w", name, err)
			}
			for _, p := range ports {
				if strings.TrimSpace(p.Published) == "" {
					return fmt.Errorf("service %q: podman adapter does not support unpublished port %s/%s", name, p.Target, p.Protocol)
				}
			}
		}
	}
	return nil
}

// ValidateMultiNetwork rejects, before any mutation, a service attached to
// several networks on a Podman server older than 5: there a container's
// resolv.conf lists one aardvark-dns server per network and only the first
// answers, so names on its other networks fail to resolve.
func ValidateMultiNetwork(engine, version string, major uint64, service string, attachments int) error {
	if engine != "podman" || attachments <= 1 || major >= 5 {
		return nil
	}
	return fmt.Errorf("service %q: %d network attachments need Podman 5 or newer for name resolution across networks (server is Podman %s); attach the service to a single network or use Podman 5+", service, attachments, version)
}
