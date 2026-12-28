package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// pushTarget matches no repository. It reads pushes slowly when told to, and
// reports whether the request still stood afterwards.
type pushTarget struct {
	webhooks.TriggerDispatcher
	wait    time.Duration
	matched chan error
}

func (p *pushTarget) Matches(ctx context.Context, _ webhooks.Trigger, _ webhooks.Push) (bool, error) {
	select {
	case <-ctx.Done():
	case <-time.After(p.wait):
	}
	p.matched <- ctx.Err()
	return false, nil
}

// webhookBodyServer serves all of Brine, with its middlewares, over TCP.
func webhookBodyServer(t *testing.T, timeout time.Duration) (s *Server, address string) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = backupTestRoot(t)
	cfg.WebhooksEnabled = true
	authn, _, _, err := auth.NewWithCredentials(auth.Config{User: "owner", Password: "synthetic-password"}, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testutil.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := webhooks.Provision(cfg.WebhooksDir()); err != nil {
		t.Fatal(err)
	}
	s = newServer(t, Deps{Config: cfg, Stacks: st, Auth: authn})
	s.webhooks.BodyTimeout = timeout
	srv := httptest.NewServer(s.router)
	t.Cleanup(srv.Close)
	return s, srv.Listener.Addr().String()
}

// deliver sends the headers of a delivery that declares length bytes, and body,
// which may be less, then waits for the answer.
func deliver(t *testing.T, address, id, headers, body string, length int) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST /hooks/"+id+" HTTP/1.1\r\nHost: brine.test\r\nContent-Type: application/json\r\n"+headers+"Content-Length: "+strconv.Itoa(length)+"\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal("no answer: ", err)
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(answer)
}

// A body that stops arriving is given up, in both webhook formats.
func TestWebhookBodyThatStopsArrivingIsGivenUp(t *testing.T) {
	s, address := webhookBodyServer(t, 200*time.Millisecond)
	for action, headers := range map[string]string{
		webhooks.ActionGitPush: "X-Hub-Signature-256: sha256=" + strings.Repeat("0", 64) + "\r\n",
		"plan":                 "",
	} {
		trigger, _, err := s.webhooks.SaveTrigger(t.Context(), webhooks.Trigger{Name: action, StackID: "demo", TargetID: "local", Action: action, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		code, answer := deliver(t, address, trigger.ID, headers, "{", 100)
		if code != http.StatusRequestTimeout || !strings.Contains(answer, "did not arrive in time") {
			t.Errorf("%s: %d %s", action, code, answer)
		}
	}
}

// Once the body has arrived, the deadline for it does not end the request.
func TestWebhookBodyDeadlineEndsWithTheBody(t *testing.T) {
	const timeout = 200 * time.Millisecond
	s, address := webhookBodyServer(t, timeout)
	target := &pushTarget{wait: 3 * timeout, matched: make(chan error, 1)}
	s.webhookDispatcher = target
	trigger, secret, err := s.webhooks.SaveTrigger(t.Context(), webhooks.Trigger{Name: "push", StackID: "demo", TargetID: "local", Action: webhooks.ActionGitPush, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"ref":"refs/heads/main","repository":{}}`
	headers := "X-GitHub-Event: push\r\nX-GitHub-Delivery: one\r\nX-Hub-Signature-256: sha256=" + webhooks.PushSignature([]byte(secret), []byte(body)) + "\r\n"
	code, answer := deliver(t, address, trigger.ID, headers, body, len(body))
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, answer)
	}
	if err := <-target.matched; err != nil {
		t.Fatal("the request was cut short: ", err)
	}
}
