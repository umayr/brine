package web

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// sourceFailure is what the service returns when the stack's files cannot be
// packed: the host is never asked.
func sourceFailure(t *testing.T, r *deployRig) error {
	t.Helper()
	_, err := r.svc.Plan(context.Background(), hostdeploy.PlanInput{
		Stack: "web", Host: "h1", Actor: "owner", Entrypoint: "compose.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) { return nil, errors.New("synthetic unreadable file") }},
	})
	var source *hostdeploy.SourceError
	if !errors.As(err, &source) || len(r.host.PlanReqs) != 0 {
		t.Fatalf("plan of an unreadable source: %v plans=%d", err, len(r.host.PlanReqs))
	}
	return err
}

// When Brine cannot pack the stack's files, the notice says the source cannot
// be read and that nothing was sent, never that nothing is known.
func TestUnreadableSourceSaysNothingWasSent(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	n := r.handler.hostMessage(context.Background(), sourceFailure(t, r))
	if n.Title != "The source cannot be read" || !strings.HasSuffix(n.Text, "Nothing was sent.") || strings.Contains(n.Text, "Nothing is known") {
		t.Fatalf("%+v", n)
	}
}
