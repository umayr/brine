package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStorageMarkerMounts(t *testing.T) {
	const good = `{"id":"nas-photos","file":".dill-storage"}`
	for name, c := range map[string]struct{ mount, want string }{
		"bind":             {`{"type":"bind","source":"/mnt/nas","target":"/data","expect":` + good + `}`, ""},
		"null":             {`{"type":"bind","source":"/mnt/nas","target":"/data","expect":null}`, ""},
		"relative source":  {`{"type":"bind","source":"./data","target":"/data","expect":` + good + `}`, "absolute source"},
		"no id":            {`{"type":"bind","source":"/mnt/nas","target":"/data","expect":{"id":"","file":"x"}}`, "valid id"},
		"path as file":     {`{"type":"bind","source":"/mnt/nas","target":"/data","expect":{"id":"a","file":"../x"}}`, "plain file name"},
		"parent as file":   {`{"type":"bind","source":"/mnt/nas","target":"/data","expect":{"id":"a","file":".."}}`, "plain file name"},
		"on a volume use":  {`{"type":"volume","volume":"db","target":"/data","expect":` + good + `}`, "do not support"},
		"on a tmpfs mount": {`{"type":"tmpfs","target":"/data","expect":` + good + `}`, "do not support"},
	} {
		mounts, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(c.mount)}, "/project")
		if c.want == "" {
			if err != nil || (mounts[0].Expect != nil) != (name == "bind") {
				t.Error(name, err, mounts)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Error(name, err)
		}
	}
	bad := &DillConfig{Volumes: map[string]VolumeDeclaration{"db": {Ownership: VolumeManaged, Expect: &StorageMarker{ID: "a", File: "x/y"}}}}
	if err := BindVolumes(bad); err == nil || !strings.Contains(err.Error(), "plain file name") {
		t.Error(err)
	}
}

func TestExpectedStorage(t *testing.T) {
	marker := &StorageMarker{ID: "a", File: DefaultMarkerFile}
	service := func(expect bool) *Service {
		s := &Service{Image: "app", Environment: map[string]string{"K": "v"}, Privileged: true,
			DeclaredVolumes: map[string]VolumeDeclaration{"db": {Ownership: VolumeManaged}, "other": {Ownership: VolumeManaged}},
			Mounts: []json.RawMessage{
				json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`),
				json.RawMessage(`{"type":"volume","volume":"other","target":"/other"}`),
				json.RawMessage(`{"type":"volume","volume":"db","target":"/db"}`),
				json.RawMessage(`{"type":"bind","source":"/mnt/nas","target":"/nas"}`),
			}}
		if expect {
			s.DeclaredVolumes["db"] = VolumeDeclaration{Ownership: VolumeManaged, Expect: marker}
			s.Mounts[3] = json.RawMessage(`{"type":"bind","source":"/mnt/nas","target":"/nas","expect":{"id":"b","file":"m"}}`)
		}
		return s
	}
	plain, expecting := service(false), service(true)
	if only, err := plain.ExpectedStorage(); err != nil || only != nil {
		t.Fatal(only, err)
	}
	only, err := expecting.ExpectedStorage()
	if err != nil || only.Image != "app" || only.Environment != nil || only.Privileged || len(only.Command) == 0 {
		t.Fatal(only, err)
	}
	mounts, err := only.NormalizedVolumes()
	if err != nil || len(mounts) != 2 || mounts[0].Target != "/db" || mounts[0].Expect.ID != "a" || mounts[1].Target != "/nas" || mounts[1].Expect.File != "m" {
		t.Fatal(mounts, err)
	}
	// An expectation is not part of the container: adding one recreates nothing.
	before, err := ServiceConfigHash("s", "app", plain)
	if err != nil {
		t.Fatal(err)
	}
	if after, err := ServiceConfigHash("s", "app", expecting); err != nil || after != before {
		t.Fatal("the config hash changed", err)
	}
}
