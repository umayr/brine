package server

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// arriving is a listener of the connections it is given, in their order.
type arriving struct{ conns []*fromConn }

func (l *arriving) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, net.ErrClosed
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}
func (*arriving) Close() error   { return nil }
func (*arriving) Addr() net.Addr { return &net.TCPAddr{} }

// fromConn is a connection from an address, which notes that it was closed.
type fromConn struct {
	net.Conn
	from   string
	mu     sync.Mutex
	closed bool
}

func (c *fromConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(c.from), 40000))
}

func (c *fromConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

// accepted are the addresses of those of from that l lets through, when they
// arrive in that order, and their connections. The others must be closed.
func accepted(t *testing.T, l *addressListener, from ...string) (addrs []string, conns []net.Conn) {
	t.Helper()
	var all []*fromConn
	for _, addr := range from {
		all = append(all, &fromConn{from: addr})
	}
	l.Listener = &arriving{conns: slices.Clone(all)}
	through := map[*fromConn]bool{}
	for {
		c, err := l.Accept()
		if err != nil {
			break
		}
		conns = append(conns, c)
		raw, ok := c.(*fromConn)
		if !ok {
			raw = c.(*addressConn).Conn.(*fromConn)
		}
		through[raw] = true
		addrs = append(addrs, raw.from)
	}
	for _, c := range all {
		if c.closed == through[c] {
			t.Fatalf("%s: accepted %v, closed %v", c.from, through[c], c.closed)
		}
	}
	return addrs, conns
}

func TestEachAddressHasItsOwnLimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ from, want []string }{
		"one address at its limit does not stop another": {
			[]string{"192.0.2.1", "192.0.2.1", "192.0.2.1", "192.0.2.2", "2001:db8::1"},
			[]string{"192.0.2.1", "192.0.2.1", "192.0.2.2", "2001:db8::1"},
		},
		"an IPv4-mapped address is its IPv4 address": {
			[]string{"192.0.2.1", "::ffff:192.0.2.1", "::ffff:192.0.2.1", "192.0.2.1", "::ffff:192.0.2.2"},
			[]string{"192.0.2.1", "::ffff:192.0.2.1", "::ffff:192.0.2.2"},
		},
		"an IPv6 /64 is one address": {
			[]string{"2001:db8:0:1::1", "2001:db8:0:1:ffff::2", "2001:db8:0:1::3", "2001:db8:0:2::1"},
			[]string{"2001:db8:0:1::1", "2001:db8:0:1:ffff::2", "2001:db8:0:2::1"},
		},
		"a zone does not make another address": {
			[]string{"fe80::1%a", "fe80::2%b", "fe80::3"},
			[]string{"fe80::1%a", "fe80::2%b"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := accepted(t, limitAddresses(nil, 2, nil), tc.from...)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("accepted %v, want %v", got, tc.want)
			}
		})
	}
}

func TestATrustedProxyHasNoLimitOfItsOwn(t *testing.T) {
	t.Parallel()
	l := limitAddresses(nil, 1, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/28"), netip.MustParsePrefix("2001:db8::5/128")})
	from := []string{"192.0.2.1", "192.0.2.1", "::ffff:192.0.2.1", "2001:db8::5", "2001:db8::5"}
	if got, _ := accepted(t, l, from...); !slices.Equal(got, from) {
		t.Fatalf("accepted %v", got)
	}
	if len(l.open) != 0 {
		t.Fatalf("a proxy is counted: %v", l.open)
	}
	// Its neighbour in the /64 is not the proxy.
	if got, _ := accepted(t, l, "2001:db8::6", "2001:db8::6", "192.0.2.16", "192.0.2.16"); !slices.Equal(got, []string{"2001:db8::6", "192.0.2.16"}) {
		t.Fatalf("accepted %v", got)
	}
}

func TestAClosedConnectionIsCountedOff(t *testing.T) {
	t.Parallel()
	l := limitAddresses(nil, 2, nil)
	_, conns := accepted(t, l, "192.0.2.1", "192.0.2.1")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _ = conns[0].Close() })
	}
	wg.Wait()
	// One place is free, however often its connection was closed.
	got, more := accepted(t, l, "192.0.2.1", "192.0.2.1")
	if len(got) != 1 {
		t.Fatalf("accepted %v", got)
	}
	_, _ = conns[1].Close(), more[0].Close()
	if len(l.open) != 0 {
		t.Fatalf("an address with nothing open is kept: %v", l.open)
	}
}

// Over TCP, as Brine listens: a connection past its address's limit is closed
// while others are still accepted, and a hijacked one counts until it closes.
func TestListenBoundsOneAddress(t *testing.T) {
	defer func(n int) { maxPerAddress = n }(maxPerAddress)
	maxPerAddress = 1
	for name, proxies := range map[string][]netip.Prefix{
		"a client":        nil,
		"a trusted proxy": {netip.MustParsePrefix("127.0.0.1/32")},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := listen("127.0.0.1:0", proxies)
			testutil.OK(t, err)
			hijacked := make(chan net.Conn, 4)
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				c, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.WriteString(c, "+")
				hijacked <- c
			})}
			go func() { _ = srv.Serve(l) }()
			defer srv.Close()
			// open dials, and reports whether the request reached the handler.
			open := func() bool {
				c, err := net.Dial("tcp", l.Addr().String())
				testutil.OK(t, err)
				t.Cleanup(func() { _ = c.Close() })
				testutil.OK(t, c.SetDeadline(time.Now().Add(10*time.Second)))
				_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: brine\r\n\r\n")
				answer := make([]byte, 1)
				_, err = io.ReadFull(c, answer)
				if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
					t.Fatal("the connection was neither answered nor closed")
				}
				return err == nil
			}
			if !open() {
				t.Fatal("the first connection was not served")
			}
			first := <-hijacked
			defer first.Close()
			if got, want := open(), proxies != nil; got != want {
				t.Fatalf("a second connection was served: %v", got)
			}
			testutil.OK(t, first.Close())
			if !open() {
				t.Fatal("not served once the first had closed")
			}
			for len(hijacked) > 0 {
				_ = (<-hijacked).Close()
			}
		})
	}
}
