package config

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// DefaultMarkerFile is the marker's file unless the recipe names another.
const DefaultMarkerFile = ".dill-storage"

// StorageMarker mirrors the Pkl StorageMarker class: the file at the root of a
// mount that must hold ID.
type StorageMarker struct {
	ID   string `json:"id"`
	File string `json:"file"`
}

var (
	markerID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	markerFile = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)
)

func (m *StorageMarker) validate() error {
	if !markerID.MatchString(m.ID) {
		return errors.New("a storage marker needs a valid id")
	}
	if !markerFile.MatchString(m.File) || m.File == "." || m.File == ".." {
		return errors.New("a storage marker's file must be a plain file name")
	}
	return nil
}

// expectBind validates the marker of a bind. Relative sources are project files,
// which Dill may ship itself.
func expectBind(m Mount) error {
	if m.Expect == nil {
		return nil
	}
	if !strings.HasPrefix(*m.Source, "/") {
		return errors.New("expect needs an absolute source")
	}
	return m.Expect.validate()
}

// ExpectedStorage is the part of a workload that its storage markers can be
// checked with: its image and the mounts that expect one. It is nil when none
// does.
func (s *Service) ExpectedStorage() (*Service, error) {
	mounts, err := s.NormalizedVolumes()
	if err != nil {
		return nil, err
	}
	var kept []json.RawMessage
	for i, m := range mounts {
		if m.Expect != nil {
			kept = append(kept, s.Mounts[i])
		}
	}
	if kept == nil {
		return nil, nil
	}
	return &Service{Image: s.Image, PinnedImage: s.PinnedImage, Platform: s.Platform, Mounts: slices.Clip(kept),
		DeclaredVolumes: s.DeclaredVolumes, BaseDir: s.BaseDir, Command: neverRun}, nil
}

// neverRun is the command of a storage check. An image without a command of its
// own needs one.
var neverRun = []string{"dill-storage-check"}

// StorageProbe is a workload that mounts one storage, a folder or an existing
// volume, to look for its marker file. The ID it expects is nobody's.
func StorageProbe(kind, source, file, image string) (*Service, error) {
	expect := &StorageMarker{ID: "any", File: file}
	mount := map[string]any{"type": kind, "target": "/storage", "readOnly": true}
	s := &Service{PinnedImage: image, Command: neverRun}
	if kind == "volume" {
		mount["volume"] = "storage"
		s.DeclaredVolumes = map[string]VolumeDeclaration{"storage": {Ownership: VolumeExternal, Name: source, Expect: expect}}
	} else {
		mount["source"], mount["expect"] = source, expect
	}
	raw, err := json.Marshal(mount)
	s.Mounts = []json.RawMessage{raw}
	return s, err
}

// StorageHoldDir is where a container has the marker files it must not start
// without, each under a number: the engine refuses to start a container when the
// source of a mount is not there. It is a contract with running containers.
const StorageHoldDir = "/.dill/storage"

// HoldStorage sets the storage without which each service must not start: what
// its own mounts expect and what those of the services it depends on do. A stack
// that start refuses gets none, because nothing could bring it up again.
func HoldStorage(cfg *DillConfig) error {
	for _, s := range cfg.Services {
		if s.RequiresPrivilege() || s.NetworkOwner != "" {
			return nil
		}
	}
	for name, s := range cfg.Services {
		s.Holds = nil
		for _, of := range StorageServices(cfg, name) {
			mounts, err := cfg.Services[of].NormalizedVolumes()
			if err != nil {
				return err
			}
			for _, m := range mounts {
				if m.Expect != nil && !slices.ContainsFunc(s.Holds, func(h VolumeMount) bool {
					return h.Type == m.Type && h.Source == m.Source && h.Expect.File == m.Expect.File
				}) {
					s.Holds = append(s.Holds, m)
				}
			}
		}
	}
	return nil
}

// StorageServices is the service and all it depends on, itself first.
func StorageServices(cfg *DillConfig, service string) []string {
	names := []string{service}
	for i := 0; i < len(names); i++ {
		for _, dep := range slices.Sorted(slices.Values(cfg.Services[names[i]].DependsOn)) {
			if cfg.Services[dep] != nil && !slices.Contains(names, dep) {
				names = append(names, dep)
			}
		}
	}
	return names
}
