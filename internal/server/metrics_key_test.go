package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// No metrics key is made while /metrics is off: it would read nothing.
func TestNoMetricsKeyWhileMetricsAreOff(t *testing.T) {
	t.Parallel()
	s := auditServer(t)
	login := request(s, http.MethodPost, "/login", "user=admin&password=synthetic-password", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var cookie string
	for _, c := range login.Result().Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	page := request(s, http.MethodGet, "/settings/general", "", map[string]string{"Cookie": cookie}).Body.String()
	if !strings.Contains(page, `id="switch-metrics"`) || strings.Contains(page, "general-create-key") {
		t.Fatal("the page does not say how to turn /metrics on, or offers a key")
	}
	csrf := regexp.MustCompile(`name="csrf-token" content="([^"]+)"`).FindStringSubmatch(page)[1]
	w := request(s, http.MethodPost, "/settings/general", `{"action":"create_metrics_key","current_password":"synthetic-password"}`,
		map[string]string{"Cookie": cookie, "X-CSRF-Token": csrf, "Content-Type": "application/json"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Switch Prometheus metrics on") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
