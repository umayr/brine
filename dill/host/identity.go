package host

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// EngineIdentity is the [Info.EngineID] of an engine, from what the engine
// reports. daemonID is read for Docker only, graphRoot and rootlessUID for
// Podman only.
//
// daemonID is ID from Docker's /info. graphRoot is store.graphRoot from
// Podman's /libpod/info, used exactly as reported. rootlessUID is the user ID a
// rootless Podman runs as, and 0 for a rootful one; /libpod/info gives it as
// the host_id of the host.idMappings.uidmap entry whose container_id is 0.
//
// For Docker the result is "docker:" and daemonID. For Podman, which reports no
// stable ID, it is "podman:" and the hex SHA-256 of
//
//	"dill.podman-engine/1" NUL graphRoot NUL rootlessUID-in-decimal
//
// A missing daemonID or graphRoot is [ReasonEngineUnavailable] and an unknown
// kind [ReasonInvalidRequest]. testdata/engine_identity.json has examples.
func EngineIdentity(kind EngineKind, daemonID, graphRoot string, rootlessUID uint32) (string, error) {
	switch kind {
	case Docker:
		if daemonID == "" {
			return "", &Error{Reason: ReasonEngineUnavailable, Detail: "Docker reported no daemon ID"}
		}
		return "docker:" + daemonID, nil
	case Podman:
		if graphRoot == "" {
			return "", &Error{Reason: ReasonEngineUnavailable, Detail: "Podman reported no graph root"}
		}
		sum := sha256.Sum256([]byte("dill.podman-engine/1\x00" + graphRoot + "\x00" + strconv.FormatUint(uint64(rootlessUID), 10)))
		return "podman:" + hex.EncodeToString(sum[:]), nil
	}
	return "", &Error{Reason: ReasonInvalidRequest, Detail: "unknown engine kind"}
}
