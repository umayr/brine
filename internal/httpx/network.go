package httpx

import "net/netip"

// Network is what one sender can be taken to have, for limits that go by
// address: an IPv4 address, or an IPv6 /64, which is the least a customer gets.
// IPv4 written inside IPv6 is IPv4. Anything that is no address is itself.
func Network(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if addr = addr.Unmap(); addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr.WithZone(""), 64).Masked().String()
}
