package plan

import (
	"fmt"
	"sort"

	"github.com/umayr/brine/dill/internal/config"
)

func portKey(p config.PortBinding) string {
	proto := p.Protocol
	if proto == "" {
		proto = "tcp"
	}
	return fmt.Sprintf("%s/%s", p.Target, proto)
}

func compatiblePort(dp, lp config.PortBinding) bool {
	if portKey(dp) != portKey(lp) {
		return false
	}
	// A desired host port of zero asks the engine to allocate the port.
	allocated := dp.Published == "0" && lp.Published != "" && lp.Published != "0"
	if dp.Published != lp.Published && !allocated {
		return false
	}
	if dp.HostIP == "" {
		return lp.HostIP == "" || lp.HostIP == "0.0.0.0" || lp.HostIP == "::"
	}
	return dp.HostIP == lp.HostIP
}

func diffPorts(desired, live []config.PortBinding) []FieldDiff {
	// Sort a private copy: matching order is stable without mutating caller data.
	live = append([]config.PortBinding(nil), live...)
	sort.Slice(live, func(i, j int) bool {
		a, b := live[i], live[j]
		if portKey(a) != portKey(b) {
			return portKey(a) < portKey(b)
		}
		if a.Published != b.Published {
			return a.Published < b.Published
		}
		return a.HostIP < b.HostIP
	})
	slots := groupPortSlots(desired, live)
	owners := maximumPortMatching(desired, live, slots)
	return remainingPortDiffs(desired, live, slots, owners)
}

func oppositeWildcard(a, b string) bool {
	return (a == "::" && b == "0.0.0.0") || (a == "0.0.0.0" && b == "::")
}

type portSlot struct{ first, second int }

// groupPortSlots folds equivalent default IPv4/IPv6 rows unless explicit rules need them.
func groupPortSlots(desired, live []config.PortBinding) []portSlot {
	explicitMatch := func(lp config.PortBinding) bool {
		for _, dp := range desired {
			if dp.HostIP != "" && compatiblePort(dp, lp) {
				return true
			}
		}
		return false
	}
	var slots []portSlot
	grouped := make([]bool, len(live))
	for i, lp := range live {
		if grouped[i] {
			continue
		}
		slot := portSlot{first: i, second: -1}
		if !explicitMatch(lp) && (lp.HostIP == "0.0.0.0" || lp.HostIP == "::") {
			for j := i + 1; j < len(live); j++ {
				other := live[j]
				// Rows with the same key and published port are contiguous.
				if portKey(lp) != portKey(other) || lp.Published != other.Published {
					break
				}
				if grouped[j] || explicitMatch(other) {
					continue
				}
				if oppositeWildcard(lp.HostIP, other.HostIP) {
					slot.second, grouped[j] = j, true
					break
				}
			}
		}
		slots = append(slots, slot)
	}
	return slots
}

// maximumPortMatching can reassign an earlier wildcard match to make room for a more specific rule.
func maximumPortMatching(desired, live []config.PortBinding, slots []portSlot) []int {
	owners := make([]int, len(slots))
	for i := range owners {
		owners[i] = -1
	}
	var assign func(int, []bool) bool
	assign = func(d int, seen []bool) bool {
		for i, slot := range slots {
			if seen[i] || !compatiblePort(desired[d], live[slot.first]) {
				continue
			}
			seen[i] = true
			if owners[i] == -1 || assign(owners[i], seen) {
				owners[i] = d
				return true
			}
		}
		return false
	}
	for i := range desired {
		assign(i, make([]bool, len(slots)))
	}
	return owners
}

// remainingPortDiffs pairs unmatched rules by target/protocol, then emits sorted leftovers.
func remainingPortDiffs(desired, live []config.PortBinding, slots []portSlot, owners []int) []FieldDiff {
	matched, used := make([]bool, len(desired)), make([]bool, len(live))
	for i, owner := range owners {
		if owner >= 0 {
			matched[owner], used[slots[i].first] = true, true
			if slots[i].second >= 0 {
				used[slots[i].second] = true
			}
		}
	}
	// Engines may expand one default binding into an IPv4/IPv6 pair.
	for i, owner := range owners {
		if owner < 0 || desired[owner].HostIP != "" || slots[i].second >= 0 {
			continue
		}
		other := live[slots[i].first]
		for j, lp := range live {
			if !used[j] && lp.Published == other.Published && compatiblePort(desired[owner], lp) && oppositeWildcard(lp.HostIP, other.HostIP) {
				used[j] = true
				break
			}
		}
	}
	var diffs []FieldDiff
	for d, dp := range desired {
		if matched[d] {
			continue
		}
		diff := FieldDiff{Field: "port." + portKey(dp), After: portStr(dp)}
		for _, slot := range slots {
			lp := live[slot.first]
			if used[slot.first] || portKey(dp) != portKey(lp) {
				continue
			}
			used[slot.first] = true
			// A default binding reads back as the wildcard address, one or both
			// families. Saying it would show a change of address that is none.
			if dp.HostIP == "" && (lp.HostIP == "0.0.0.0" || slot.second >= 0) {
				lp.HostIP = ""
				if slot.second >= 0 {
					used[slot.second] = true
				}
			}
			diff.Before = portStr(lp)
			break
		}
		diffs = append(diffs, diff)
	}
	for i, lp := range live {
		if !used[i] && lp.Published != "" {
			diffs = append(diffs, FieldDiff{Field: "port." + portKey(lp), Before: portStr(lp)})
		}
	}
	sort.Slice(diffs, func(i, j int) bool {
		if diffs[i].Field != diffs[j].Field {
			return diffs[i].Field < diffs[j].Field
		}
		if diffs[i].Before != diffs[j].Before {
			return diffs[i].Before < diffs[j].Before
		}
		return diffs[i].After < diffs[j].After
	})
	return diffs
}

func portStr(p config.PortBinding) string {
	if p.Published == "" {
		return p.Target
	}
	if p.HostIP != "" {
		return fmt.Sprintf("%s:%s->%s", p.HostIP, p.Published, p.Target)
	}
	return fmt.Sprintf("%s->%s", p.Published, p.Target)
}
