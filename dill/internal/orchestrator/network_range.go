package orchestrator

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// DefaultNetworkRange is where a network's addresses come from when the engine
// has none of its own left and no other range is set.
const DefaultNetworkRange = "10.213.0.0/16"

const (
	// networkRangeBits is the size of the range one network gets.
	networkRangeBits = 26
	// networkRangeTries is how many ranges are asked for when the engine says
	// that one overlaps: another deployment took it, or on Podman the host
	// uses it.
	networkRangeTries = 8
)

// ParseNetworkRange reads a range to take networks' addresses from.
func ParseNetworkRange(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err == nil && p == p.Masked() && p.Bits() >= 8 && p.Bits() <= 24 {
		for _, private := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
			if within := netip.MustParsePrefix(private); within.Bits() <= p.Bits() && within.Contains(p.Addr()) {
				return p, nil
			}
		}
	}
	return netip.Prefix{}, fmt.Errorf("%q is not a private IPv4 range from /8 to /24, such as %s", s, DefaultNetworkRange)
}

// SetNetworkRange sets the range engine takes a network's addresses from when
// it has none left. Unset, that is [DefaultNetworkRange].
func SetNetworkRange(engine Engine, block netip.Prefix) {
	switch e := engine.(type) {
	case *DockerEngine:
		e.networkRange = block
	case *PodmanEngine:
		e.networkRange = block
	}
}

type networkRangeReport struct{}

// ReportNetworkRanges has report told of each network that is made for ctx with
// a range that Dill picked, and why it did.
func ReportNetworkRanges(ctx context.Context, report func(network, note string)) context.Context {
	return context.WithValue(ctx, networkRangeReport{}, report)
}

// rangesExhausted reports an engine that has no range of its own left to give a
// network.
func rangesExhausted(err error) bool {
	return saysAny(err,
		"all predefined address pools have been fully subnetted",         // Docker
		"could not find an available, non-overlapping IPv4 address pool", // older Docker
		"could not find free subnet from subnet pools")                   // Podman
}

// rangeTaken reports a subnet that the engine refused because it is in use.
func rangeTaken(err error) bool {
	return saysAny(err,
		"Pool overlaps with other one on this address space", // Docker
		"networks have overlapping",                          // Docker's bridge driver
		"is already used on the host or by another config")   // Podman
}

func saysAny(err error, texts ...string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(err.Error(), text) })
}

// RangeError says why no range of the block gave a network. Nothing was made.
type RangeError struct{ error }

func (e RangeError) Unwrap() error { return e.error }

// CreateInRange makes a network that nobody gave a subnet. create is first
// asked, with the zero prefix, to leave the range to the engine. Only when the
// engine has none left is it asked again, with a free one of block, which is
// [DefaultNetworkRange] when not set. taken lists the subnets of the engine's
// networks. picked is the range the network was made with, or zero when the
// engine chose.
func CreateInRange(block netip.Prefix, taken func() ([]netip.Prefix, error), create func(netip.Prefix) error) (picked netip.Prefix, err error) {
	var none netip.Prefix
	err = create(none)
	if err == nil || !rangesExhausted(err) {
		return none, err
	}
	if !block.IsValid() {
		block = netip.MustParsePrefix(DefaultNetworkRange)
	}
	var refused []netip.Prefix
	var last error
	for range networkRangeTries {
		// Read each time: another deployment may have taken some since.
		listed, listErr := taken()
		if listErr != nil {
			return none, RangeError{fmt.Errorf("%w; no range could be picked, as the networks could not be listed: %w", err, listErr)}
		}
		free, ok := freeRange(block, append(listed, refused...))
		if !ok {
			return none, RangeError{fmt.Errorf("the engine has no address range left, and no /%d of %s is free: remove unused networks, or set another range with --network-range", networkRangeBits, block)}
		}
		if last = create(free); last == nil {
			return free, nil
		}
		if !rangeTaken(last) {
			return none, last
		}
		refused = append(refused, free)
	}
	return none, RangeError{fmt.Errorf("the engine refused %d ranges of %s as in use; try again, or set another range with --network-range: %w", networkRangeTries, block, last)}
}

// createRanged makes a bridge network that names no IPv4 subnet, as
// [CreateInRange] does.
func createRanged(ctx context.Context, e networkAPI, name string, block netip.Prefix, create func(*config.Subnet) error) error {
	picked, err := CreateInRange(block, func() ([]netip.Prefix, error) {
		listed, err := e.networkSubnets(ctx)
		if err != nil {
			return nil, err
		}
		var taken []netip.Prefix
		for _, entry := range listed[false] { // "name subnet"
			_, subnet, _ := strings.Cut(entry, " ")
			if p, err := netip.ParsePrefix(subnet); err == nil {
				taken = append(taken, p)
			}
		}
		return taken, nil
	}, func(free netip.Prefix) error {
		if !free.IsValid() {
			return create(nil)
		}
		return create(&config.Subnet{Subnet: free.String(), Gateway: free.Addr().Next().String()})
	})
	if report, ok := ctx.Value(networkRangeReport{}).(func(string, string)); ok && picked.IsValid() {
		if !block.IsValid() {
			block = netip.MustParsePrefix(DefaultNetworkRange)
		}
		report(name, fmt.Sprintf("the engine had no address range of its own left, so Dill picked %s from %s", picked, block))
	}
	return err
}

// freeRange is the first range of block that overlaps none of taken.
func freeRange(block netip.Prefix, taken []netip.Prefix) (netip.Prefix, bool) {
	base := block.Addr().As4()
	first := binary.BigEndian.Uint32(base[:])
	for i := range uint32(1) << (networkRangeBits - block.Bits()) {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], first+i<<(32-networkRangeBits))
		if p := netip.PrefixFrom(netip.AddrFrom4(a), networkRangeBits); !slices.ContainsFunc(taken, p.Overlaps) {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

// ownRange reports a network whose IPv4 range is not the recipe's to say: a
// bridge that names none.
func ownRange(s *config.NetworkSettings) bool {
	return s == nil || s.Driver == "" && s.IPv4 == nil
}
