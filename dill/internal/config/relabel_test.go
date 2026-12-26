package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRelabelIsRefusedForTheSystem(t *testing.T) {
	t.Parallel()
	bind := func(source, relabel string) string {
		return `{"type":"bind","source":"` + source + `","target":"/data","relabel":"` + relabel + `"}`
	}
	for _, source := range []string{"/srv/app", "/home/me/app", "/opt/app", "/var/lib/app", "/mnt/nas", "/etcetera", "./data"} {
		vms, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(bind(source, "private"))}, "/srv/stack")
		if err != nil || vms[0].Relabel != "private" || vms[0].RelabelOption() != "Z" {
			t.Errorf("%s: %+v %v", source, vms, err)
		}
	}
	for _, source := range []string{"/", "/etc", "/etc/localtime", "/usr", "/usr/share", "/home", "/home/me", "/var/home/me", "/var", "/var/lib",
		"/run/docker.sock", "/var/run/docker.sock", "/var/lib/docker/volumes", "/proc", "/root", "../..", "../../etc"} {
		if _, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(bind(source, "shared"))}, "/srv/stack"); err == nil || !strings.Contains(err.Error(), "belongs to the system") {
			t.Errorf("%s: %v", source, err)
		}
	}
	for _, raw := range []string{bind("/srv/app", "z"), bind("/srv/a:b", "shared"),
		`{"type":"volume","volume":"v","target":"/b","relabel":"shared"}`, `{"type":"tmpfs","target":"/b","relabel":"shared"}`} {
		if _, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(raw)}, "/b"); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
}

// A new label needs a new container. TestPropagationAndHostnameHashStability
// proves that a mount without one keeps its hash.
func TestRelabelIsInTheHash(t *testing.T) {
	t.Parallel()
	hashes := map[string]bool{}
	for _, relabel := range []string{"", `,"relabel":"shared"`, `,"relabel":"private"`} {
		hashes[hashOf(t, bindService(`{"type":"bind","source":"/srv/data","target":"/data"`+relabel+`}`))] = true
	}
	if len(hashes) != 3 {
		t.Error(hashes)
	}
}
