package auth

// Sign-in through an OpenID Connect provider: the code flow with PKCE, state and
// nonce. The provider is set by flags only, so that a stolen session cannot add
// one. The local owner's password always works, whatever the provider does.

import (
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	ssoStartPath    = "/login/oidc"
	ssoCallbackPath = "/login/oidc/callback"

	// flowCookie binds a sign-in that was started to the browser that started it.
	flowCookie = "brine_sso"
	flowLife   = 10 * time.Minute
	// maxFlows bounds the sign-ins that are under way. When they are all taken,
	// a network with more than maxFlowsPerNetwork gives up its own first.
	maxFlows           = 1000
	maxFlowsPerNetwork = 5
	// maxNext bounds the page each of them remembers to go back to.
	maxNext = 2048

	// What the provider answers is bounded in size and in time.
	maxProviderBytes = 1 << 20
	providerTimeout  = 10 * time.Second
	maxSecretBytes   = 4 << 10
)

// signingAlgorithms are those an ID token may be signed with: only ones that the
// client secret and the provider's public keys cannot forge.
var signingAlgorithms = []string{
	oidc.RS256, oidc.RS384, oidc.RS512, oidc.PS256, oidc.PS384, oidc.PS512,
	oidc.ES256, oidc.ES384, oidc.ES512, oidc.EdDSA,
}

// OIDCConfig is the provider as the flags name it.
type OIDCConfig struct {
	PublicURL, Issuer, ClientID, ClientSecretFile string
	OwnerGroup, DeployerGroup, ViewerGroup        string
	GroupsClaim                                   string
}

// Set reports whether any of it was given besides the public address, which
// Brine uses without a provider too.
func (c OIDCConfig) Set() bool {
	c.PublicURL = ""
	return c != (OIDCConfig{})
}

type provider struct {
	cfg              OIDCConfig
	issuer, redirect string
	secret           string
	client           *http.Client

	mu      sync.Mutex
	found   *oidc.Provider
	looking *discovery // under way, or nil
	flows   map[[sha256.Size]byte]*list.Element
	order   *list.List // of *flow, oldest first
}

// discovery is one reading of the provider's configuration, shared by everyone
// who asks while it is under way.
type discovery struct {
	done  chan struct{}
	found *oidc.Provider
	err   error
}

// flow is a sign-in under way. It is used once.
type flow struct {
	key                          [sha256.Size]byte
	state, nonce, verifier, next string
	from                         string // network
	expires                      time.Time
}

// network is what one sender can be taken to have: an IPv4 address, or an IPv6
// /64.
func network(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Unmap().Is4() {
		return ip
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return prefix.String()
}

func (p *provider) groups() bool {
	return p.cfg.OwnerGroup != "" || p.cfg.DeployerGroup != "" || p.cfg.ViewerGroup != ""
}

// granted is the highest role the groups give, or 0.
func (p *provider) granted(groups []string) Role {
	for _, g := range []struct {
		name string
		role Role
	}{{p.cfg.OwnerGroup, RoleOwner}, {p.cfg.DeployerGroup, RoleDeployer}, {p.cfg.ViewerGroup, RoleViewer}} {
		if g.name != "" && slices.Contains(groups, g.name) {
			return g.role
		}
	}
	return 0
}

func loopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

// webAddress reads an address that must be HTTPS, or HTTP on loopback.
func webAddress(flag, text string) (*url.URL, error) {
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname()))) {
		return nil, fmt.Errorf("%s needs an https address (http only for loopback) without a query", flag)
	}
	return u, nil
}

// readClientSecret reads the client secret from a private file of the account
// Brine runs as. Its value is never part of an error.
func readClientSecret(path string) (string, error) {
	refused := func(why string) (string, error) {
		return "", fmt.Errorf("--oidc-client-secret-file %s %s", path, why)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return refused("cannot be opened (it must exist and not be a symlink)")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return refused("must be a regular file")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm()&0077 != 0 || !ok || int(st.Uid) != os.Geteuid() || !credentialACLSafe(int(f.Fd())) {
		return refused("must be owned by the user Brine runs as, with no access for others (mode 0600 or 0400)")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil || len(raw) > maxSecretBytes {
		return refused("cannot be read or is too large")
	}
	secret := strings.TrimRight(string(raw), "\r\n")
	if secret == "" || strings.ContainsAny(secret, "\r\n\x00") {
		return refused("must hold the secret on one line")
	}
	return secret, nil
}

// bounded keeps every request to the provider on HTTPS and every answer small.
type bounded struct {
	base      http.RoundTripper
	plainHTTP bool // the issuer itself is http on loopback
}

func (b bounded) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" && !(b.plainHTTP && r.URL.Scheme == "http" && loopbackHost(r.URL.Hostname())) {
		return nil, errors.New("the provider's address is not https")
	}
	resp, err := b.base.RoundTrip(r)
	if err == nil {
		resp.Body = http.MaxBytesReader(nil, resp.Body, maxProviderBytes)
	}
	return resp, err
}

// SetPublicURL is startup-only: it says which address people open Brine at.
func (a *Authenticator) SetPublicURL(address string) error {
	public, err := webAddress("--public-url", address)
	if err != nil {
		return err
	}
	if public.Path != "" && public.Path != "/" {
		return errors.New("--public-url is Brine's address without a path")
	}
	a.public = public
	return nil
}

// EnableOIDC is startup-only: it turns on sign-in through cfg's provider. The
// provider is not asked anything until someone signs in, so that Brine starts
// without it.
func (a *Authenticator) EnableOIDC(cfg OIDCConfig) error {
	if !a.Enabled() {
		return errors.New("sign-in through a provider needs authentication; remove --no-auth")
	}
	if cfg.PublicURL == "" || cfg.Issuer == "" || cfg.ClientID == "" || cfg.ClientSecretFile == "" {
		return errors.New("sign-in through a provider needs --public-url, --oidc-issuer, --oidc-client-id and --oidc-client-secret-file")
	}
	if err := a.SetPublicURL(cfg.PublicURL); err != nil {
		return err
	}
	issuer, err := webAddress("--oidc-issuer", cfg.Issuer)
	if err != nil {
		return err
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	secret, err := readClientSecret(cfg.ClientSecretFile)
	if err != nil {
		return err
	}
	p := &provider{
		cfg: cfg,
		// As given: the provider must name itself with exactly this.
		issuer:   cfg.Issuer,
		redirect: a.public.Scheme + "://" + a.public.Host + ssoCallbackPath,
		secret:   secret,
		flows:    map[[sha256.Size]byte]*list.Element{},
		order:    list.New(),
	}
	p.client = &http.Client{
		Timeout:   providerTimeout,
		Transport: bounded{base: http.DefaultTransport.(*http.Transport).Clone(), plainHTTP: issuer.Scheme == "http"},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 3 || r.URL.Host != via[0].URL.Host {
				return errors.New("the provider redirected elsewhere")
			}
			return nil
		},
	}
	a.oidc = p
	return nil
}

// OIDCEnabled reports whether people can sign in through a provider.
func (a *Authenticator) OIDCEnabled() bool { return a != nil && a.oidc != nil }

// ProviderGroups reports whether the provider's groups give the roles.
func (a *Authenticator) ProviderGroups() bool { return a.OIDCEnabled() && a.oidc.groups() }

func (a *Authenticator) isProviderPath(path string) bool {
	return a.oidc != nil && (path == ssoStartPath || path == ssoCallbackPath)
}

// ssoMessage is what the sign-in page says for the outcome named in its address.
func ssoMessage(code string) (failure, notice string) {
	switch code {
	case "failed":
		return "Sign-in with the provider did not work. Brine's log says why.", ""
	case "nogroup":
		return "You are signed in at the provider, but in no group that may use Brine. Ask its owner.", ""
	case "unreachable":
		return "The sign-in provider cannot be reached. Try again later.", ""
	case "waiting":
		return "", "You are signed up. An owner has to give you a role before you can sign in."
	case "out":
		return "", "Signed out of Brine. You may still be signed in at the provider."
	}
	return "", ""
}

// discover reads the provider's configuration once. While a reading is under way
// others wait for its answer, so a slow provider costs each of them one wait at
// most and nobody a queue of them.
func (p *provider) discover(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	if found := p.found; found != nil {
		p.mu.Unlock()
		return found, nil
	}
	d := p.looking
	if d == nil {
		d = &discovery{done: make(chan struct{})}
		p.looking = d
		go func() {
			// The context is kept for fetching keys later, so it is not a request's.
			d.found, d.err = oidc.NewProvider(oidc.ClientContext(context.Background(), p.client), p.issuer)
			p.mu.Lock()
			p.found, p.looking = d.found, nil
			p.mu.Unlock()
			close(d.done)
		}()
	}
	p.mu.Unlock()
	select {
	case <-d.done:
		return d.found, d.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *provider) oauth(found *oidc.Provider) *oauth2.Config {
	scopes := []string{oidc.ScopeOpenID, "profile", "email"}
	// Some providers refuse a scope they do not have, so groups is asked for
	// only where it is offered.
	var offered struct {
		Scopes []string `json:"scopes_supported"`
	}
	if p.groups() && found.Claims(&offered) == nil && slices.Contains(offered.Scopes, "groups") {
		scopes = append(scopes, "groups")
	}
	return &oauth2.Config{ClientID: p.cfg.ClientID, ClientSecret: p.secret, Endpoint: found.Endpoint(), RedirectURL: p.redirect, Scopes: scopes}
}

func (p *provider) keep(cookie string, f *flow) {
	f.key = sha256.Sum256([]byte(cookie))
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.order.Len() >= maxFlows {
		held := map[string]int{f.from: 1}
		for e := p.order.Front(); e != nil; e = e.Next() {
			held[e.Value.(*flow).from]++
		}
		out := p.order.Front()
		for e := out; e != nil; e = e.Next() {
			if held[e.Value.(*flow).from] > maxFlowsPerNetwork {
				out = e
				break
			}
		}
		delete(p.flows, p.order.Remove(out).(*flow).key)
	}
	p.flows[f.key] = p.order.PushBack(f)
}

// take removes and returns the sign-in a cookie names, so that it is used once.
func (p *provider) take(cookie string) *flow {
	key := sha256.Sum256([]byte(cookie))
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.flows[key]
	if !ok {
		return nil
	}
	delete(p.flows, key)
	return p.order.Remove(at).(*flow)
}

func (p *provider) flowCookie(value string, secure bool, maxAge int) *http.Cookie {
	return &http.Cookie{Name: flowCookie, Value: value, Path: ssoStartPath, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: maxAge}
}

// HandleSSOStart sends the browser to the provider.
func (a *Authenticator) HandleSSOStart(w http.ResponseWriter, r *http.Request) {
	p := a.oidc
	if p == nil || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// A link on another site would replace whoever is signed in here without a
	// click, so it gets the sign-in page.
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Its own budget, so that it cannot use up the password's.
	if !a.allowStart(clientIP(r)) {
		http.Error(w, "too many login attempts, try again later", http.StatusTooManyRequests)
		return
	}
	found, err := p.discover(r.Context())
	if err != nil {
		log.Printf("sign-in through the provider: it cannot be reached: %q", clip(err.Error()))
		http.Redirect(w, r, "/login?sso=unreachable", http.StatusSeeOther)
		return
	}
	var random [3]string
	for i := range random {
		if random[i], err = randomSecret(32); err != nil {
			http.Error(w, "could not start sign-in", http.StatusInternalServerError)
			return
		}
	}
	next := safeNext(r.URL.Query().Get("next"))
	if len(next) > maxNext {
		next = "/"
	}
	cookie, f := random[0], &flow{state: random[1], nonce: random[2], verifier: oauth2.GenerateVerifier(), next: next, from: network(clientIP(r)), expires: a.now().Add(flowLife)}
	p.keep(cookie, f)
	http.SetCookie(w, p.flowCookie(cookie, a.secureCookies(), int(flowLife/time.Second)))
	options := []oauth2.AuthCodeOption{oidc.Nonce(f.nonce), oauth2.S256ChallengeOption(f.verifier)}
	// "Sign in again" asks the provider for the person, not only for its own
	// memory of them. Whether it did is told by auth_time alone. max_age is not
	// 0: Authelia checks it again after taking the password, finds the answer
	// already too old and never returns.
	if r.URL.Query().Get("again") != "" {
		options = append(options, oauth2.SetAuthURLParam("max_age", "60"), oauth2.SetAuthURLParam("prompt", "login"))
	}
	http.Redirect(w, r, p.oauth(found).AuthCodeURL(f.state, options...), http.StatusSeeOther)
}

func clip(text string) string {
	if len(text) > 300 {
		return text[:300]
	}
	return text
}

// errorCode is the provider's name for a failure, if it looks like one.
func errorCode(code string) string {
	if code == "" || len(code) > 64 || strings.ContainsFunc(code, func(c rune) bool { return c != '_' && (c < 'a' || c > 'z') }) {
		return "an unnamed error"
	}
	return code
}

// HandleSSOCallback is where the provider sends the browser back. Every outcome
// ends at a clean address; a failure says one sentence to the browser and why to
// the log and the audit log, without tokens or codes.
func (a *Authenticator) HandleSSOCallback(w http.ResponseWriter, r *http.Request) {
	p := a.oidc
	if p == nil || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	var pending *flow
	if cookie, err := r.Cookie(flowCookie); err == nil {
		pending = p.take(cookie.Value)
	}
	// Anyone can send a callback that no sign-in waits for, so those are counted.
	if pending == nil && !a.allowStart(clientIP(r)) {
		http.Error(w, "too many login attempts, try again later", http.StatusTooManyRequests)
		return
	}
	http.SetCookie(w, p.flowCookie("", a.secureCookies(), -1))

	outcome := func(page, handle, reason string) {
		if handle != "" {
			noteIdentity(r.Context(), "login", handle)
		}
		noteRefusal(r.Context())
		noteReason(r.Context(), reason)
		log.Printf("sign-in through the provider refused: %q", reason)
		http.Redirect(w, r, "/login?sso="+page, http.StatusSeeOther)
	}

	if pending == nil {
		outcome("failed", "", "no sign-in was waiting: cookie missing, from another browser or already used")
		return
	}
	who, granted, err := a.verifyCallback(r, p, pending)
	if err != nil {
		outcome("failed", "", err.Error())
		return
	}
	id, handle, err := a.signInPerson(who, p.groups(), granted)
	if err != nil {
		page := "failed"
		switch {
		case errors.Is(err, refusedWaiting):
			page = "waiting"
		case errors.Is(err, refusedNoGroup):
			page = "nogroup"
		}
		outcome(page, handle, err.Error())
		return
	}
	// The browser's earlier session does not carry over.
	if old, err := r.Cookie(SessionCookie); err == nil {
		a.mu.Lock()
		if sess := a.sessions[old.Value]; sess != nil {
			a.endLocked(old.Value, sess)
		}
		a.mu.Unlock()
	}
	noteIdentity(r.Context(), "login", handle)
	noteRole(r.Context(), a.roleOfSession(id))
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: id, Path: "/", HttpOnly: true, Secure: a.secureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: int(a.ttl / time.Second)})
	http.Redirect(w, r, pending.next, http.StatusSeeOther)
}

// roleOfSession is the role the session id signs in as, or 0.
func (a *Authenticator) roleOfSession(id string) Role {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sess := a.sessions[id]; sess != nil {
		return sess.role
	}
	return 0
}

// verifyCallback checks the provider's answer and says who it names and what
// their groups grant. Its errors are safe to log.
func (a *Authenticator) verifyCallback(r *http.Request, p *provider, pending *flow) (identity, Role, error) {
	fail := func(format string, args ...any) (identity, Role, error) {
		return identity{}, 0, errors.New(clip(fmt.Sprintf(format, args...)))
	}
	q := r.URL.Query()
	if !a.now().Before(pending.expires) {
		return fail("the sign-in took too long")
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(pending.state)) != 1 {
		return fail("state does not match")
	}
	if iss, sent := q["iss"]; sent && (len(iss) != 1 || iss[0] != p.issuer) {
		return fail("the answer names another issuer")
	}
	if q.Has("error") {
		return fail("the provider answered %s", errorCode(q.Get("error")))
	}
	code := q.Get("code")
	if code == "" {
		return fail("the provider sent no code")
	}
	found, err := p.discover(r.Context())
	if err != nil {
		return fail("the provider cannot be reached")
	}
	ctx := oidc.ClientContext(r.Context(), p.client)
	token, err := p.oauth(found).Exchange(ctx, code, oauth2.VerifierOption(pending.verifier))
	if err != nil {
		// Only the error's name: the answer may repeat what was sent.
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) {
			return fail("the provider did not exchange the code: %s", errorCode(refused.ErrorCode))
		}
		return fail("the provider did not exchange the code")
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return fail("the provider sent no ID token")
	}
	verified, err := found.Verifier(&oidc.Config{ClientID: p.cfg.ClientID, SupportedSigningAlgs: signingAlgorithms, Now: a.now}).Verify(ctx, raw)
	if err != nil {
		return fail("ID token refused: %v", err)
	}
	if subtle.ConstantTimeCompare([]byte(verified.Nonce), []byte(pending.nonce)) != 1 {
		return fail("ID token refused: nonce does not match")
	}
	var claims map[string]json.RawMessage
	if verified.Claims(&claims) != nil {
		return fail("ID token refused: unreadable claims")
	}
	text := func(name string) (value string) {
		_ = json.Unmarshal(claims[name], &value)
		return value
	}
	// An ID token made for several clients must say it was made for this one.
	if _, sent := claims["azp"]; (sent || len(verified.Audience) > 1) && text("azp") != p.cfg.ClientID {
		return fail("ID token refused: authorized party is another client")
	}
	if verified.Subject == "" || len(verified.Subject) > maxSubject {
		return fail("ID token refused: no usable subject")
	}

	// Some providers leave claims out of the ID token and give them here.
	missingGroups := p.groups() && claims[p.cfg.GroupsClaim] == nil
	// When the person last proved who they are: the ID token's word only.
	var authed time.Time
	var seconds float64
	if json.Unmarshal(claims["auth_time"], &seconds) == nil && seconds > 0 {
		authed = time.Unix(int64(seconds), 0)
	}
	// Whether an address was checked is only said of the address beside it.
	if text("email") == "" {
		delete(claims, "email")
		delete(claims, "email_verified")
	}
	if missingGroups || text("preferred_username") == "" || text("email") == "" {
		info, err := found.UserInfo(ctx, oauth2.StaticTokenSource(token))
		switch {
		case err != nil && missingGroups:
			// The error may carry the provider's answer.
			return fail("UserInfo could not be read")
		case err != nil:
		case info.Subject != verified.Subject:
			return fail("UserInfo is about another subject")
		default:
			var more map[string]json.RawMessage
			if info.Claims(&more) != nil {
				return fail("UserInfo could not be read")
			}
			for name, value := range more {
				if claims[name] == nil {
					claims[name] = value
				}
			}
		}
	}
	who := identity{issuer: p.issuer, subject: verified.Subject, preferred: text("preferred_username"), name: text("name"), email: text("email"), authed: authed}
	_ = json.Unmarshal(claims["email_verified"], &who.verified)
	if !p.groups() {
		return who, 0, nil
	}
	sent := claims[p.cfg.GroupsClaim]
	if sent == nil {
		return fail("no %s claim", p.cfg.GroupsClaim)
	}
	var list []any
	if json.Unmarshal(sent, &list) != nil || list == nil {
		return fail("the %s claim is not a list of names", p.cfg.GroupsClaim)
	}
	groups := make([]string, len(list))
	for i, one := range list {
		name, ok := one.(string)
		if !ok {
			return fail("the %s claim is not a list of names", p.cfg.GroupsClaim)
		}
		groups[i] = name
	}
	return who, p.granted(groups), nil
}
