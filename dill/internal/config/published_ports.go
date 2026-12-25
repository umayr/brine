package config

import (
	"fmt"
	"net"
	"sort"
)

// validatePublishedPorts rejects a host port and protocol that is published
// twice on overlapping addresses. A wildcard or unset address overlaps every
// address, except that one service may publish on 0.0.0.0 and on ::, which
// Docker can do; two different specific addresses do not overlap. Port 0
// requests a dynamic port and never conflicts. Services are checked in name
// order so the message is stable.
func validatePublishedPorts(services map[string]*Service) error {
	type binding struct{ service, ip, declared, target string }
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	seen := map[string][]binding{}
	for _, name := range names {
		svc := services[name]
		if svc == nil {
			continue
		}
		ports, err := NormalizePorts(svc.Ports)
		if err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		for _, p := range ports {
			if p.Published == "" || p.Published == "0" {
				continue
			}
			ip := canonicalHostIP(p.HostIP)
			key := p.Protocol + "/" + p.Published
			for _, prior := range seen[key] {
				if ip != "" && prior.ip != "" && ip != prior.ip {
					continue
				}
				if prior.service != name {
					where := "on " + hostIPLabel(ip)
					if prior.ip != ip {
						where = fmt.Sprintf("on %s and %s", hostIPLabel(prior.ip), hostIPLabel(ip))
					}
					return fmt.Errorf("services %q and %q both publish host port %s/%s %s", prior.service, name, p.Published, p.Protocol, where)
				}
				if !otherFamily(prior.declared, p.HostIP) {
					return fmt.Errorf("service %q publishes host port %s/%s twice (container port %s on %s, %s on %s)", name, p.Published, p.Protocol, prior.target, hostIPLabel(prior.ip), p.Target, hostIPLabel(ip))
				}
			}
			seen[key] = append(seen[key], binding{name, ip, p.HostIP, p.Target})
		}
	}
	return nil
}

// canonicalHostIP returns "" for an unset or wildcard address and the
// canonical text of any other address.
func canonicalHostIP(raw string) string {
	ip := net.ParseIP(raw)
	if ip == nil || ip.IsUnspecified() {
		return ""
	}
	return ip.String()
}

// otherFamily reports whether one address is IPv4 and the other IPv6.
func otherFamily(a, b string) bool {
	x, y := net.ParseIP(a), net.ParseIP(b)
	return x != nil && y != nil && (x.To4() == nil) != (y.To4() == nil)
}

func hostIPLabel(ip string) string {
	if ip == "" {
		return "all addresses"
	}
	return ip
}
