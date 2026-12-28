package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/client"

	"github.com/umayr/brine/dill/internal/config"
)

// The engines' own words, as Docker 27 and 29 and Podman 6 answered, and Docker
// before 27.
const (
	dockerFull      = "Error response from daemon: all predefined address pools have been fully subnetted"
	olderDockerFull = "Error response from daemon: could not find an available, non-overlapping IPv4 address pool among the defaults to assign to the network"
	podmanFull      = "netavark: could not find free subnet from subnet pools"
	dockerTaken     = "Error response from daemon: invalid pool request: Pool overlaps with other one on this address space"
	bridgeTaken     = "Error response from daemon: cannot create network 1a (br-1a): conflicts with network 2b (br-2b): networks have overlapping IPv4"
	podmanTaken     = "netavark: subnet 10.213.0.0/26 is already used on the host or by another config"
)

func TestParseNetworkRange(t *testing.T) {
	for _, s := range []string{DefaultNetworkRange, "10.0.0.0/8", "172.16.0.0/12", "172.31.5.0/24", "192.168.0.0/16"} {
		if p, err := ParseNetworkRange(s); err != nil || p.String() != s {
			t.Errorf("%q: %v %v", s, p, err)
		}
	}
	for _, s := range []string{
		"", "10.213.0.0", "10.213.1.0/16", // not a network
		"10.0.0.0/7", "10.0.0.0/25", // too large, too small
		"8.8.0.0/16", "172.0.0.0/8", "172.32.0.0/16", "192.168.0.0/15", // not private
		"fd00::/64", "::ffff:10.0.0.0/104",
	} {
		if p, err := ParseNetworkRange(s); err == nil {
			t.Errorf("%q was read as %v", s, p)
		}
	}
}

func TestFreeRange(t *testing.T) {
	for name, tc := range map[string]struct {
		block string
		taken []string
		want  string // "" for none
	}{
		"nothing taken":          {"10.213.0.0/16", nil, "10.213.0.0/26"},
		"the same range":         {"10.213.0.0/16", []string{"10.213.0.0/26"}, "10.213.0.64/26"},
		"a larger one holds it":  {"10.213.0.0/16", []string{"10.213.0.0/24"}, "10.213.1.0/26"},
		"a smaller one in it":    {"10.213.0.0/16", []string{"10.213.0.16/28", "10.213.0.70/32"}, "10.213.0.128/26"},
		"a neighbour outside":    {"10.213.0.0/16", []string{"10.212.255.192/26", "10.214.0.0/16"}, "10.213.0.0/26"},
		"IPv6 beside":            {"10.213.0.0/16", []string{"fd00::/64", "::/0"}, "10.213.0.0/26"},
		"a gap":                  {"10.213.0.0/24", []string{"10.213.0.0/26", "10.213.0.128/25"}, "10.213.0.64/26"},
		"full of small ones":     {"10.213.0.0/24", []string{"10.213.0.0/26", "10.213.0.64/26", "10.213.0.128/26", "10.213.0.192/26"}, ""},
		"all held by a larger":   {"10.213.0.0/16", []string{"10.0.0.0/8"}, ""},
		"the block taken itself": {"10.213.0.0/24", []string{"10.213.0.0/24"}, ""},
	} {
		var taken []netip.Prefix
		for _, s := range tc.taken {
			taken = append(taken, netip.MustParsePrefix(s))
		}
		got, ok := freeRange(netip.MustParsePrefix(tc.block), taken)
		if ok != (tc.want != "") || ok && got.String() != tc.want {
			t.Errorf("%s: %v %v, want %q", name, got, ok, tc.want)
		}
	}
}

// pools is an engine whose own address pools are used up, and which gives a
// subnet to one network.
type pools struct {
	networkAPI
	mu      sync.Mutex
	subnets []string // "name subnet"
	listErr error
	// listed is called after the networks are read.
	listed func()
}

func (p *pools) networkSubnets(context.Context) (map[bool][]string, error) {
	p.mu.Lock()
	v4 := slices.Clone(p.subnets)
	p.mu.Unlock()
	if p.listed != nil {
		p.listed()
	}
	return map[bool][]string{false: v4, true: {"six fd00::/64"}}, p.listErr
}

func (p *pools) add(name string, s *config.Subnet) error {
	if s == nil {
		return errors.New(dockerFull)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, have := range p.subnets {
		if _, subnet, _ := strings.Cut(have, " "); netip.MustParsePrefix(subnet).Overlaps(netip.MustParsePrefix(s.Subnet)) {
			return errors.New(dockerTaken)
		}
	}
	p.subnets = append(p.subnets, name+" "+s.Subnet)
	return nil
}

// ranged runs createRanged against an engine that answers in turn with answers,
// and then with yes. asked has the subnet of each call, "" for the engine's own.
func ranged(t *testing.T, e *pools, block string, answers ...string) (asked []string, note string, err error) {
	t.Helper()
	ctx := ReportNetworkRanges(t.Context(), func(network, said string) { note = network + ": " + said })
	prefix := netip.Prefix{}
	if block != "" {
		prefix = netip.MustParsePrefix(block)
	}
	err = createRanged(ctx, e, "demo", prefix, func(s *config.Subnet) error {
		picked := ""
		if s != nil {
			picked = s.Subnet
			if want := netip.MustParsePrefix(s.Subnet).Addr().Next().String(); s.Gateway != want {
				t.Errorf("gateway of %s is %s", s.Subnet, s.Gateway)
			}
		}
		asked = append(asked, picked)
		if len(asked) <= len(answers) && answers[len(asked)-1] != "" {
			return errors.New(answers[len(asked)-1])
		}
		return nil
	})
	return asked, note, err
}

func TestCreateRanged(t *testing.T) {
	t.Run("the engine gives a range", func(t *testing.T) {
		asked, note, err := ranged(t, &pools{listErr: errors.New("not asked")}, "")
		if err != nil || note != "" || !slices.Equal(asked, []string{""}) {
			t.Fatal(asked, note, err)
		}
	})
	t.Run("another refusal", func(t *testing.T) {
		for _, other := range []string{"permission denied", dockerTaken, "network with name demo already exists"} {
			asked, _, err := ranged(t, &pools{}, "", other)
			if err == nil || err.Error() != other || len(asked) != 1 {
				t.Fatal(asked, err)
			}
		}
	})
	for _, full := range []string{dockerFull, olderDockerFull, podmanFull} {
		t.Run(full, func(t *testing.T) {
			asked, note, err := ranged(t, &pools{subnets: []string{"bridge 10.213.0.0/24"}}, "", full)
			if err != nil || !slices.Equal(asked, []string{"", "10.213.1.0/26"}) {
				t.Fatal(asked, err)
			}
			if want := "demo: the engine had no address range of its own left, so Dill picked 10.213.1.0/26 from 10.213.0.0/16"; note != want {
				t.Fatal(note)
			}
		})
	}
	t.Run("taken meanwhile", func(t *testing.T) {
		for _, taken := range []string{dockerTaken, bridgeTaken, podmanTaken} {
			asked, _, err := ranged(t, &pools{}, "10.9.0.0/24", podmanFull, taken, taken)
			if err != nil || !slices.Equal(asked, []string{"", "10.9.0.0/26", "10.9.0.64/26", "10.9.0.128/26"}) {
				t.Fatal(taken, asked, err)
			}
		}
	})
	t.Run("every range refused", func(t *testing.T) {
		answers := append([]string{dockerFull}, slices.Repeat([]string{dockerTaken}, networkRangeTries)...)
		asked, note, err := ranged(t, &pools{}, "", answers...)
		if len(asked) != 1+networkRangeTries || note != "" || err == nil ||
			err.Error() != "the engine refused 8 ranges of 10.213.0.0/16 as in use; deploy again, or set another range with --network-range: "+dockerTaken {
			t.Fatal(asked, note, err)
		}
	})
	t.Run("another refusal of a picked range", func(t *testing.T) {
		asked, _, err := ranged(t, &pools{}, "", dockerFull, "permission denied")
		if err == nil || err.Error() != "permission denied" || len(asked) != 2 {
			t.Fatal(asked, err)
		}
	})
	t.Run("the block is full", func(t *testing.T) {
		asked, note, err := ranged(t, &pools{subnets: []string{"other 10.9.0.0/24"}}, "10.9.0.0/24", dockerFull)
		if len(asked) != 1 || note != "" || err == nil ||
			err.Error() != "the engine has no address range left, and no /26 of 10.9.0.0/24 is free: remove unused networks, or set another range with --network-range" {
			t.Fatal(asked, note, err)
		}
	})
	t.Run("the networks cannot be listed", func(t *testing.T) {
		unlisted := errors.New("no list")
		asked, _, err := ranged(t, &pools{listErr: unlisted}, "", dockerFull)
		if len(asked) != 1 || !errors.Is(err, unlisted) || !strings.Contains(err.Error(), dockerFull) {
			t.Fatal(asked, err)
		}
	})
}

// Two deployments that read the networks before either has made its own pick the
// same range: the engine refuses one, which takes the next.
func TestCreateRangedAtOnce(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	var mu sync.Mutex
	reads := 0
	e := &pools{}
	e.listed = func() {
		mu.Lock()
		reads++
		first := reads <= 2
		mu.Unlock()
		if first {
			both.Done()
			both.Wait()
		}
	}
	var wg sync.WaitGroup
	for _, name := range []string{"one", "two"} {
		wg.Go(func() {
			if err := createRanged(t.Context(), e, name, netip.Prefix{}, func(s *config.Subnet) error { return e.add(name, s) }); err != nil {
				t.Error(name, err)
			}
		})
	}
	wg.Wait()
	var got []string
	for _, n := range e.subnets {
		_, subnet, _ := strings.Cut(n, " ")
		got = append(got, subnet)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"10.213.0.0/26", "10.213.0.64/26"}) || reads != 3 {
		t.Fatal(got, reads)
	}
}

// wire answers as an engine's network API does, and keeps what each create sent.
type wire struct {
	full    bool // the engine's own pools are used up
	podman  bool
	created []map[string]any
}

func (w *wire) serve(r *http.Request) (int, string) {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/networks/create"):
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		_ = json.Unmarshal(body, &sent)
		w.created = append(w.created, sent)
		if w.full && !strings.Contains(string(body), "10.213.") && !strings.Contains(string(body), "10.20.") {
			full := dockerFull
			if w.podman {
				full = podmanFull
			}
			return http.StatusInternalServerError, fmt.Sprintf(`{"message":%q,"cause":%q,"response":500}`, full, full)
		}
		return http.StatusCreated, `{}`
	case strings.HasSuffix(r.URL.Path, "/networks"), strings.HasSuffix(r.URL.Path, "/networks/json"):
		return http.StatusOK, `[]`
	}
	// An inspect of a network answers with the last one made.
	if len(w.created) == 0 {
		return http.StatusNotFound, `{"message":"no such network","cause":"no such network","response":404}`
	}
	body, _ := json.Marshal(w.created[len(w.created)-1])
	return http.StatusOK, string(body)
}

func wireEngines(t *testing.T, w *wire) Engine {
	t.Helper()
	if w.podman {
		p, conn := newContextTestEngine(t, t.Context())
		conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
			status, body := w.serve(r)
			return contextResponse(r, status, body), nil
		})
		return p
	}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		status, body := w.serve(r)
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(status)
		_, _ = io.WriteString(rw, body)
	}))
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}
}

func TestAdaptersPickANetworkRange(t *testing.T) {
	subnet := func(sent map[string]any, podman bool) string {
		list, _ := sent["subnets"].([]any)
		key := "subnet"
		if !podman {
			ipam, _ := sent["IPAM"].(map[string]any)
			list, _ = ipam["Config"].([]any)
			key = "Subnet"
		}
		var out []string
		for _, s := range list {
			out = append(out, fmt.Sprint(s.(map[string]any)[key]))
		}
		return strings.Join(out, " ")
	}
	declared := func(s *config.NetworkSettings) config.ResolvedNetwork {
		return config.ResolvedNetwork{Declared: "back", EngineName: "demo_back", Settings: s}
	}
	six := &config.Subnet{Subnet: "fd00:1::/64", Gateway: "fd00:1::1"}
	for _, podman := range []bool{false, true} {
		t.Run(fmt.Sprintf("podman=%t", podman), func(t *testing.T) {
			// With pools to give, an engine is asked for nothing it was not before.
			free := &wire{podman: podman}
			if err := wireEngines(t, free).EnsureNetwork(t.Context(), "demo"); err != nil {
				t.Fatal(err)
			}
			if len(free.created) != 1 || subnet(free.created[0], podman) != "" {
				t.Fatal(free.created)
			}
			if !podman {
				got, _ := json.Marshal(free.created[0])
				if want := `{"Attachable":false,"ConfigFrom":null,"ConfigOnly":false,"Driver":"bridge","IPAM":null,"Ingress":false,"Internal":false,"Labels":{"dill.managed":"true","dill.stack":"demo"},"Name":"demo","Options":null,"Scope":""}`; string(got) != want {
					t.Fatalf("sent %s", got)
				}
			}

			full := &wire{podman: podman, full: true}
			engine := wireEngines(t, full)
			SetNetworkRange(engine, netip.MustParsePrefix("10.213.8.0/24"))
			if err := engine.EnsureNetwork(t.Context(), "demo"); err != nil {
				t.Fatal(err)
			}
			if len(full.created) != 2 || subnet(full.created[1], podman) != "10.213.8.0/26" {
				t.Fatal(full.created)
			}

			for name, tc := range map[string]struct {
				settings *config.NetworkSettings
				want     []string // the subnets of each create
			}{
				"a bridge":             {nil, []string{"", "10.213.0.0/26"}},
				"IPv6 of its own":      {&config.NetworkSettings{IPv6: six}, []string{"fd00:1::/64", "fd00:1::/64 10.213.0.0/26"}},
				"a subnet of its own":  {&config.NetworkSettings{IPv4: &config.Subnet{Subnet: "10.20.0.0/24", Gateway: "10.20.0.1"}}, []string{"10.20.0.0/24"}},
				"macvlan":              {&config.NetworkSettings{Driver: config.DriverMacvlan, Parent: "eth0", Mode: "bridge"}, []string{""}},
				"ipvlan with its IPv6": {&config.NetworkSettings{Driver: config.DriverIpvlan, Parent: "eth0", Mode: "l2", IPv6: six}, []string{"fd00:1::/64"}},
			} {
				full := &wire{podman: podman, full: true}
				engine := wireEngines(t, full)
				api := engine.(networkAPI)
				r := declared(tc.settings)
				err := api.createDeclaredNetwork(t.Context(), r.EngineName, declaredNetworkLabels("demo", r.Declared), false, r.Settings)
				var got []string
				for _, sent := range full.created {
					got = append(got, subnet(sent, podman))
					if labels := fmt.Sprint(sent["Labels"], sent["labels"]); strings.Contains(labels, addressingLabel) {
						t.Error(name, "a picked range was recorded as declared:", labels)
					}
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("%s: asked for %q, %v", name, got, err)
				}
			}
		})
	}
}

// A network that got its range from Dill is the recipe's own: a later plan
// reuses it.
func TestPickedRangeIsNoChange(t *testing.T) {
	for _, s := range []*config.NetworkSettings{nil, {IPv6: &config.Subnet{Subnet: "fd00:1::/64", Gateway: "fd00:1::1"}}} {
		full := &wire{full: true}
		engine := wireEngines(t, full)
		r := config.ResolvedNetwork{Declared: "back", EngineName: "demo_back", Settings: s}
		did, err := declaredNetwork(t.Context(), engine.(networkAPI), "demo", r, true)
		if err != nil {
			t.Fatal(did, err)
		}
		if got, err := engine.PlanNetwork(t.Context(), "demo", r); got != "reuse managed" || err != nil {
			t.Fatal(got, err)
		}
	}
}
