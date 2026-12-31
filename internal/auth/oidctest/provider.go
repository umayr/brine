// Package oidctest is an OpenID Connect provider for tests and the fixture
// program.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// The one client the provider knows.
const (
	ClientID     = "brine-test"
	ClientSecret = "synthetic-client-secret-0123456789"
)

// T is what the provider needs of a test. The fixture program, which is none,
// gives its own.
type T interface {
	Helper()
	Cleanup(func())
	Error(...any)
	Fatal(...any)
	Fatalf(string, ...any)
}

// Provider is an OpenID Connect provider in a test. Its knobs each make
// one thing wrong.
type Provider struct {
	t      T
	server *httptest.Server
	// URL is its issuer.
	URL string

	Mu    sync.Mutex
	Key   *rsa.PrivateKey
	KID   string
	Codes map[string]url.Values // the authorize request behind each code
	n     int

	// Claims changes the ID token's; UserInfo is what UserInfo answers. Sign
	// signs the ID token another way; KeysDown stops the keys being fetched and
	// TokenBody answers the token request instead.
	Claims    func(map[string]any)
	UserInfo  map[string]any
	Sign      func(payload []byte) string
	KeysDown  bool
	TokenBody func(w http.ResponseWriter, r *http.Request) bool
	// Secrets is everything issued, none of which may reach a log.
	Secrets []string
}

// Close takes the provider down.
func (p *Provider) Close() { p.server.Close() }

// New starts a provider that knows one client and one person, alice, in the
// group "owners".
func New(t T) *Provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{t: t, Key: key, KID: "k1", Codes: map[string]url.Values{}, Secrets: []string{ClientSecret}}
	p.UserInfo = map[string]any{"sub": "u-1", "preferred_username": "alice", "name": "Alice Example", "groups": []string{"owners"}}
	p.server = httptest.NewServer(http.HandlerFunc(p.serve))
	p.URL = p.server.URL
	t.Cleanup(p.server.Close)
	return p
}

func (p *Provider) Signed(key *rsa.PrivateKey, kid string, payload []byte) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: kid}}, nil)
	if err != nil {
		p.t.Error(err)
		return ""
	}
	object, err := signer.Sign(payload)
	if err != nil {
		p.t.Error(err)
		return ""
	}
	text, _ := object.CompactSerialize()
	return text
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	base := p.URL
	send := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		send(map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"jwks_uri": base + "/keys", "userinfo_endpoint": base + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256", "HS256", "none"},
			"scopes_supported":                      []string{"openid", "profile", "email", "groups"},
		})
	case "/keys":
		if p.KeysDown {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		send(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.Key.PublicKey, KeyID: p.KID, Algorithm: "RS256", Use: "sig"}}})
	case "/authorize":
		// A browser that came here signs in at once, as the one Claims and
		// UserInfo name. Tests call Authorize instead.
		to, err := url.Parse(r.URL.Query().Get("redirect_uri"))
		if err != nil || to.Hostname() != "127.0.0.1" {
			http.Error(w, "bad redirect_uri", http.StatusBadRequest)
			return
		}
		to.RawQuery = p.code(r.URL.Query()).Encode()
		http.Redirect(w, r, to.String(), http.StatusSeeOther)
	case "/userinfo":
		send(p.UserInfo)
	case "/token":
		if p.TokenBody != nil && p.TokenBody(w, r) {
			return
		}
		_ = r.ParseForm()
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		asked := p.Codes[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if id != ClientID || secret != ClientSecret || asked == nil || asked.Get("code_challenge_method") != "S256" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != asked.Get("code_challenge") || r.PostForm.Get("redirect_uri") != asked.Get("redirect_uri") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			// A careless provider repeats what it was sent.
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "bad " + r.PostForm.Get("code")})
			return
		}
		delete(p.Codes, r.PostForm.Get("code"))
		claims := map[string]any{"iss": base, "sub": "u-1", "aud": ClientID, "nonce": asked.Get("nonce"), "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		// The person is taken to have just signed in here; Claims says otherwise.
		claims["auth_time"] = time.Now().Unix()
		if p.Claims != nil {
			p.Claims(claims)
		}
		payload, _ := json.Marshal(claims)
		var idToken string
		if p.Sign != nil {
			idToken = p.Sign(payload)
		} else {
			idToken = p.Signed(p.Key, p.KID, payload)
		}
		access := "synthetic-access-token-" + r.PostForm.Get("code")
		p.Secrets = append(p.Secrets, access, idToken, r.PostForm.Get("code_verifier"))
		send(map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600, "id_token": idToken})
	default:
		http.NotFound(w, r)
	}
}

// authorize is the person signing in at the provider: it takes where Brine sent
// the browser and answers where the provider sends it back.
func (p *Provider) Authorize(location string) url.Values {
	p.t.Helper()
	u, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, p.URL+"/authorize?") {
		p.t.Fatalf("Brine sent the browser to %q", location)
	}
	p.Mu.Lock()
	defer p.Mu.Unlock()
	return p.code(u.Query())
}

// code issues a code for what was asked. The caller holds p.Mu.
func (p *Provider) code(asked url.Values) url.Values {
	p.n++
	code := "synthetic-code-" + string(rune('a'+p.n%26)) + "-" + asked.Get("state")[:min(8, len(asked.Get("state")))]
	p.Codes[code] = asked
	p.Secrets = append(p.Secrets, code)
	return url.Values{"code": {code}, "state": {asked.Get("state")}}
}
