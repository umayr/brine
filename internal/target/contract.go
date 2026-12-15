// Package target describes Brine's configured local execution boundary.
// Configuration is not an attestation, capability negotiation or readiness check.
package target

import (
	"path/filepath"
	"strings"
)

// Identity reports selection, never host identity inferred from engine type.
type Identity struct {
	Engine string
	Socket string
	Status string
}

// Location describes the selected transport, not negotiated daemon identity.
func (i Identity) Location() string {
	if p, ok := strings.CutPrefix(i.Socket, "unix://"); ok && filepath.IsAbs(p) && filepath.Clean(p) == p {
		return "Local"
	}
	for _, scheme := range []string{"tcp://", "ssh://", "http://", "https://"} {
		if strings.HasPrefix(i.Socket, scheme) {
			return "Network endpoint"
		}
	}
	return "Unconfirmed"
}
func Configured(engine, socket string) Identity {
	socket = strings.TrimPrefix(socket, "unix://")
	if filepath.IsAbs(socket) {
		socket = "unix://" + socket
	}
	if socket == "" {
		socket = "not configured"
	}
	return Identity{engine, socket, "Configured only; target negotiation and readiness not established"}
}
