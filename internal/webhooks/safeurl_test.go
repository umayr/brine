package webhooks

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestValidateDestination(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://example.com", "https://user:password@example.com", "https://example.com?token=private", "https://example.com?", "https://example.com/#fragment", "https://localhost/a", "https://sub.localhost/a", "https://127.0.0.1/a", "https://[::1]/a", "https://169.254.169.254/", "https://example.com:0/", "https://example.com:65536/", "https://example.com:/", "https:///missing"} {
		if ValidateDestination(raw) == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"https://hooks.example.com/events", "https://hooks.example.com:8443/events", "https://10.0.0.1/events"} {
		if e := ValidateDestination(raw); e != nil {
			t.Errorf("rejected configuration %q: %v", raw, e)
		}
	}
}
func TestDestinationIPPolicy(t *testing.T) {
	t.Parallel()
	n := deliveryNetwork{allowed: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fc00::/7")}}
	for _, ip := range []string{"0.0.0.0", "127.0.0.1", "::1", "169.254.169.254", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "224.0.0.1", "ff02::1", "100.100.100.200", "fd00:ec2::254", "2002:7f00:1::", "64:ff9b::7f00:1", "192.168.1.1"} {
		if n.permits(netip.MustParseAddr(ip)) {
			t.Errorf("accepted %s", ip)
		}
	}
	for _, ip := range []string{"10.1.2.3", "::ffff:10.1.2.3", "2606:4700::1111", "1.1.1.1"} {
		if !n.permits(netip.MustParseAddr(ip)) {
			t.Errorf("rejected %s", ip)
		}
	}
}
func TestPinnedDNSRejectsMixedAnswers(t *testing.T) {
	t.Parallel()
	called := false
	n := deliveryNetwork{lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("127.0.0.1")}, nil
	}, dial: func(context.Context, string, string) (net.Conn, error) {
		called = true
		return nil, errors.New("offline")
	}}
	if _, e := n.dialContext(context.Background(), "tcp", "hooks.example.com:443"); e == nil || called {
		t.Fatal("mixed DNS allowed a dial")
	}
	n.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
	}
	n.dial = func(_ context.Context, _, address string) (net.Conn, error) {
		called = true
		if address != "1.1.1.1:443" {
			t.Fatalf("not pinned: %s", address)
		}
		return nil, errors.New("offline")
	}
	n.dialContext(context.Background(), "tcp", "hooks.example.com:443")
	if !called {
		t.Fatal("validated IP not dialed")
	}
}
func TestDeliveryClientPolicy(t *testing.T) {
	t.Parallel()
	for _, cidr := range []string{"0.0.0.0/0", "10.0.0.1/0", "127.0.0.0/8", "169.254.0.0/16", "::/0", "invalid", "fd00:ec2::254/128"} {
		if _, e := NewDeliveryClient([]string{cidr}); e == nil {
			t.Errorf("accepted allowlist %s", cidr)
		}
	}
	c, e := NewDeliveryClient([]string{"10.0.0.0/8"})
	if e != nil {
		t.Fatal(e)
	}
	tr := c.Transport.(*http.Transport)
	if tr.Proxy != nil || tr.TLSClientConfig.InsecureSkipVerify || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("unsafe transport")
	}
}

func TestPrivateDestinationsStayPrivate(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://192.168.1.5/topic", "https://10.0.0.1:8443/topic", "http://localhost:8080/topic", "http://127.0.0.1/a", "http://[::1]:80/a", "http://nas/topic", "http://nas.lan/topic"} {
		if e := validateDestination(raw, true); e != nil {
			t.Errorf("refused %q: %v", raw, e)
		}
		if raw != "https://10.0.0.1:8443/topic" && ValidateDestination(raw) == nil {
			t.Errorf("a webhook may be at %q", raw)
		}
	}
	for _, raw := range []string{"ftp://nas/a", "http://user:password@nas/a", "http://nas/a?token=b", "http://nas/#a", "http://1.1.1.1/a", "https://1.1.1.1/a", "http://169.254.169.254/latest", "http://[::ffff:169.254.169.254]/", "http://[fd00:ec2::254]/", "http://100.100.100.200/", "http://168.63.129.16/", "http://0.0.0.0/"} {
		if validateDestination(raw, true) == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	n := deliveryNetwork{private: true}
	for _, ip := range []string{"127.0.0.1", "::1", "10.1.2.3", "::ffff:192.168.1.1", "fd12::1"} {
		if !n.permits(netip.MustParseAddr(ip)) {
			t.Errorf("refused %s", ip)
		}
	}
	for _, ip := range []string{"1.1.1.1", "2606:4700::1111", "0.0.0.0", "169.254.169.254", "::ffff:169.254.169.254", "fd00:ec2::254", "fd00:ec2::23", "100.100.100.200", "168.63.129.16", "224.0.0.1"} {
		if n.permits(netip.MustParseAddr(ip)) {
			t.Errorf("sent to %s", ip)
		}
	}
}

func TestAlertOverPlainHTTPOnlyWhereAllowed(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), testService(t, 10)
	reached := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer elsewhere.Close()
	var got []string
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+" "+r.Header.Get("Authorization"))
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		}
	}))
	defer home.Close()
	in := AlertInput{Kind: AlertNtfy, Address: home.URL + "/topic", Key: "synthetic", Kinds: []string{"host"}}
	if _, e := s.SaveAlertDestination(ctx, in); !errors.Is(e, ErrInvalid) {
		t.Fatalf("saved without the tick: %v", e)
	}
	in.Private = true
	d, e := s.SaveAlertDestination(ctx, in)
	if e != nil || !d.Private {
		t.Fatal(d, e)
	}
	if failure, e := s.TestAlert(ctx, d.ID); e != nil || failure != "" || len(got) != 1 || got[0] != "/topic Bearer synthetic" {
		t.Fatalf("%q %v %q", failure, e, got)
	}
	in.ID, in.Address, in.Key = d.ID, home.URL+"/moved", ""
	if _, e = s.SaveAlertDestination(ctx, in); e != nil {
		t.Fatal(e)
	}
	if failure, e := s.TestAlert(ctx, d.ID); e != nil || failure == "" || reached || len(got) != 2 || got[1] != "/moved " {
		t.Fatalf("%q %v, elsewhere %v, %q", failure, e, reached, got)
	}
	in.Private = false
	if _, e = s.SaveAlertDestination(ctx, in); !errors.Is(e, ErrInvalid) {
		t.Fatalf("unticked and still http: %v", e)
	}
	// The kinds that are services on the internet have no such choice.
	if _, e = s.SaveAlertDestination(ctx, AlertInput{Kind: AlertSlack, Private: true, Address: home.URL, Kinds: []string{"host"}}); !errors.Is(e, ErrInvalid) {
		t.Fatalf("Slack over http: %v", e)
	}
	if _, _, e = s.SaveEndpoint(ctx, Endpoint{Name: "x", URL: home.URL, Events: []string{"operation.completed"}, Enabled: true}); !errors.Is(e, ErrInvalid) {
		t.Fatalf("a webhook over http: %v", e)
	}
}
