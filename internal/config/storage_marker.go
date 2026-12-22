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
		DeclaredVolumes: s.DeclaredVolumes, BaseDir: s.BaseDir,
		// Never run. An image without a command of its own needs one.
		Command: []string{"dill-storage-check"}}, nil
}
