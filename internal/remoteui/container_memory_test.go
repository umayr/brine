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

type memoryLeaseFixture struct {
	fixtureLeaseProvider
	session ReadSession
}

func (p *memoryLeaseFixture) Acquire(ctx context.Context, host string) (context.Context, ReadSession, func() error, error) {
	ctx, _, release, err := p.fixtureLeaseProvider.Acquire(ctx, host)
	return ctx, p.session, release, err
}

type memorySessionFixture struct {
	fixtureReadSession
	memory func(context.Context, string) (agentclient.ContainerMemory, error)
}

func (s memorySessionFixture) ContainerMemory(ctx context.Context, id string) (agentclient.ContainerMemory, error) {
	return s.memory(ctx, id)
}

func TestRemoteContainerMemoryRequiresSessionAndLease(t *testing.T) {
	a, _, _, cookie, _ := setup(t)
	r, err := targetregistry.Open(filepath.Join(t.TempDir(), "registry"))
	if err != nil {
		t.Fatal(err)
	}
	p := &memoryLeaseFixture{}
	b, err := NewReadBackend(r, p)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(b, a)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	var sampleErr error
	p.session = memorySessionFixture{memory: func(_ context.Context, id string) (agentclient.ContainerMemory, error) {
		calls++
		if id != testID || !p.active {
			t.Fatal("sample escaped exact ID or lease")
		}
		return agentclient.ContainerMemory{ContainerID: id, ObservedAt: time.Now()}, sampleErr
	}}
	read := func(host, id string, authenticated bool) *leaseCheckingWriter {
		req := httptest.NewRequest("GET", containerMemoryPath+"?host="+host+"&container="+id, nil)
		if authenticated {
			req.AddCookie(cookie)
		}
		w := &leaseCheckingWriter{ResponseRecorder: httptest.NewRecorder(), provider: &p.fixtureLeaseProvider}
		h.Protected().ServeHTTP(w, req)
		if p.active {
			t.Fatal("lease retained after serving")
		}
		return w
	}
	if read("host", testID, false).Code == 200 || read("host", "short", true).Code == 200 || read("other", testID, true).Code == 200 || calls != 0 {
		t.Fatal("invalid request acquired memory")
	}
	w := read("host", testID, true)
	if w.Code != 200 || w.unleased || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"memoryUsageBytes":0`) || calls != 1 {
		t.Fatal("leased zero response not delivered", w.Code)
	}
	sampleErr = agentclient.ErrContainerMemoryUnsupported
	if w = read("host", testID, true); w.Code != http.StatusNotImplemented || w.unleased {
		t.Fatal("unsupported agent not distinguished")
	}
	sampleErr = errors.New("private diagnostic")
	if w = read("host", testID, true); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), sampleErr.Error()) {
		t.Fatal("failure was not sanitized")
	}
	p.session = observationReadSession{ReadSession: p.session}
	if w = read("host", testID, true); w.Code != http.StatusNotImplemented || calls != 3 {
		t.Fatal("forwarded session reached HTTPS reader", w.Code, calls)
	}
}
