package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

const (
	catalogVersion = "dill.catalog/1"
	// catalogLabelPrefix is the whole label allow-list: only keys that the
	// operator starts with it are exported. See docs/catalog.md.
	catalogLabelPrefix = "catalog."
)

// The catalog types are the redaction boundary: they have no field for
// environment values, secrets, commands, health check arguments or mounts, so
// none can be printed. Add a field only for a value that is safe to publish.
type catalogDocument struct {
	Version  string           `json:"version"`
	Stack    string           `json:"stack"`
	Services []catalogService `json:"services"`
}

type catalogService struct {
	Name        string              `json:"name"`
	Image       string              `json:"image"`
	Hostname    string              `json:"hostname,omitempty"`
	Networks    []catalogNetwork    `json:"networks,omitempty"`
	Ports       []catalogPort       `json:"ports,omitempty"`
	HealthCheck *catalogHealthCheck `json:"healthcheck,omitempty"`
	Labels      map[string]string   `json:"labels,omitempty"`
}

type catalogNetwork struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases,omitempty"`
}

type catalogPort struct {
	HostIP    string `json:"hostIp,omitempty"`
	Published int    `json:"published"`
	Target    int    `json:"target"`
	Protocol  string `json:"protocol"`
}

type catalogHealthCheck struct {
	Test            string   `json:"test"` // "exec", "shell" or "none"
	IntervalSeconds *float64 `json:"intervalSeconds,omitempty"`
	TimeoutSeconds  *float64 `json:"timeoutSeconds,omitempty"`
	Retries         *int     `json:"retries,omitempty"`
}

// runCatalog prints what the evaluated configuration exposes. It never opens an
// engine. Unlike other commands it accepts a stack that declares secrets,
// because the document cannot carry them.
func runCatalog(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	format := fs.String("format", "json", "output format: json")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if err := validateFormat(*format, "json"); err != nil {
		return err
	}
	if err := ensureNoArgs(fs.Args(), "catalog"); err != nil {
		return err
	}
	if err := validateEngineOverride(opts.Engine); err != nil {
		return err
	}
	if opts.EnvFile != "" {
		if err := loadEnvFile(opts.EnvFile); err != nil {
			return fmt.Errorf("loading env file: %w", err)
		}
	}
	// Not loadConfig: image references are reported as written, not as pinned
	// by dill.lock.
	cfg, err := config.LoadAsWritten(ctx, opts.ConfigFile)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := validateTrustedStack(opts, cfg); err != nil {
		return err
	}
	stack := resolveStackNameWithOptions(cfg, opts)
	if err := config.ValidateContainerNames(cfg.Services, stack); err != nil {
		return &config.InvalidError{Err: err}
	}
	doc, err := buildCatalog(cfg, stack)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

func buildCatalog(cfg *config.DillConfig, stack string) (*catalogDocument, error) {
	doc := &catalogDocument{Version: catalogVersion, Stack: stack, Services: []catalogService{}}
	for name, svc := range cfg.Services {
		entry := catalogService{Name: name, Image: svc.Image, Hostname: svc.Hostname}

		for _, a := range svc.Networks {
			aliases := slices.Sorted(slices.Values(a.Aliases))
			entry.Networks = append(entry.Networks, catalogNetwork{Network: a.Network, Aliases: aliases})
		}
		slices.SortFunc(entry.Networks, func(a, b catalogNetwork) int { return strings.Compare(a.Network, b.Network) })

		ports, err := config.NormalizePorts(svc.Ports)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		for _, p := range ports {
			if p.Published == "" {
				continue // container-only
			}
			// NormalizePorts has already checked that both are numbers.
			published, _ := strconv.Atoi(p.Published)
			target, _ := strconv.Atoi(p.Target)
			entry.Ports = append(entry.Ports, catalogPort{HostIP: p.HostIP, Published: published, Target: target, Protocol: p.Protocol})
		}
		slices.SortFunc(entry.Ports, func(a, b catalogPort) int {
			return cmp.Or(cmp.Compare(a.Target, b.Target), strings.Compare(a.Protocol, b.Protocol),
				cmp.Compare(a.Published, b.Published), strings.Compare(a.HostIP, b.HostIP))
		})

		if entry.HealthCheck, err = catalogHealth(svc.HealthCheck); err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}

		for key, value := range svc.Labels {
			if strings.HasPrefix(key, catalogLabelPrefix) {
				if entry.Labels == nil {
					entry.Labels = map[string]string{}
				}
				entry.Labels[key] = value
			}
		}
		doc.Services = append(doc.Services, entry)
	}
	slices.SortFunc(doc.Services, func(a, b catalogService) int { return strings.Compare(a.Name, b.Name) })
	return doc, nil
}

// catalogHealth keeps the test's kind and drops its arguments and script, which
// can carry credentials.
func catalogHealth(hc *config.HealthCheck) (*catalogHealthCheck, error) {
	if hc == nil {
		return nil, nil
	}
	test, err := config.NormalizeHealthCheckTest(hc.Test)
	if err != nil {
		return nil, err
	}
	out := &catalogHealthCheck{Retries: hc.Retries}
	switch {
	case len(test) == 0:
		return nil, nil
	case test[0] == "CMD":
		out.Test = "exec"
	case test[0] == "CMD-SHELL":
		out.Test = "shell"
	default:
		out.Test = "none"
	}
	seconds := func(raw *json.RawMessage) (*float64, error) {
		if raw == nil {
			return nil, nil
		}
		d, err := config.ParsePklDuration(raw)
		if err != nil {
			return nil, err
		}
		s := d.Seconds()
		return &s, nil
	}
	if out.IntervalSeconds, err = seconds(hc.Interval); err != nil {
		return nil, err
	}
	if out.TimeoutSeconds, err = seconds(hc.Timeout); err != nil {
		return nil, err
	}
	return out, nil
}
