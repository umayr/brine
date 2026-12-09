package remoteui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/targetregistry"
)

type metricsSessionFixture struct {
	fixtureReadSession
	read func(context.Context, string) (agentclient.ContainerMetrics, error)
}

func (s metricsSessionFixture) ContainerMetrics(ctx context.Context, id string) (agentclient.ContainerMetrics, error) {
	return s.read(ctx, id)
}

func TestRemoteContainerMetricsRequiresSessionAndLease(t *testing.T) {
	a, _, _, cookie, _ := setup(t)
	registry, err := targetregistry.Open(filepath.Join(t.TempDir(), "registry"))
	if err != nil {
		t.Fatal(err)
	}
	p := &memoryLeaseFixture{}
	b, err := NewReadBackend(registry, p)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(b, a)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	var readErr error
	max, zero := "18446744073709551615", "0"
	sample := agentclient.ContainerMetrics{ContainerID: testID, ObservedAt: time.Now(), MemoryUsageBytes: &max, NetworkRxBytes: &zero}
	p.session = observationReadSession{binding: "fixture-binding", ReadSession: metricsSessionFixture{
		read: func(ctx context.Context, id string) (agentclient.ContainerMetrics, error) {
			calls++
			if id != testID || !p.active || ctx.Err() != nil {
				t.Fatal("read escaped exact identity or lease")
			}
			return sample, readErr
		},
	}}
	read := func(host, id string, authenticated bool) *leaseCheckingWriter {
		req := httptest.NewRequest(http.MethodGet, containerMetricsPath+"?host="+host+"&container="+id, nil)
		if authenticated {
			req.AddCookie(cookie)
		}
		w := &leaseCheckingWriter{ResponseRecorder: httptest.NewRecorder(), provider: &p.fixtureLeaseProvider}
		h.Protected().ServeHTTP(w, req)
		if p.active {
			t.Fatal("lease held after response")
		}
		return w
	}
	if read("host", testID, false).Code == 200 || read("other", testID, true).Code == 200 || read("host", "short", true).Code == 200 || calls != 0 {
		t.Fatal("invalid request reached metrics acquisition")
	}
	w := read("host", testID, true)
	if w.Code != 200 || w.unleased || w.Header().Get("Cache-Control") != "no-store" || calls != 1 {
		t.Fatal("leased observation not delivered", w.Code)
	}
	for _, field := range []string{`"memoryUsageBytes":"18446744073709551615"`, `"networkRxBytes":"0"`, `"networkTxBytes":null`, `"cpuBasisPoints":null`} {
		if !strings.Contains(w.Body.String(), field) {
			t.Errorf("missing %s", field)
		}
	}
	readErr = agentclient.ErrContainerMetricsUnsupported
	if w = read("host", testID, true); w.Code != 501 || w.unleased {
		t.Fatal("unsupported not distinguished", w.Code)
	}
	readErr = errors.New("private diagnostic")
	if w = read("host", testID, true); w.Code != 503 || strings.Contains(w.Body.String(), readErr.Error()) {
		t.Fatal("failure not sanitized", w.Code)
	}
	readErr, sample.ContainerID = nil, strings.Repeat("f", 64)
	if w = read("host", testID, true); w.Code != 503 {
		t.Fatal("wrong observation identity accepted", w.Code)
	}
	p.session = observationReadSession{ReadSession: p.session}
	if w = read("host", testID, true); w.Code != 501 || calls != 4 {
		t.Fatal("session without pinned binding reached reader", w.Code, calls)
	}
}
