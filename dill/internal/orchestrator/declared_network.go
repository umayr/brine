package orchestrator

import (
	"context"
	"fmt"
	"sort"

	"github.com/containers/podman/v5/pkg/bindings"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	dockertypes "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/umayr/brine/dill/internal/config"
	nettypes "go.podman.io/common/libnetwork/types"
)

// NetworkAttachment is one live attachment of a container to an engine network.
// Aliases are the raw engine aliases, sorted; they include engine-generated
// entries such as the short container ID.
type NetworkAttachment struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases"`
}

type networkEvidence struct {
	id, name, driver string
	internal         bool
	labels           map[string]string
}

type networkAPI interface {
	inspectDeclaredNetwork(context.Context, string) (*networkEvidence, error)
	createDeclaredNetwork(context.Context, string, map[string]string, bool) error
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
	if n == nil {
		if r.External {
			return "", fmt.Errorf("external network %q (declared as %q) does not exist; create it on the target engine before running dill, Dill never creates external networks", r.EngineName, r.Declared)
		}
		if !create {
			if r.Internal {
				return "create managed internal", nil
			}
			return "create managed", nil
		}
		if err := e.createDeclaredNetwork(ctx, r.EngineName, declaredNetworkLabels(stack, r.Declared), r.Internal); err != nil {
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
	if n.driver != "" && n.driver != "bridge" {
		return "", fmt.Errorf("managed network %q uses driver %q; only bridge is supported", r.EngineName, n.driver)
	}
	if n.internal != r.Internal {
		return "", fmt.Errorf("managed network %q exists with internal=%t but declaration %q wants internal=%t; Dill never recreates or removes networks, so remove the network manually after verifying nothing else uses it, or change the declaration", r.EngineName, n.internal, r.Declared, r.Internal)
	}
	return "reuse managed", nil
}

func (d *DockerEngine) inspectDeclaredNetwork(ctx context.Context, name string) (*networkEvidence, error) {
	n, err := d.cli.NetworkInspect(ctx, name, dockertypes.InspectOptions{})
	if client.IsErrNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &networkEvidence{n.ID, n.Name, n.Driver, n.Internal, n.Labels}, nil
}

func (d *DockerEngine) createDeclaredNetwork(ctx context.Context, name string, labels map[string]string, internal bool) error {
	_, err := d.cli.NetworkCreate(ctx, name, dockertypes.CreateOptions{Driver: "bridge", Internal: internal, Labels: labels})
	return err
}

func (p *PodmanEngine) inspectDeclaredNetwork(ctx context.Context, name string) (*networkEvidence, error) {
	n, err := podmannetwork.Inspect(p.operationContext(ctx), name, nil)
	if podmanNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &networkEvidence{n.ID, n.Name, n.Driver, n.Internal, n.Labels}, nil
}

func (p *PodmanEngine) createDeclaredNetwork(ctx context.Context, name string, labels map[string]string, internal bool) error {
	_, err := podmannetwork.Create(p.operationContext(ctx), &nettypes.Network{Name: name, Driver: "bridge", DNSEnabled: true, Internal: internal, Labels: labels})
	return err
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

// attachmentsFromAliases builds a stable attachment list from engine inspect data.
func attachmentsFromAliases(networks map[string][]string) []NetworkAttachment {
	out := make([]NetworkAttachment, 0, len(networks))
	for name, aliases := range networks {
		a := append([]string{}, aliases...)
		sort.Strings(a)
		out = append(out, NetworkAttachment{Network: name, Aliases: a})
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
