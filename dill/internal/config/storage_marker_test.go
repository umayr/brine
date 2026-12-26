package config

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestStorageMarkerMounts(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	marker := &StorageMarker{ID: "a", File: ".dill-storage"}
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

func TestHoldStorage(t *testing.T) {
	t.Parallel()
	bind := func(source string) json.RawMessage {
		return json.RawMessage(`{"type":"bind","source":"` + source + `","target":"/data","expect":{"id":"a","file":"m"}}`)
	}
	stack := func() *DillConfig {
		return &DillConfig{Services: map[string]*Service{
			"db":    {Image: "db", Mounts: []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"db","target":"/db"}`), bind("/mnt/nas")}},
			"web":   {Image: "web", DependsOn: []string{"cache", "db", "gone"}, Mounts: []json.RawMessage{bind("/mnt/nas"), bind("/mnt/photos")}[1:]},
			"proxy": {Image: "proxy", DependsOn: []string{"web"}},
			"cache": {Image: "cache"},
		}, Volumes: map[string]VolumeDeclaration{"db": {Ownership: VolumeManaged, Expect: &StorageMarker{ID: "b", File: "which"}}}}
	}
	holds := func(cfg *DillConfig, service string) string {
		var out []string
		for _, h := range cfg.Services[service].Holds {
			out = append(out, h.EngineName("app")+"/"+h.Expect.File)
		}
		return strings.Join(out, " ")
	}
	cfg := stack()
	if err := BindVolumes(cfg); err != nil {
		t.Fatal(err)
	}
	before, err := ServiceConfigHash("app", "web", cfg.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	if err := HoldStorage(cfg); err != nil {
		t.Fatal(err)
	}
	for service, want := range map[string]string{
		"cache": "", "db": "app_db/which /mnt/nas/m",
		"web": "/mnt/photos/m app_db/which /mnt/nas/m", "proxy": "/mnt/photos/m app_db/which /mnt/nas/m",
	} {
		if got := holds(cfg, service); got != want {
			t.Errorf("%s holds %q, want %q", service, got, want)
		}
	}
	// An upgrade must not recreate a container.
	if after, err := ServiceConfigHash("app", "web", cfg.Services["web"]); err != nil || after != before {
		t.Error("a hold changes the hash", err)
	}
	// What start refuses is not held: nothing would bring it back.
	for name, change := range map[string]func(*Service){
		"privileged":        func(s *Service) { s.Privileged = true },
		"shared namespaces": func(s *Service) { s.NetworkOwner = "web" },
	} {
		cfg := stack()
		change(cfg.Services["cache"])
		if err := errors.Join(BindVolumes(cfg), HoldStorage(cfg)); err != nil || holds(cfg, "db") != "" {
			t.Error(name, err, holds(cfg, "db"))
		}
	}
}

func TestStorageProbe(t *testing.T) {
	t.Parallel()
	for kind, source := range map[string]string{"bind": "/mnt/nas", "volume": "photos"} {
		probe, err := StorageProbe(kind, source, "m", "sha256:1")
		if err != nil {
			t.Fatal(kind, err)
		}
		mounts, err := probe.NormalizedVolumes()
		if err != nil || len(mounts) != 1 || mounts[0].EngineName("app") != source || mounts[0].Expect.File != "m" || !mounts[0].ReadOnly || probe.ImageRef() != "sha256:1" {
			t.Error(kind, err, mounts)
		}
	}
}
