package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLoginRejectsCrossSiteSubmission(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	post := func(fetchSite string) *http.Response {
		form := url.Values{"user": {"admin"}, "password": {"secret"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		rec := httptest.NewRecorder()
		a.HandleLogin(rec, req)
		return rec.Result()
	}

	for i := 0; i < maxAttempts+1; i++ {
		res := post("Cross-Site")
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-site attempt %d status = %d, want 403", i, res.StatusCode)
		}
		if len(res.Cookies()) != 0 {
			t.Fatalf("cross-site attempt %d set cookies %v", i, res.Cookies())
		}
	}

	// Rejected submissions must not spend the client's attempt budget.
	for _, site := range []string{"same-origin", "none", ""} {
		res := post(site)
		if res.StatusCode != http.StatusSeeOther && res.StatusCode != http.StatusFound {
			t.Fatalf("Sec-Fetch-Site %q status = %d, want redirect", site, res.StatusCode)
		}
		if len(res.Cookies()) == 0 {
			t.Fatalf("Sec-Fetch-Site %q set no session cookie", site)
		}
	}
}
