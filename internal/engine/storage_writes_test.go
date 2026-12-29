package engine

import (
	"encoding/json"
	"testing"

	"github.com/docker/docker/api/types/container"
)

// Docker and Podman list their mounts alike, so one answer stands for both.
func TestWritesStorage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mount string
		want        bool
	}{
		{"named volume", `{"Type":"volume","Name":"data","Source":"/var/lib/docker/volumes/data/_data","Destination":"/data","RW":true}`, true},
		{"anonymous volume of Podman", `{"Type":"volume","Name":"0f3a","Source":"/home/u/.local/share/containers/storage/volumes/0f3a/_data","Destination":"/var/lib/db","RW":true}`, true},
		{"folder", `{"Type":"bind","Source":"/srv/app","Destination":"/data","RW":true}`, true},
		{"all of the host", `{"Type":"bind","Source":"/","Destination":"/host","RW":true}`, true},
		{"folder mounted below /run inside", `{"Type":"bind","Source":"/srv/app","Destination":"/run/app","RW":true}`, true},
		{"folder whose name begins as a system place", `{"Type":"bind","Source":"/devices/app","Destination":"/data","RW":true}`, true},
		{"read-only volume", `{"Type":"volume","Name":"data","Destination":"/data","RW":false}`, false},
		{"read-only folder", `{"Type":"bind","Source":"/srv/app","Destination":"/data","RW":false}`, false},
		{"tmpfs", `{"Type":"tmpfs","Destination":"/tmp","RW":true}`, false},
		{"image", `{"Type":"image","Source":"nginx:1","Destination":"/img","RW":true}`, false},
		{"Docker's socket", `{"Type":"bind","Source":"/var/run/docker.sock","Destination":"/var/run/docker.sock","RW":true}`, false},
		{"Podman's socket of a user", `{"Type":"bind","Source":"/run/user/1000/podman/podman.sock","Destination":"/var/run/docker.sock","RW":true}`, false},
		{"a socket elsewhere", `{"Type":"bind","Source":"/srv/app/agent.socket","Destination":"/agent","RW":true}`, false},
		{"a socket of another name", `{"Type":"bind","Source":"/srv/proxy/api","Destination":"/var/run/docker.sock","RW":true}`, false},
		{"device", `{"Type":"bind","Source":"/dev/dri","Destination":"/dev/dri","RW":true}`, false},
		{"proc", `{"Type":"bind","Source":"/proc","Destination":"/host/proc","RW":true}`, false},
		{"sys", `{"Type":"bind","Source":"/sys/fs/cgroup","Destination":"/sys/fs/cgroup","RW":true}`, false},
		{"run", `{"Type":"bind","Source":"/run/dbus/","Destination":"/run/dbus","RW":true}`, false},
		{"the time", `{"Type":"bind","Source":"/etc/localtime","Destination":"/etc/localtime","RW":true}`, false},
		{"a zone", `{"Type":"bind","Source":"/usr/share/zoneinfo/Europe/London","Destination":"/etc/localtime","RW":true}`, false},
	} {
		var m container.MountPoint
		if err := json.Unmarshal([]byte(tc.mount), &m); err != nil {
			t.Fatal(err)
		}
		got := toContainerInfo(container.Summary{Mounts: []container.MountPoint{{Type: "tmpfs", RW: true}, m}}).WritesStorage
		if got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
