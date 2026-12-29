package orchestrator

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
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
		return Capabilities{Engine: "podman", Devices: true, NetworkModes: []string{"host", "none"}, LogDrivers: []string{"json-file", "journald", "none"}}, nil
	default:
		return Capabilities{}, fmt.Errorf("unknown engine %q", engine)
	}
}

// The IDs of what an engine can lack.
const (
	LimitDevices         = "capability.devices"
	LimitNetworkMode     = "capability.network_mode"
	LimitLogDriver       = "capability.log_driver"
	LimitLogRotation     = "capability.log_rotation"
	LimitUnpublishedPort = "capability.unpublished_port"
	LimitMultiNetwork    = "capability.multi_network"
	// LimitNetworkAddressing is a driver or fixed address the engine cannot do,
	// found while planning.
	LimitNetworkAddressing = "capability.network_addressing"
)

// CapabilityLimit is one thing a service or job needs and the engine lacks.
type CapabilityLimit struct {
	ID      string
	Service string
	Job     bool // Service names a job
	Message string
}

// CapabilityError is a configuration the engine cannot run. Its text is that of
// the first limit.
type CapabilityError struct{ Limits []CapabilityLimit }

func (e *CapabilityError) Error() string { return e.Limits[0].Message }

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
	var limits []CapabilityLimit
	for _, name := range names {
		svc := services[name]
		if svc == nil {
			return fmt.Errorf("service %q: nil service", name)
		}
		lacks := func(id, format string, args ...any) {
			limits = append(limits, CapabilityLimit{ID: id, Service: name, Message: fmt.Sprintf("service %q: "+format, append([]any{name}, args...)...)})
		}
		for _, d := range svc.Devices {
			if caps.Engine == "podman" && strings.Contains(d.HostPath+d.ContainerPath, ":") {
				lacks(LimitDevices, "podman cannot take a device path with a colon (%s); use another path of the device", d.HostPath)
			}
		}
		if caps.Engine == "podman" && svc.NetworkMode != "" && svc.NetworkMode != "host" && svc.NetworkMode != "none" {
			lacks(LimitNetworkMode, "podman adapter does not support network mode %q (supported: host, none)", svc.NetworkMode)
		}
		if l := svc.Logging; l != nil {
			if !slices.Contains(caps.LogDrivers, l.Driver) {
				lacks(LimitLogDriver, "%s adapter does not support the %q log driver (supported: %s)", caps.Engine, l.Driver, strings.Join(caps.LogDrivers, ", "))
			}
			if !caps.LogRotation && (l.MaxFile != nil || l.Compress != nil) {
				lacks(LimitLogRotation, "%s adapter supports only logging maxSize; maxFile and compress are not supported", caps.Engine)
			}
		}
		if !caps.UnpublishedPorts {
			ports, err := config.NormalizePorts(svc.Ports)
			if err != nil {
				return fmt.Errorf("service %q: %w", name, err)
			}
			for _, p := range ports {
				if strings.TrimSpace(p.Published) == "" {
					lacks(LimitUnpublishedPort, "podman adapter does not support unpublished port %s/%s", p.Target, p.Protocol)
				}
			}
		}
	}
	if len(limits) > 0 {
		return &CapabilityError{Limits: limits}
	}
	return nil
}

// ForJob words a refusal that was made of the job's container as a service's as
// the job's. It returns any other error as it is.
func ForJob(err error, job string) error {
	if err == nil {
		return nil
	}
	service, instead := fmt.Sprintf("service %q", job), fmt.Sprintf("job %q", job)
	var lacking *CapabilityError
	if errors.As(err, &lacking) {
		for i := range lacking.Limits {
			l := &lacking.Limits[i]
			if rest, ok := strings.CutPrefix(l.Message, service); ok && l.Service == job {
				l.Job, l.Message = true, instead+rest
			}
		}
		return err
	}
	if rest, ok := strings.CutPrefix(err.Error(), service); ok {
		return errors.New(instead + rest)
	}
	return err
}

func multiNetworkLimit(service, message string) error {
	return &CapabilityError{Limits: []CapabilityLimit{{ID: LimitMultiNetwork, Service: service, Message: message}}}
}

// ValidateMultiNetwork rejects, before any mutation, a service attached to
// several networks on a Podman server older than 5: there a container's
// resolv.conf lists one aardvark-dns server per network and only the first
// answers, so names on its other networks fail to resolve.
func ValidateMultiNetwork(engine, version string, major uint64, service string, attachments int) error {
	if engine != "podman" || attachments <= 1 || major >= 5 {
		return nil
	}
	return multiNetworkLimit(service, fmt.Sprintf("service %q: %d network attachments need Podman 5 or newer for name resolution across networks (server is Podman %s); attach the service to a single network or use Podman 5+", service, attachments, version))
}
