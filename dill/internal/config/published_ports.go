package config

import (
	"fmt"
	"net"
	"sort"
)

// validatePublishedPorts rejects two services that publish the same host port
// and protocol on overlapping addresses. A wildcard or unset address overlaps
// every address; two different specific addresses do not. Port 0 requests a
// dynamic port and never conflicts. Services are checked in name order so the
// message is stable.
func validatePublishedPorts(services map[string]*Service) error {
	type binding struct{ service, ip string }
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
				if prior.service != name && (ip == "" || prior.ip == "" || ip == prior.ip) {
					where := "on " + hostIPLabel(ip)
					if prior.ip != ip {
						where = fmt.Sprintf("on %s and %s", hostIPLabel(prior.ip), hostIPLabel(ip))
					}
					return fmt.Errorf("services %q and %q both publish host port %s/%s %s", prior.service, name, p.Published, p.Protocol, where)
				}
			}
			seen[key] = append(seen[key], binding{name, ip})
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

func hostIPLabel(ip string) string {
	if ip == "" {
		return "all addresses"
	}
	return ip
}
