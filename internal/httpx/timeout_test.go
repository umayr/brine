package httpx

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A handler that answers before or after the deadline keeps its answer and the
// server logs nothing about it; one that has not answered gets 504.
func TestTimeoutAnswersOnlyAnUnansweredRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    int
	}{
		"answered after the deadline": {func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			http.Error(w, "too slow", http.StatusConflict)
		}, http.StatusConflict},
		"answered in time": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("done"))
		}, http.StatusOK},
		"never answered": {func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}, http.StatusGatewayTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			server := httptest.NewUnstartedServer(Timeout(20 * time.Millisecond)(tc.handler))
			server.Config.ErrorLog = log.New(&logged, "", 0)
			server.Start()
			defer server.Close()
			resp, err := http.Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			server.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.want)
			}
			if logged.Len() != 0 {
				t.Errorf("the server logged: %s", logged.String())
			}
		})
	}
}

func TestTimeoutOff(t *testing.T) {
	h := Timeout(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Deadline(); ok {
			t.Error("a deadline was set")
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}
