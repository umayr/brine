package webhooks

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type pushRig struct {
	t       *testing.T
	s       *Service
	handler http.Handler
	finish  chan struct{}
	held    sync.WaitGroup
}

func newPushRig(t *testing.T) *pushRig {
	r := &pushRig{t: t, s: testService(t, 10), finish: make(chan struct{})}
	r.handler = r.s.Ingress(&deferredPush{})
	t.Cleanup(func() { close(r.finish); r.held.Wait() })
	return r
}

func (r *pushRig) trigger(stack string) (id, secret string) {
	r.t.Helper()
	trigger, secret, err := r.s.SaveTrigger(r.t.Context(), Trigger{Name: stack, StackID: stack, TargetID: "local", Action: ActionGitPush, Enabled: true})
	if err != nil {
		r.t.Fatal(err)
	}
	return trigger.ID, secret
}

func pushRequest(id, secret, signed string, body io.Reader) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/hooks/"+id, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", "one")
	req.Header.Set("X-Hub-Signature-256", "sha256="+PushSignature([]byte(secret), []byte(signed)))
	return req
}

func (r *pushRig) send(id, secret, signed, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.handler.ServeHTTP(w, pushRequest(id, secret, signed, strings.NewReader(body)))
	return w
}

// heldBody says when it is first read, and ends only when told to.
type heldBody struct {
	reading func()
	finish  <-chan struct{}
}

func (b heldBody) Read([]byte) (int, error) {
	b.reading()
	<-b.finish
	return 0, io.EOF
}

// hold starts a delivery whose body does not end before the test does, and
// returns once it is being read.
func (r *pushRig) hold(id, secret string) {
	r.t.Helper()
	reading, answered := make(chan struct{}), make(chan int, 1)
	body := heldBody{sync.OnceFunc(func() { close(reading) }), r.finish}
	req := pushRequest(id, secret, "", body)
	r.held.Go(func() {
		w := httptest.NewRecorder()
		r.handler.ServeHTTP(w, req)
		answered <- w.Code
	})
	select {
	case <-reading:
	case code := <-answered:
		r.t.Fatalf("answered %d, want its body read", code)
	case <-time.After(3 * time.Second):
		r.t.Fatal("body not read")
	}
}

func (r *pushRig) busy(id, secret string) {
	r.t.Helper()
	w := r.send(id, secret, "{}", "{}")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "10" {
		r.t.Fatalf("%d %s, want 429", w.Code, w.Body)
	}
}

const pushBody = `{"ref":"refs/heads/main","repository":{}}`

func TestSlowPushesOfOneTriggerLeaveOthersRoom(t *testing.T) {
	t.Parallel()
	r := newPushRig(t)
	slow, slowSecret := r.trigger("slow")
	other, otherSecret := r.trigger("other")
	r.hold(slow, slowSecret)
	r.hold(slow, slowSecret)
	r.busy(slow, slowSecret)
	if w := r.send(other, otherSecret, pushBody, pushBody); w.Code != http.StatusAccepted {
		t.Fatalf("other trigger: %d %s", w.Code, w.Body)
	}
}

func TestPushBodiesReadAtOnceAreBoundedOverAllTriggers(t *testing.T) {
	t.Parallel()
	r := newPushRig(t)
	for _, stack := range []string{"a", "b", "c", "d"} {
		id, secret := r.trigger(stack)
		r.hold(id, secret)
		r.hold(id, secret)
	}
	r.busy(r.trigger("e"))
}

func TestPushPlaceIsFreedOnEveryWayOut(t *testing.T) {
	t.Parallel()
	r := newPushRig(t)
	r.s.BodyTimeout = 200 * time.Millisecond
	id, secret := r.trigger("demo")
	srv := httptest.NewServer(r.handler)
	t.Cleanup(srv.Close)
	for range maxTriggerReads {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, err = io.WriteString(conn, "POST /hooks/"+id+" HTTP/1.1\r\nHost: brine.test\r\nContent-Type: application/json\r\nX-Hub-Signature-256: sha256="+PushSignature([]byte(secret), nil)+"\r\nContent-Length: 100\r\n\r\n{")
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal("no answer to a body that stopped: ", err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusRequestTimeout {
			t.Fatal("body that stopped: ", res.StatusCode)
		}
		if w := r.send(id, secret, "", strings.Repeat(" ", maxPushBody+1)); w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized: %d %s", w.Code, w.Body)
		}
		if w := r.send(id, secret, "something else", pushBody); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrongly signed: %d %s", w.Code, w.Body)
		}
	}
	for range maxTriggerReads {
		r.hold(id, secret)
	}
}
