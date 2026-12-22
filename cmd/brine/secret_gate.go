package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/store"
)

func stackPathResolver(st store.StackStore) func(string) (string, error) {
	return func(path string) (string, error) {
		stacks, err := st.List()
		if err != nil {
			return "", dill.ErrSecretUnavailable
		}
		name := ""
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return "", dill.ErrSecretUnavailable
		}
		for _, stack := range stacks {
			match := stack.PklPath == path
			if !match && filepath.Dir(stack.PklPath) == filepath.Dir(path) {
				_, err := st.ReadFile(stack.Name, filepath.Base(path))
				match = err == nil
			}
			if match {
				if name != "" {
					return "", dill.ErrSecretUnavailable
				}
				name = stack.Name
			}
		}
		if name == "" {
			return "", dill.ErrSecretUnavailable
		}
		return name, nil
	}
}

// stackSourceCheck verifies content readiness independently of metadata lookup.
func stackSourceCheck(st store.StackStore) func(string) error {
	resolve := stackPathResolver(st)
	return func(path string) error {
		name, err := resolve(path)
		if err != nil {
			return dill.ErrSecretUnavailable
		}
		if _, err = st.ReadFile(name, filepath.Base(path)); err != nil {
			return dill.ErrSecretUnavailable
		}
		return nil
	}
}

// legacySecretRecordGate protects diagnostics for previously secret-enabled
// deployments without requiring an engine for ordinary offline validation.
func legacySecretRecordGate(st store.StackStore, state *secretbindings.Store) func(context.Context, string) error {
	return func(_ context.Context, path string) error {
		name, err := stackPathResolver(st)(path)
		if err != nil {
			return dill.ErrSecretUnavailable
		}
		enabled, err := state.SecretEnabled(secretbindings.DeploymentID(name))
		if err != nil || enabled {
			return dill.ErrSecretUnavailable
		}
		return nil
	}
}

// legacyRefusal is the legacy secret gate's refusal with the cause that
// applies, in fixed words: a container's name at most, never a value. To the
// runner it is dill.ErrSecretUnavailable.
type legacyRefusal struct {
	cause string
	// acknowledgeable marks the two causes a person's reviewed removal that
	// acknowledges Dill's secret broker labels may override: the labels
	// themselves and the monotonic strict-secret record. A removal reads no
	// secret file. Every other cause is about state Brine cannot read or
	// match, and stays a refusal.
	acknowledgeable bool
}

func (e legacyRefusal) Error() string       { return dill.ErrSecretUnavailable.Error() + ": " + e.cause }
func (e legacyRefusal) Unwrap() error       { return dill.ErrSecretUnavailable }
func (e legacyRefusal) LegacyCause() string { return e.cause }

// AcknowledgesBrokerRemoval says a reviewed removal may go ahead past this
// refusal. Only legacyRefusal implements it, and the gate sets it only when
// every other check passed: hostdeploy lets an acknowledged removal past any
// gate error that says so, so no other type may.
func (e legacyRefusal) AcknowledgesBrokerRemoval() bool { return e.acknowledgeable }

// The gate's causes.
const (
	causeUnmatched    = "Brine cannot tell which one stack its recipe belongs to"
	causeRecord       = "Brine's retired strict-secret state still records it as secret-enabled, even if it has no containers"
	causeRecordRead   = "Brine's retired strict-secret state cannot be read for it"
	causeContainers   = "its containers cannot be listed or inspected"
	causeLabelFmt     = "its container %s carries dill.secret-enabled"
	causeUnmanagedFmt = "its container %s is not labelled as one of its Dill services, so its secret history is unknown"
)

// legacySecretGate prevents a disabled or incompatible secret workflow from
// falling through to an unchecked legacy mutation. Stop/down are not gated.
func legacySecretGate(st store.StackStore, eng engine.Engine, state *secretbindings.Store) func(context.Context, string) error {
	return func(ctx context.Context, path string) error {
		name, err := stackPathResolver(st)(path)
		if err != nil {
			return legacyRefusal{cause: causeUnmatched}
		}
		// The causes a reviewed removal may override are only the answer when
		// nothing else is wrong, so they are remembered while every container is
		// still listed and inspected: a cause that cannot be overridden wins.
		var overridable error
		if state != nil {
			enabled, err := state.SecretEnabled(secretbindings.DeploymentID(name))
			if err != nil {
				return legacyRefusal{cause: causeRecordRead}
			}
			if enabled {
				overridable = legacyRefusal{cause: causeRecord, acknowledgeable: true}
			}
		}
		containers, err := eng.ListContainers(ctx)
		if err != nil {
			return legacyRefusal{cause: causeContainers}
		}
		for _, entry := range containers {
			if entry.Stack != name && entry.Labels["dill.stack"] != name {
				continue
			}
			if entry.ID == "" {
				return legacyRefusal{cause: causeContainers}
			}
			c, err := eng.InspectContainer(ctx, entry.ID)
			if err != nil || c == nil || c.ID != entry.ID {
				return legacyRefusal{cause: causeContainers}
			}
			if _, ok := c.Labels["dill.secret-enabled"]; ok {
				if overridable == nil {
					overridable = legacyRefusal{cause: fmt.Sprintf(causeLabelFmt, containerName(entry)), acknowledgeable: true}
				}
				continue
			}
			if c.Labels["dill.managed"] != "true" || c.Labels["dill.stack"] != name || c.Labels["dill.service"] == "" {
				return legacyRefusal{cause: fmt.Sprintf(causeUnmanagedFmt, containerName(entry))}
			}
		}
		return overridable
	}
}

func containerName(c engine.ContainerInfo) string {
	if name := strings.TrimPrefix(c.Name, "/"); name != "" {
		return name
	}
	return c.ID
}
