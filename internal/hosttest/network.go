package hosttest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Network has registries answer for the test, by "scheme://host", so that one
// can have HTTPS. Any other address is silent.
func Network(t testing.TB, sites map[string]http.HandlerFunc) {
	before := remote.DefaultTransport
	remote.DefaultTransport = network(sites)
	t.Cleanup(func() { remote.DefaultTransport = before })
}

type network map[string]http.HandlerFunc

func (n network) RoundTrip(r *http.Request) (*http.Response, error) {
	site := n[r.URL.Scheme+"://"+r.URL.Host]
	if site == nil {
		return nil, errors.New("connection refused")
	}
	w := httptest.NewRecorder()
	site(w, r)
	answer := w.Result()
	answer.Request = r
	return answer, nil
}
