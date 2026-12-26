package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ParseProxy reads one --trusted-proxy value: an address or a CIDR range.
func ParseProxy(text string) (netip.Prefix, error) {
	if addr, err := netip.ParseAddr(text); err == nil && addr.Zone() == "" {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(text)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not an address or a CIDR range", text)
	}
	return prefix.Masked(), nil
}

// TrustProxies makes a request that comes from one of proxies carry the address
// the proxy says it is from, so that sign-in limits and the audit log see the
// person and not the proxy. X-Forwarded-For is read from the right, up to the
// first address that is not a proxy: whatever stands left of that one, its
// sender chose. With no proxies, or from any other address, the header is not
// read. Nothing else is taken from it.
func TrustProxies(proxies []netip.Prefix, next http.Handler) http.Handler {
	if len(proxies) == 0 {
		return next
	}
	trusted := func(addr netip.Addr) bool {
		for _, p := range proxies {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddr(clientIP(r))
		if err != nil || !trusted(peer.Unmap().WithZone("")) {
			next.ServeHTTP(w, r)
			return
		}
		client := peer.Unmap().WithZone("")
		sent := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		for _, s := range slices.Backward(sent) {
			one := strings.TrimSpace(s)
			addr, err := netip.ParseAddr(one)
			if err != nil {
				with, portErr := netip.ParseAddrPort(one)
				if portErr != nil {
					break
				}
				addr = with.Addr()
			}
			client = addr.Unmap().WithZone("")
			if !trusted(client) {
				break
			}
		}
		out := r.Clone(r.Context())
		out.RemoteAddr = net.JoinHostPort(client.String(), "0")
		next.ServeHTTP(w, out)
	})
}
