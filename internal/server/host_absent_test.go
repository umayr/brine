package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/testutil"
)

// A stack whose host is not there is refused, and never runs on Brine's own host
// instead: any call to that one's agent but the one that asks its name
// panics here, which answers 500.
func TestAStackOfAnAbsentHostIsNeverRunLocally(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{Hosts: &deploys.Hosts{Local: silentAgent{}}})
	testutil.Create(t, s.Stacks, "demo", "name = \"demo\"\n")
	testutil.OK(t, s.Stacks.SetHost("demo", "h1"))
	for _, c := range [][3]string{
		{"POST", "/up", `{}`}, {"POST", "/down", `{}`}, {"POST", "/stop", `{}`}, {"POST", "/start", `{}`}, {"POST", "/restart", `{}`},
		{"POST", "/teardown", `{"confirm":"demo"}`}, {"POST", "/recover", `{"choice":"previous"}`}, {"POST", "/job", `{"job":"x"}`}, {"POST", "/plan", `{}`}, {"GET", "/plan", ``},
		{"POST", "/update", `{"request":"x"}`}, {"POST", "/update/pull", `{}`}, {"POST", "/goback", `{"request":"x"}`},
		{"DELETE", "", `{"remove_containers":true}`}, {"DELETE", "", `{"remove_containers":false}`},
	} {
		r := httptest.NewRequest(c[0], "http://127.0.0.1:8080/api/stacks/h1/demo"+c[1], strings.NewReader(c[2]))
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if said := w.Body.String(); !strings.Contains(said, "refused (host_not_deployable)") && !strings.Contains(said, "Nothing was run on Brine's own host") {
			t.Errorf("%v: %d %s", c, w.Code, w.Body)
		}
	}
	if _, err := s.Stacks.Get("demo"); err != nil {
		t.Fatalf("the stack was deleted: %v", err)
	}
}

// silentAgent is an agent that cannot be asked about its machine.
type silentAgent struct{ agentapi.HostServiceClient }

func (silentAgent) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return nil, errors.New("synthetic: no answer")
}
