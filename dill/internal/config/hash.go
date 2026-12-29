package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// ServiceConfigHash returns a stable fingerprint for the desired service spec
// after shorthand ports/volumes have been normalized and stack-scoped volume
// names have been resolved.
func ServiceConfigHash(stackName, name string, svc *Service) (string, error) {
	if svc == nil || len(svc.Secrets) > 0 {
		return "", ErrSecretUnavailable
	}
	b, err := serviceHashPayload(stackName, name, svc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// HashedMount is a mount as a digest covers it.
type HashedMount struct {
	Type     string
	Source   string
	Target   string
	ReadOnly bool
	Tmpfs    *TmpfsOptions `json:",omitempty"`
	// Omitted when unset or the engine default so existing hashes stay stable.
	Propagation string `json:",omitempty"`
	Relabel     string `json:",omitempty"`
}

// HashedMounts is what a digest covers of mounts already resolved for a stack.
func HashedMounts(resolved []VolumeMount) []HashedMount {
	out := make([]HashedMount, len(resolved))
	for i, v := range resolved {
		out[i] = HashedMount{Type: v.Type, Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly, Relabel: v.Relabel}
		if p := v.EffectivePropagation(); p != "" && p != DefaultBindPropagation {
			out[i].Propagation = p
		}
		// Default tmpfs options are omitted so existing services keep their hash.
		if v.Tmpfs != nil && !v.Tmpfs.IsDefault() {
			out[i].Tmpfs = v.Tmpfs
		}
	}
	return out
}

// HashedNetwork is a network attachment as a digest covers it.
type HashedNetwork struct {
	Network  string
	External bool
	Internal bool `json:",omitempty"`
	Aliases  []string
	// Omitted when unset so existing services keep their hash.
	Settings    *NetworkSettings `json:",omitempty"`
	IPv4Address string           `json:",omitempty"`
	IPv6Address string           `json:",omitempty"`
	MACAddress  string           `json:",omitempty"`
}

// HashedNetworks is what a digest covers of the attachments of a service, or of
// a job, which has no name on a network.
func HashedNetworks(resolved []ResolvedNetwork, service string) []HashedNetwork {
	var out []HashedNetwork
	for _, n := range resolved {
		out = append(out, HashedNetwork{Network: n.EngineName, External: n.External, Internal: n.Internal, Aliases: n.ExplicitAliases(service),
			Settings: n.Settings, IPv4Address: n.IPv4Address, IPv6Address: n.IPv6Address, MACAddress: n.MACAddress})
	}
	return out
}

// HashedDevices are devices as a digest covers them: their order does not
// change the container.
func HashedDevices(devices []Device) []Device {
	var out []Device
	for _, d := range devices {
		out = append(out, d.Normalized())
	}
	slices.SortFunc(out, func(a, b Device) int { return strings.Compare(a.ContainerPath, b.ContainerPath) })
	return out
}

// HashedLogging is logging as a digest covers it.
func HashedLogging(logging *Logging) *Logging {
	if logging == nil {
		return nil
	}
	l := logging.Normalized()
	return &l
}

func serviceHashPayload(stackName, name string, svc *Service) ([]byte, error) {
	ports, err := NormalizePorts(svc.Ports)
	if err != nil {
		return nil, fmt.Errorf("normalizing ports: %w", err)
	}
	volumes, err := svc.NormalizedVolumes()
	if err != nil {
		return nil, fmt.Errorf("normalizing volumes: %w", err)
	}
	resolved := ResolveVolumes(volumes, stackName)
	resources, err := NormalizeResources(svc)
	if err != nil {
		return nil, fmt.Errorf("normalizing resources: %w", err)
	}
	var resourcePtr *ResourceLimits
	if !resources.IsZero() {
		resourcePtr = &resources
	}
	hashVolumes := HashedMounts(resolved)
	resolvedNets, err := svc.ResolveNetworks(stackName, name)
	if err != nil {
		return nil, fmt.Errorf("resolving networks: %w", err)
	}
	hashNetworks := HashedNetworks(resolvedNets, name)
	// Capability and device order does not change the container, so hash them sorted.
	var hashCapAdd []string
	if svc.CapAdd != nil {
		hashCapAdd = slices.Clone(svc.CapAdd)
		slices.Sort(hashCapAdd)
	}
	hashDevices := HashedDevices(svc.Devices)
	hashLogging := HashedLogging(svc.Logging)
	payload := struct {
		Name          string
		Image         string
		ContainerName string
		Restart       string
		// Omitted when unlimited so existing services keep their hash.
		RestartRetries int `json:",omitempty"`
		Environment    map[string]string
		Volumes        []HashedMount
		Ports          []PortBinding
		Labels         map[string]string
		Entrypoint     []string `json:",omitempty"`
		Command        []string
		NetworkOwner   string `json:",omitempty"`
		NetworkMode    string
		Networks       []HashedNetwork `json:",omitempty"`
		HealthCheck    *HealthCheck
		User           string
		Init           *bool
		Conditions     map[string]DependencyCondition `json:",omitempty"`
		Policies       map[string]DependencyPolicy    `json:",omitempty"`
		Privileged     bool                           `json:",omitempty"`
		CapAdd         []string
		Devices        []Device
		Cpuset         string
		Resources      *ResourceLimits `json:"resources,omitempty"`

		// Process fields are omitted when unset so existing services keep their hash.
		ReadOnlyRootFilesystem bool        `json:",omitempty"`
		GroupAdd               []string    `json:",omitempty"`
		Platform               string      `json:",omitempty"`
		WorkingDir             string      `json:",omitempty"`
		ExtraHosts             []ExtraHost `json:",omitempty"`
		Logging                *Logging    `json:",omitempty"`

		CapDrop         []string `json:",omitempty"`
		NoNewPrivileges bool     `json:",omitempty"`
		PidMode         string   `json:",omitempty"`

		Hostname string `json:",omitempty"`

		// Runtime fields are omitted when unset so existing services keep their hash.
		StopSignal      string            `json:",omitempty"`
		StopGracePeriod *GracePeriod      `json:",omitempty"`
		Ulimits         map[string]Ulimit `json:",omitempty"`
		Sysctls         map[string]string `json:",omitempty"`
		TTY             bool              `json:",omitempty"`
		StdinOpen       bool              `json:",omitempty"`
		ShmSize         *int64            `json:",omitempty"`
		DNS             []string          `json:",omitempty"`
		DNSSearch       []string          `json:",omitempty"`
		DNSOptions      []string          `json:",omitempty"`

		GPUs *GPUs `json:",omitempty"`
	}{
		Name:           name,
		Image:          svc.Image,
		ContainerName:  svc.ContainerName,
		Restart:        svc.Restart,
		RestartRetries: svc.RetryLimit(),
		Environment:    svc.Environment,
		Volumes:        hashVolumes,
		Ports:          ports,
		Labels:         svc.Labels,
		Entrypoint:     svc.Entrypoint,
		Command:        svc.Command,
		NetworkOwner:   svc.NetworkOwner,
		NetworkMode:    svc.NetworkMode,
		Networks:       hashNetworks,
		HealthCheck:    svc.HealthCheck,
		User:           svc.User,
		Init:           svc.Init,
		Conditions:     svc.Conditions,
		Policies:       svc.Policies,
		Privileged:     svc.Privileged,
		CapAdd:         hashCapAdd,
		Devices:        hashDevices,
		Cpuset:         string(svc.Cpuset),
		Resources:      resourcePtr,

		ReadOnlyRootFilesystem: svc.ReadOnlyRootFilesystem,
		GroupAdd:               svc.NormalizedGroups(),
		Platform:               svc.Platform,
		WorkingDir:             svc.WorkingDir,
		ExtraHosts:             svc.NormalizedExtraHosts(),
		Logging:                hashLogging,

		CapDrop:         svc.NormalizedCapDrop(),
		NoNewPrivileges: svc.NoNewPrivileges,
		PidMode:         svc.PidMode,

		Hostname: svc.NormalizedHostname(),

		StopSignal:      svc.StopSignal,
		StopGracePeriod: svc.StopGracePeriod,
		Ulimits:         svc.Ulimits,
		Sysctls:         svc.Sysctls,
		TTY:             svc.TTY,
		StdinOpen:       svc.StdinOpen,
		ShmSize:         svc.ShmSize,
		DNS:             svc.NormalizedDNS(),
		DNSSearch:       svc.DNSSearch,
		DNSOptions:      svc.DNSOptions,

		GPUs: svc.GPUs,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshaling service hash payload: %w", err)
	}
	return b, nil
}

// SecretServiceConfigHash extends the legacy payload with references only.
// The caller must pass all authorized grants for this service, not policy paths.
func SecretServiceConfigHash(stack, name string, svc *Service, target string, resolved []ResolvedSecret) (string, error) {
	if len(svc.Secrets) == 0 {
		return ServiceConfigHash(stack, name, svc)
	}
	if !secretIdentifier.MatchString(target) || len(resolved) != len(svc.Secrets) {
		return "", ErrSecretUnavailable
	}
	type reference struct {
		Name, Source, Revision, Target string
		UID, GID, Mode                 int64
		// Omitted when unset so existing services keep their hash.
		Variable string `json:",omitempty"`
	}
	refs := make([]reference, 0, len(resolved))
	grants := map[string]SecretGrant{}
	for _, g := range svc.Secrets {
		if _, ok := grants[g.Name]; ok {
			return "", ErrSecretUnavailable
		}
		grants[g.Name] = g
	}
	for _, r := range resolved {
		g, ok := grants[r.Name]
		if !ok || g.Target != r.Target || g.UID != r.UID || g.GID != r.GID || g.Mode != r.Mode || g.Variable != r.Variable || !secretIdentifier.MatchString(r.Source) || !secretIdentifier.MatchString(r.Revision) {
			return "", ErrSecretUnavailable
		}
		delete(grants, r.Name)
		refs = append(refs, reference{r.Name, r.Source, r.Revision, r.Target, r.UID, r.GID, r.Mode, r.Variable})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	payload, err := serviceHashPayload(stack, name, svc)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(struct {
		Domain  string
		Service json.RawMessage
		Target  string
		Grants  []reference
	}{"dill-secret-hash/1", payload, target, refs})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
