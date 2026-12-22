package config

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
)

// ResourceLimits is the normalized resource configuration for a service.
// Zero values mean "unset"; PidsLimit -1 means unlimited.
type ResourceLimits struct {
	Memory            int64 `json:"memory,omitempty"`
	MemoryReservation int64 `json:"memoryReservation,omitempty"`
	NanoCPUs          int64 `json:"nanoCpus,omitempty"`
	CPUShares         int64 `json:"cpuShares,omitempty"`
	PidsLimit         int64 `json:"pidsLimit,omitempty"`
}

// IsZero reports whether no limit is configured.
func (r ResourceLimits) IsZero() bool {
	return r.Memory == 0 && r.MemoryReservation == 0 && r.NanoCPUs == 0 &&
		r.CPUShares == 0 && r.PidsLimit == 0
}

// NormalizeResources validates the typed resource fields and converts them to engine units.
func NormalizeResources(svc *Service) (ResourceLimits, error) {
	var r ResourceLimits

	if svc.MemLimit != nil {
		if *svc.MemLimit < minMemoryBytes {
			return r, fmt.Errorf("memLimit must be at least 6 MiB")
		}
		r.Memory = *svc.MemLimit
	}
	if svc.MemReservation != nil {
		if *svc.MemReservation <= 0 {
			return r, fmt.Errorf("memReservation must be positive")
		}
		if svc.MemLimit != nil && *svc.MemReservation > *svc.MemLimit {
			return r, fmt.Errorf("memReservation must not exceed memLimit")
		}
		r.MemoryReservation = *svc.MemReservation
	}
	if svc.CPUs != nil {
		cpus := *svc.CPUs
		if math.IsNaN(cpus) || math.IsInf(cpus, 0) || cpus < minCPUs {
			return r, fmt.Errorf("cpus %v must be at least 0.01", cpus)
		}
		// Convert through the shortest decimal form so 0.33333 is not 0.33332999...
		n, err := parseScaledDecimal(strconv.FormatFloat(cpus, 'f', -1, 64), 1_000_000_000)
		if err != nil {
			return r, fmt.Errorf("cpus %v: %w", cpus, err)
		}
		// Both engines enforce CPU limits using a 100000-microsecond
		// period and an integer quota. Normalize to that shared precision
		// before hashing, creating containers, or comparing live state.
		r.NanoCPUs = n / 10_000 * 10_000
	}
	if svc.CPUShares != nil {
		if *svc.CPUShares < minCPUShares || *svc.CPUShares > maxCPUShares {
			return r, fmt.Errorf("cpuShares must be between 2 and 262144")
		}
		r.CPUShares = int64(*svc.CPUShares)
	}
	if svc.PidsLimit != nil {
		if *svc.PidsLimit != -1 && *svc.PidsLimit <= 0 {
			return r, fmt.Errorf("pidsLimit must be -1 or positive")
		}
		r.PidsLimit = int64(*svc.PidsLimit)
	}
	return r, nil
}

// Resource quantities use decimal notation, not fractions, hexadecimal, or
// floating-point special values. Parse exactly so large integers and decimal
// fractions cannot round across the int64 boundary.
var resourceDecimal = regexp.MustCompile(`^\+?([0-9]+(\.[0-9]*)?|\.[0-9]+)$`)
var errBelowResourceUnit = errors.New("positive quantity is smaller than one unit")

func parseScaledDecimal(s string, multiplier int64) (int64, error) {
	if !resourceDecimal.MatchString(s) {
		return 0, fmt.Errorf("must be a non-negative decimal number")
	}
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid decimal number")
	}
	v.Mul(v, new(big.Rat).SetInt64(multiplier))
	if v.Cmp(new(big.Rat).SetInt64(1<<63-1)) > 0 {
		return 0, fmt.Errorf("overflows int64")
	}
	n := new(big.Int).Quo(v.Num(), v.Denom()).Int64()
	if v.Sign() > 0 && n == 0 {
		return 0, errBelowResourceUnit
	}
	return n, nil
}
