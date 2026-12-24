package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// GPUs mirrors the Pkl Gpus type alias: the NVIDIA GPUs of a service.
type GPUs struct {
	Count int      // the first so many, or AllGPUs; 0 when IDs are named
	IDs   []string // sorted
}

// AllGPUs is the Count that stands for every GPU, as in Docker's API.
const AllGPUs = -1

const maxGPUs = 128

var gpuID = regexp.MustCompile(`^([0-9]+(:[0-9]+)?|(GPU|MIG)-[0-9A-Za-z-]+)$`)

// Validate mirrors the Pkl constraints.
func (g GPUs) Validate() error {
	if len(g.IDs) == 0 {
		if g.Count != AllGPUs && (g.Count < 1 || g.Count > maxGPUs) {
			return fmt.Errorf(`gpus must be "all", a number from 1 to %d, or a list of GPUs`, maxGPUs)
		}
		return nil
	}
	if g.Count != 0 {
		return errors.New("gpus is either a number or a list of GPUs")
	}
	for i, id := range g.IDs {
		if !gpuID.MatchString(id) {
			return errors.New("gpus names a GPU by its index or UUID, as nvidia-smi -L lists them")
		}
		if slices.Contains(g.IDs[:i], id) {
			return errors.New("gpus names a GPU twice")
		}
	}
	return nil
}

// UnmarshalJSON accepts "all", a number, or a list of names.
func (g *GPUs) UnmarshalJSON(data []byte) error {
	var out GPUs
	var word string
	if json.Unmarshal(data, &word) == nil && word == "all" {
		out.Count = AllGPUs
	} else if json.Unmarshal(data, &out.Count) == nil {
		out.Count = max(out.Count, 0) // -1 is not a way to write "all"
	} else if json.Unmarshal(data, &out.IDs) != nil {
		return errors.New(`gpus must be "all", a number or a list of GPUs`)
	}
	slices.Sort(out.IDs)
	if err := out.Validate(); err != nil {
		return err
	}
	*g = out
	return nil
}

// MarshalJSON writes the form UnmarshalJSON reads.
func (g GPUs) MarshalJSON() ([]byte, error) {
	switch {
	case len(g.IDs) > 0:
		return json.Marshal(g.IDs)
	case g.Count == AllGPUs:
		return json.Marshal("all")
	}
	return json.Marshal(g.Count)
}

// String is the request as Docker's --gpus takes it.
func (g GPUs) String() string {
	switch {
	case len(g.IDs) > 0:
		return "device=" + strings.Join(g.IDs, ",")
	case g.Count == AllGPUs:
		return "all"
	}
	return strconv.Itoa(g.Count)
}
