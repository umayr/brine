package server

import (
	"net"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5/middleware"
	"golang.org/x/net/netutil"
)

// maxRequestBody is the most of any request body that is read: a little more
// than the largest thing a page sends, a 4 MiB file encoded as a form field.
// Handlers that expect less hold their own tighter limits.
const maxRequestBody = 16 << 20

// boundBodies holds maxRequestBody for every request but a push with Git, which
// may be larger. That one holds a limit of its own, and reads past it so that
// Git can show why it is refused.
func boundBodies(next http.Handler) http.Handler {
	bounded := middleware.RequestSize(maxRequestBody)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A path that is not clean is routed as another one.
		p := r.URL.Path
		if r.Method == http.MethodPost && p == path.Clean(p) && strings.HasPrefix(p, "/git/") && strings.HasSuffix(p, "/git-receive-pack") {
			next.ServeHTTP(w, r)
			return
		}
		bounded.ServeHTTP(w, r)
	})
}

// maxConnections bounds how many connections are open at once, so that a client
// cannot use up the process's file descriptors. Browsers, agents and streams
// together stay far below it.
var maxConnections = 1024

// maxPerAddress is how many of those one remote address has open at once.
var maxPerAddress = 256

// listen takes addr. A connection past maxConnections waits until one closes,
// and one past maxPerAddress is closed. Addresses of proxies, the trusted
// proxies, have no limit of their own.
func listen(addr string, proxies []netip.Prefix) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return netutil.LimitListener(limitAddresses(listener, maxPerAddress, proxies), maxConnections), nil
}

// addressListener counts the open connections of each remote address, and
// closes one that would be more than most.
type addressListener struct {
	net.Listener
	most    int
	proxies []netip.Prefix

	mu   sync.Mutex
	open map[netip.Addr]int // only addresses with a connection open
}

func limitAddresses(l net.Listener, most int, proxies []netip.Prefix) *addressListener {
	return &addressListener{Listener: l, most: most, proxies: proxies, open: map[netip.Addr]int{}}
}

func (l *addressListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, limited := l.countedAs(conn.RemoteAddr())
		if !limited {
			return conn, nil
		}
		if l.take(from) {
			return &addressConn{Conn: conn, release: sync.OnceFunc(func() { l.release(from) })}, nil
		}
		_ = conn.Close()
	}
}

// countedAs is what a connection from remote counts against: its IPv4 address,
// also when it is written as an IPv6 one, or its IPv6 /64. It reports false for
// a trusted proxy, and for what is no IP address.
func (l *addressListener) countedAs(remote net.Addr) (netip.Addr, bool) {
	from, err := netip.ParseAddrPort(remote.String())
	if err != nil {
		return netip.Addr{}, false
	}
	addr := from.Addr().Unmap().WithZone("")
	if slices.ContainsFunc(l.proxies, func(p netip.Prefix) bool { return p.Contains(addr) }) {
		return netip.Addr{}, false
	}
	if addr.Is6() {
		network, _ := addr.Prefix(64) // an IPv6 address has 64 bits to keep
		addr = network.Addr()
	}
	return addr, true
}

func (l *addressListener) take(from netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[from] >= l.most {
		return false
	}
	l.open[from]++
	return true
}

func (l *addressListener) release(from netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[from]--; l.open[from] == 0 {
		delete(l.open, from)
	}
}

// addressConn counts until it is closed, also once it has been hijacked.
type addressConn struct {
	net.Conn
	release func()
}

func (c *addressConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}
