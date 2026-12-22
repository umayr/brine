package config

import (
	"fmt"
	"regexp"
	"strings"
)

type VolumeOwnership string

const (
	VolumeManaged  VolumeOwnership = "managed"
	VolumeExternal VolumeOwnership = "external"
)

type VolumeDeclaration struct {
	Ownership     VolumeOwnership   `json:"ownership"`
	Name          string            `json:"name,omitempty"`
	Driver        string            `json:"driver,omitempty"`
	DriverOptions map[string]string `json:"driverOptions,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	// Expect is checked wherever the volume is mounted. It does not customise the
	// volume itself; see IsPlain.
	Expect *StorageMarker `json:"expect,omitempty"`
}

// IsPlain reports a managed volume with no fixed name, driver, options or labels.
// It behaves exactly like the stack-scoped volume Dill created before volumes
// had to be declared, so the checked profiles that refuse customised volumes
// accept it.
func (d VolumeDeclaration) IsPlain() bool {
	return d.Ownership == VolumeManaged && d.Name == "" && d.Driver == "" && len(d.DriverOptions)+len(d.Labels) == 0
}

// HasCustomVolumes reports whether any declaration is not plain.
func HasCustomVolumes(declared map[string]VolumeDeclaration) bool {
	for _, d := range declared {
		if !d.IsPlain() {
			return true
		}
	}
	return false
}

var volumeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func BindVolumes(cfg *DillConfig) error {
	for k, d := range cfg.Volumes {
		if !volumeID.MatchString(k) || (d.Name != "" && !volumeID.MatchString(d.Name)) {
			return fmt.Errorf("invalid volume identifier")
		}
		switch d.Ownership {
		case VolumeManaged:
		case VolumeExternal:
			if d.Name == "" || d.Driver != "" || len(d.DriverOptions)+len(d.Labels) != 0 {
				return fmt.Errorf("external volume %q requires name and forbids creation settings", k)
			}
		default:
			return fmt.Errorf("invalid volume ownership for %q", k)
		}
		if d.Expect != nil {
			if err := d.Expect.validate(); err != nil {
				return fmt.Errorf("volume %q: %w", k, err)
			}
		}
		for label := range d.Labels {
			if strings.HasPrefix(label, "dill.") {
				return fmt.Errorf("reserved label for volume %q", k)
			}
		}
	}
	for _, svc := range cfg.Services {
		if svc != nil {
			svc.DeclaredVolumes = cfg.Volumes
			if _, err := svc.NormalizedVolumes(); err != nil {
				return err
			}
			if s := svc.Snapshot; s != nil {
				s.DeclaredVolumes = cfg.Volumes
				if _, err := s.Workload().NormalizedVolumes(); err != nil {
					return err
				}
			}
		}
	}
	for _, job := range cfg.Jobs {
		if job != nil {
			job.DeclaredVolumes = cfg.Volumes
			if _, err := job.Workload().NormalizedVolumes(); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Service) NormalizedVolumes() ([]VolumeMount, error) {
	mounts, err := NormalizeVolumes(s.Mounts, s.BaseDir)
	if err != nil {
		return nil, err
	}
	for i := range mounts {
		m := &mounts[i]
		if m.Type != "volume" {
			continue
		}
		d, ok := s.DeclaredVolumes[m.Source]
		if !ok {
			return nil, fmt.Errorf("mount %q: volume is not declared in volumes", m.Source)
		}
		m.External = d.Ownership == VolumeExternal
		m.Name = d.Name
		m.Expect = d.Expect
		if !d.IsPlain() {
			m.Declaration = &d
		}
	}
	return mounts, nil
}
