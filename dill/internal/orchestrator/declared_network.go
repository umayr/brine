package orchestrator

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	dockertypes "github.com/docker/docker/api/types/network"
	"github.com/umayr/brine/dill/internal/config"
	nettypes "go.podman.io/common/libnetwork/types"
)

// NetworkAttachment is one live attachment of a container to an engine network.
// Aliases are the raw engine aliases, sorted; they include engine-generated
// entries such as the short container ID.
type NetworkAttachment struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases"`
	// The addresses the engine reports: the configured ones on Docker, those in
	// use on Podman, and empty where it does not say.
	IPv4Address string `json:"ipv4Address,omitempty"`
	IPv6Address string `json:"ipv6Address,omitempty"`
	MACAddress  string `json:"macAddress,omitempty"`
}

type networkEvidence struct {
	id, name, driver string
	internal         bool
	labels           map[string]string
	parent, mode     string
	subnets          []config.Subnet
}

type networkAPI interface {
	HostIdentity(context.Context) (hostname, kernel string, err error)
	inspectDeclaredNetwork(context.Context, string) (*networkEvidence, error)
	createDeclaredNetwork(context.Context, string, map[string]string, bool, *config.NetworkSettings) error
	// networkSubnets lists "name subnet" of every network, by whether it is IPv6.
	networkSubnets(context.Context) (map[bool][]string, error)
}

// MissingNetworkError is an external network that is not on the engine.
type MissingNetworkError struct{ Name, Declared string }

func (e *MissingNetworkError) Error() string {
	return fmt.Sprintf("external network %q (declared as %q) does not exist; create it on the target engine before running dill, Dill never creates external networks", e.Name, e.Declared)
}

// declaredNetworkLabels are the ownership labels of a managed declared network.
func declaredNetworkLabels(stack, declared string) map[string]string {
	return map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.network": declared}
}

// declaredNetwork verifies (and, when create is set, creates) one attached
// network. External networks are only ever inspected. A managed network that
// exists is reused only when it carries this stack's ownership labels.
func declaredNetwork(ctx context.Context, e networkAPI, stack string, r config.ResolvedNetwork, create bool) (string, error) {
	if stack == "" || r.EngineName == "" || r.Declared == "" {
		return "", fmt.Errorf("invalid declared network scope")
	}
	n, err := e.inspectDeclaredNetwork(ctx, r.EngineName)
	if err != nil {
		return "", fmt.Errorf("cannot inspect network %q: %w", r.EngineName, err)
	}
	if r.Settings != nil && r.Settings.Parent != "" && parentMissing(ctx, e, r.Settings.Parent) {
		return "", fmt.Errorf("network %q: the host has no interface %q to be its parent", r.EngineName, r.Settings.Parent)
	}
	if n == nil {
		if r.External {
			return "", &MissingNetworkError{Name: r.EngineName, Declared: r.Declared}
		}
		if r.Settings != nil {
			if err := freeSubnets(ctx, e, r.EngineName, r.Settings); err != nil {
				return "", err
			}
		}
		if !create {
			if r.Internal {
				return "create managed internal", nil
			}
			return "create managed", nil
		}
		labels := declaredNetworkLabels(stack, r.Declared)
		if a := addressing(r.Settings); a != "" {
			labels[addressingLabel] = a
		}
		if err := e.createDeclaredNetwork(ctx, r.EngineName, labels, r.Internal, r.Settings); err != nil {
			return "", fmt.Errorf("cannot create managed network %q: %w", r.EngineName, err)
		}
		if n, err = e.inspectDeclaredNetwork(ctx, r.EngineName); err != nil || n == nil {
			return "", fmt.Errorf("cannot verify created network %q", r.EngineName)
		}
	}
	if n.name != r.EngineName {
		return "", fmt.Errorf("network identity mismatch for %q", r.EngineName)
	}
	if r.External {
		return "reuse external", nil
	}
	if r.Implicit {
		return "reuse implicit", nil
	}
	for k, want := range declaredNetworkLabels(stack, r.Declared) {
		if got, ok := n.labels[k]; !ok || got != want {
			return "", fmt.Errorf("network %q exists but is not owned by stack %q declaration %q (label %s mismatch); retained, remove or rename it manually after verifying ownership", r.EngineName, stack, r.Declared, k)
		}
	}
	if d := networkDifferences(n, r.Settings); len(d) > 0 {
		return "", fmt.Errorf("managed network %q differs from declaration %q: %s; Dill never recreates or removes networks, so remove the network manually after verifying nothing else uses it, or change the declaration", r.EngineName, r.Declared, strings.Join(d, "; "))
	}
	if n.internal != r.Internal {
		return "", fmt.Errorf("managed network %q exists with internal=%t but declaration %q wants internal=%t; Dill never recreates or removes networks, so remove the network manually after verifying nothing else uses it, or change the declaration", r.EngineName, n.internal, r.Declared, r.Internal)
	}
	return "reuse managed", nil
}

// reservedNetworks are names the engines keep for their own networks and modes.
// Podman lists no network of the name for most of them.
var reservedNetworks = []string{"bridge", "default", "host", "none"}

// CheckStackNetwork is called before a container joins the network that has the
// stack's name. It refuses one that is not the stack's, unless the stack has
// containers already: those are on it, and go on as they are.
func CheckStackNetwork(ctx context.Context, engine interface {
	InspectNetwork(context.Context, string) (*NetworkInfo, error)
	ListStack(context.Context, string) ([]string, error)
}, stack string) error {
	refusal := fmt.Errorf("a stack cannot be named %q: the engine keeps that name for a network of its own; choose another name", stack)
	if !slices.Contains(reservedNetworks, stack) {
		n, err := engine.InspectNetwork(ctx, stack)
		if err != nil {
			return fmt.Errorf("cannot inspect network %q: %w", stack, err)
		}
		if n == nil || n.Labels["dill.managed"] == "true" && n.Labels["dill.stack"] == stack {
			return nil
		}
		refusal = fmt.Errorf("network %q exists but is not owned by stack %q, whose containers would join it; choose another name for the stack, or remove the network after verifying nothing else uses it", stack, stack)
	}
	containers, err := engine.ListStack(ctx, stack)
	if err != nil {
		return fmt.Errorf("list stack: %w", err)
	}
	if len(containers) > 0 {
		return nil
	}
	return refusal
}

func (d *DockerEngine) inspectDeclaredNetwork(ctx context.Context, name string) (*networkEvidence, error) {
	n, err := d.cli.NetworkInspect(ctx, name, dockertypes.InspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return dockerEvidence(n), nil
}

func (d *DockerEngine) createDeclaredNetwork(ctx context.Context, name string, labels map[string]string, internal bool, s *config.NetworkSettings) error {
	create := func(picked *config.Subnet) error {
		options := dockerNetworkOptions(labels, internal, s)
		if picked != nil {
			if options.IPAM == nil {
				options.IPAM = &dockertypes.IPAM{}
			}
			options.IPAM.Config = append(options.IPAM.Config, dockertypes.IPAMConfig{Subnet: picked.Subnet, Gateway: picked.Gateway})
		}
		_, err := d.cli.NetworkCreate(ctx, name, options)
		return err
	}
	if !ownRange(s) {
		return create(nil)
	}
	return createRanged(ctx, d, name, d.networkRange, create)
}

func (p *PodmanEngine) inspectDeclaredNetwork(ctx context.Context, name string) (*networkEvidence, error) {
	n, err := podmannetwork.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return podmanEvidence(n.Network), nil
}

func (p *PodmanEngine) createDeclaredNetwork(ctx context.Context, name string, labels map[string]string, internal bool, s *config.NetworkSettings) error {
	create := func(picked *config.Subnet) error {
		spec, err := podmanNetworkSpec(name, labels, internal, s)
		if err != nil {
			return err
		}
		if picked != nil {
			subnet, err := nettypes.ParseCIDR(picked.Subnet)
			if err != nil {
				return fmt.Errorf("invalid subnet %q", picked.Subnet)
			}
			spec.Subnets = append(spec.Subnets, nettypes.Subnet{Subnet: subnet, Gateway: net.ParseIP(picked.Gateway)})
		}
		_, err = podmannetwork.Create(p.operationContext(ctx), spec)
		return err
	}
	if !ownRange(s) {
		return create(nil)
	}
	return createRanged(ctx, p, name, p.networkRange, create)
}

// PlanNetwork reports what applying r would do without mutating the engine.
// A missing external network or a foreign managed network is an error.
func (d *DockerEngine) PlanNetwork(ctx context.Context, stack string, r config.ResolvedNetwork) (string, error) {
	return declaredNetwork(ctx, d, stack, r, false)
}

func (p *PodmanEngine) PlanNetwork(ctx context.Context, stack string, r config.ResolvedNetwork) (string, error) {
	return declaredNetwork(ctx, p, stack, r, false)
}

// ensureDeclaredNetworks verifies/creates every attached network of one service.
// Callers serialise creation so concurrent services cannot race on one network.
func ensureDeclaredNetworks(ctx context.Context, e networkAPI, stack string, nets []config.ResolvedNetwork) error {
	for _, r := range nets {
		if r.Implicit {
			continue // created by EnsureNetwork before any service starts
		}
		if _, err := declaredNetwork(ctx, e, stack, r, true); err != nil {
			return err
		}
	}
	return nil
}

// sortedAttachments builds a stable attachment list from engine inspect data.
func sortedAttachments(networks map[string]NetworkAttachment) []NetworkAttachment {
	out := make([]NetworkAttachment, 0, len(networks))
	for name, n := range networks {
		n.Network, n.Aliases = name, append([]string{}, n.Aliases...)
		sort.Strings(n.Aliases)
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Network < out[j].Network })
	return out
}

// CheckNetworkAttachments is the preflight capability gate for a service's attachments.
func (p *PodmanEngine) CheckNetworkAttachments(service string, attachments int) error {
	v := bindings.ServiceVersion(p.conn)
	if v == nil {
		if attachments > 1 {
			return multiNetworkLimit(service, fmt.Sprintf("service %q: cannot determine the Podman server version; multiple network attachments need Podman 5 or newer", service))
		}
		return nil
	}
	return ValidateMultiNetwork("podman", v.String(), v.Major, service, attachments)
}

// CheckNetworkAttachments is a no-op: Docker resolves names across attached networks.
func (d *DockerEngine) CheckNetworkAttachments(string, int) error { return nil }
