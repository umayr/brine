package auth

import (
	"context"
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

type forwardedHostKey struct{}

type proxyPeerKey struct{}

// ProxyPeer is the address of the trusted proxy that r came from, which
// TrustProxies replaced with that of whoever sent r.
func ProxyPeer(r *http.Request) (netip.Addr, bool) {
	addr, ok := r.Context().Value(proxyPeerKey{}).(netip.Addr)
	return addr, ok
}

// forwardedHosts are the hosts a trusted proxy says r was asked for, none from
// any other sender. Proxies behind one another may each add theirs.
func forwardedHosts(r *http.Request) []string {
	sent, _ := r.Context().Value(forwardedHostKey{}).([]string)
	var out []string
	for _, value := range sent {
		for host := range strings.SplitSeq(value, ",") {
			out = append(out, strings.TrimSpace(host))
		}
	}
	return out
}

// TrustProxies makes a request that comes from one of proxies carry the address
// the proxy says it is from, so that sign-in limits and the audit log see the
// person and not the proxy. X-Forwarded-For is read from the right, up to the
// first address that is not a proxy: whatever stands left of that one, its
// sender chose. With no proxies, or from any other address, the header is not
// read. The only other header taken from a proxy is X-Forwarded-Host, which
// forwardedHosts gives.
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
		ctx := context.WithValue(r.Context(), proxyPeerKey{}, peer.Unmap().WithZone(""))
		out := r.Clone(context.WithValue(ctx, forwardedHostKey{}, r.Header.Values("X-Forwarded-Host")))
		out.RemoteAddr = net.JoinHostPort(client.String(), "0")
		next.ServeHTTP(w, out)
	})
}
