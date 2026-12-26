package auth

// What accounts, personal tokens and sign-in through a provider hold against.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func noGroups(c *OIDCConfig) { c.OwnerGroup, c.DeployerGroup, c.ViewerGroup = "", "", "" }

func (rig *ssoRig) as(sub, preferred, name, email string, groups ...string) {
	rig.p.Claims = func(c map[string]any) { c["sub"] = sub }
	info := map[string]any{"sub": sub, "preferred_username": preferred, "name": name, "email": email}
	if groups != nil {
		info["groups"] = groups
	}
	rig.p.UserInfo = info
}

func (rig *ssoRig) browserAt(ip string) *browser {
	b := rig.browser()
	b.ip = ip
	return b
}

// A session is as fresh as the person's own last proof at the provider
// (auth_time), not as the provider's last answer: a provider still signed in
// answers without the person.
func TestFreshSignInGoesByAuthTime(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	b.signIn() // alice, an owner by group
	if _, err := rig.token(b, "", "just-signed-in", RoleViewer); err != nil {
		t.Fatal("a person who just signed in was asked for a password:", err)
	}
	asked := func(path string) url.Values {
		u, _ := url.Parse(b.get(path).Header().Get("Location"))
		return u.Query()
	}
	if q := asked(ssoStartPath); q.Has("prompt") || q.Has("max_age") {
		t.Error("an ordinary sign-in asks for the person again:", q)
	}
	if q := asked(ssoStartPath + "?again=1"); q.Get("prompt") != "login" || q.Get("max_age") != "60" {
		t.Error("Sign in again does not ask for the person:", q)
	}
	for name, claim := range map[string]func(map[string]any){
		"authenticated two hours ago": func(c map[string]any) { c["auth_time"] = time.Now().Add(-2 * time.Hour).Unix() },
		"no auth_time":                func(c map[string]any) { delete(c, "auth_time") },
		"auth_time in the future":     func(c map[string]any) { c["auth_time"] = time.Now().Add(time.Hour).Unix() },
		"auth_time that is no number": func(c map[string]any) { c["auth_time"] = "now" },
	} {
		rig.p.Claims = claim
		if w := b.finish(rig.p.Authorize(b.get(ssoStartPath + "?again=1").Header().Get("Location"))); w.Header().Get("Location") != "/" {
			t.Fatal(name, w.Header().Get("Location"), rig.log.String())
		}
		if _, err := rig.token(b, "", "silent", RoleOwner); !errors.Is(err, ErrSignInAgain) {
			t.Errorf("%s: made an owner token without a password: %v", name, err)
		}
	}
	if _, err := rig.token(b, rig.password, "with-password", RoleOwner); err != nil {
		t.Error("the owner password does not stand in:", err)
	}
}

// Without group flags the owner gives roles from what People shows, so it shows
// what a stranger cannot choose to be another person's.
func TestPeopleShowsWhatTellsTwoPersonsApart(t *testing.T) {
	rig := newSSORig(t, noGroups)
	rig.as("sub-mallory", "alice", "Alice Example", "alice@evil.example")
	rig.p.UserInfo["email_verified"] = false
	rig.browserAt("192.0.2.31").signIn()
	rig.as("sub-alice", "alice", "Alice Example", "alice@corp.example")
	rig.p.UserInfo["email_verified"] = true
	rig.browserAt("192.0.2.32").signIn()
	people, err := rig.a.People()
	if err != nil || len(people) != 2 {
		t.Fatal(people, err)
	}
	for i, want := range []Person{{Subject: "sub-mallory", Email: "alice@evil.example"}, {Subject: "sub-alice", Email: "alice@corp.example", Verified: true}} {
		if got := people[i]; got.Subject != want.Subject || got.Email != want.Email || got.Verified != want.Verified {
			t.Errorf("person %d: %+v, want %+v", i, got, want)
		}
	}
}

// Fifty strangers fill the waiting list. The owner sees it coming and clears it
// in one act, which leaves those who have a role.
func TestAWaitingListFullOfStrangersIsClearedAtOnce(t *testing.T) {
	rig := newSSORig(t, noGroups)
	owner := rig.browserAt("192.0.2.30")
	owner.do(passwordLogin(rig.owner, rig.password))
	arrive := func(i int) {
		rig.as(fmt.Sprintf("stranger-%d", i), fmt.Sprintf("s%d", i), "", "")
		rig.browserAt(fmt.Sprintf("198.51.100.%d", i+1)).signIn()
	}
	act := func(handle string, action PersonAction, role Role) error {
		err := errors.New("not run")
		owner.run(http.MethodPost, "/settings/people/x", func(r *http.Request) {
			r.PostForm = url.Values{"subject": {strings.Replace(handle, "sso:s", "stranger-", 1)}}
			err = rig.a.ChangePerson(r, handle, action, role, "")
		})
		return err
	}
	arrive(0)
	if err := act("sso:s0", GiveRole, RoleViewer); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maxWaiting; i++ {
		if _, low := rig.a.ListRoom(); low != (i > maxWaiting-lowRoom) {
			t.Fatalf("with %d waiting, nearly full is %v", i-1, low)
		}
		arrive(i)
	}
	if free, low := rig.a.ListRoom(); free != 0 || !low {
		t.Fatal(free, low)
	}
	if err := act("", RemoveAllWaiting, 0); err != nil {
		t.Fatal(err)
	}
	people, err := rig.a.People()
	if err != nil || len(people) != 1 || people[0].Handle != "sso:s0" {
		t.Fatal(people, err)
	}
	rig.as("sub-newhire", "newhire", "New Hire", "")
	if got := rig.browserAt("192.0.2.40").signIn().Header().Get("Location"); got != "/login?sso=waiting" {
		t.Error("a new person gets", got)
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// A person who lost
// their groups is dropped after 30 days when anyone new signs in, and the next
// person with that username does not get their handle, which the audit log
// holds for the first one's deploys. The first person, back again, does: a plan
// they made is still theirs.
func TestAHandleIsNeverAnothersAndComesBackToItsOwn(t *testing.T) {
	rig := newSSORig(t)
	offset := time.Duration(0)
	rig.a.now = func() time.Time { return time.Now().Add(offset) }

	rig.as("sub-bob", "bob", "Bob", "", "deployers")
	bob := rig.browserAt("192.0.2.50")
	bob.signIn()
	var first string
	bob.run(http.MethodGet, "/", func(r *http.Request) { first = rig.a.User(r) })
	if first != "sso:bob" {
		t.Fatal(first)
	}
	// Bob leaves the group, and tries once more.
	rig.as("sub-bob", "bob", "Bob", "", "staff")
	rig.browserAt("192.0.2.51").signIn()

	offset = 31 * 24 * time.Hour
	rig.as("sub-mallory", "bob", "Bob", "", "deployers")
	rig.p.Claims = func(c map[string]any) {
		c["sub"], c["iat"], c["exp"] = "sub-mallory", time.Now().Add(offset).Unix(), time.Now().Add(offset+time.Hour).Unix()
	}
	mallory := rig.browserAt("192.0.2.52")
	if w := mallory.signIn(); w.Header().Get("Location") != "/" {
		t.Fatal(w.Header().Get("Location"), lastLine(rig.log.String()))
	}
	var second string
	mallory.run(http.MethodGet, "/", func(r *http.Request) { second = rig.a.User(r) })
	if second == first {
		t.Errorf("another subject was given %q, the handle the audit log has for the first person", second)
	}
	rig.as("sub-bob", "robert", "Bob", "", "deployers")
	rig.p.Claims = func(c map[string]any) {
		c["sub"], c["iat"], c["exp"] = "sub-bob", time.Now().Add(offset).Unix(), time.Now().Add(offset+time.Hour).Unix()
	}
	back := rig.browserAt("192.0.2.53")
	back.signIn()
	var again string
	back.run(http.MethodGet, "/", func(r *http.Request) { again = rig.a.User(r) })
	if again != first {
		t.Errorf("the first person came back as %q, not %q", again, first)
	}
}

// One network with any number of addresses (an IPv6 /64) does not end the
// sign-ins others have under way.
func TestOneNetworkCannotEndOthersSignIns(t *testing.T) {
	rig := newSSORig(t)
	victim := rig.browserAt("192.0.2.60")
	answer := victim.begin("")
	for i := range maxFlows {
		rig.browserAt(fmt.Sprintf("[2001:db8::%x]", i+1)).get(ssoStartPath)
	}
	if w := victim.finish(answer); w.Header().Get("Location") != "/" {
		t.Errorf("after %d starts from other addresses the victim's sign-in ended at %q", maxFlows, w.Header().Get("Location"))
	}
}

// Behind a reverse proxy every request has the proxy's address. Guesses of a
// password are counted for the session or person that makes them, and with the
// proxy named, sign-ins are counted for the address it says.
func TestAnonymousGuessesDoNotSpendASessionsBudget(t *testing.T) {
	rig := newSSORig(t)
	const proxy = "10.0.0.2"
	owner := rig.browserAt(proxy)
	if w := owner.do(passwordLogin(rig.owner, rig.password)); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	for range maxAttempts {
		rig.browserAt(proxy).do(passwordLogin(rig.owner, "wrong"))
	}
	if _, err := rig.token(owner, rig.password, "mine", RoleViewer); err != nil {
		t.Errorf("after anonymous wrong passwords from its address, the signed-in owner: %v", err)
	}
	for range maxAttempts {
		rig.token(owner, "wrong", "guess", RoleViewer)
	}
	if _, err := rig.token(owner, rig.password, "after-guesses", RoleViewer); !errors.Is(err, ErrCredentialRate) {
		t.Error("guesses through a session are not limited:", err)
	}
}

func TestATrustedProxySaysWhoSignsIn(t *testing.T) {
	rig := newSSORig(t)
	proxy, err := ParseProxy("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	handler := TrustProxies([]netip.Prefix{proxy}, rig.router)
	login := func(peer, forwarded, password string) int {
		r := passwordLogin(rig.owner, password)
		r.RemoteAddr = peer + ":1"
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	for range maxAttempts {
		login("10.0.0.2", "203.0.113.9, 10.1.1.1", "wrong")
	}
	for name, c := range map[string]struct {
		peer, forwarded string
		want            int
	}{
		"the guesser": {"10.0.0.2", "203.0.113.9", http.StatusTooManyRequests},
		"the guesser, naming another on the left":  {"10.0.0.2", "198.51.100.7, 203.0.113.9", http.StatusTooManyRequests},
		"another through the proxy":                {"10.0.0.2", "198.51.100.7", http.StatusSeeOther},
		"a stranger naming the guesser is not it":  {"192.0.2.5", "203.0.113.9", http.StatusSeeOther},
		"a header that is no address is the proxy": {"10.0.0.3", "unknown", http.StatusSeeOther},
	} {
		if got := login(c.peer, c.forwarded, rig.password); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	for _, bad := range []string{"", "proxy.example", "10.0.0.0/33"} {
		if _, err := ParseProxy(bad); err == nil {
			t.Errorf("--trusted-proxy %q was accepted", bad)
		}
	}
}

func passwordLogin(user, password string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {user}, "password": {password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// Every limit by address counts an IPv6 /64 as one, and IPv4 written as IPv6 as
// IPv4: a home connection has a /64 to itself.
func TestOneIPv6NetworkIsOneAddress(t *testing.T) {
	rig := newSSORig(t)
	login := func(ip string) int {
		return rig.browserAt(ip).do(passwordLogin(rig.owner, "wrong")).Code
	}
	for i := range maxAttempts {
		if code := login(fmt.Sprintf("[2001:db8:7::%x]", i+1)); code != http.StatusUnauthorized {
			t.Fatal(i, code)
		}
		login("[::ffff:192.0.2.90]")
		rig.browserAt(fmt.Sprintf("[2001:db8:7::%x]", i+1)).get(ssoStartPath)
	}
	if code := login("[2001:db8:7:0:ffff::1]"); code != http.StatusTooManyRequests {
		t.Errorf("another address of the same /64: %d", code)
	}
	if code := login("192.0.2.90"); code != http.StatusTooManyRequests {
		t.Errorf("the same IPv4 address, written plainly: %d", code)
	}
	if code := rig.browserAt("[2001:db8:7::ffff]").get(ssoStartPath).Code; code != http.StatusTooManyRequests {
		t.Errorf("a provider sign-in from the same /64: %d", code)
	}
	if code := login("[2001:db8:7:1::1]"); code != http.StatusUnauthorized {
		t.Errorf("the next /64 pays for its neighbour: %d", code)
	}
}

// A start is a bodyless GET, so as many as the table holds cost nothing; they
// refuse nobody the password.
func TestSSOStartsCannotFillTheLimiterAgainstThePassword(t *testing.T) {
	rig := newSSORig(t)
	for i := range maxTracked {
		rig.browserAt(fmt.Sprintf("[2001:db8:1:%x::1]", i)).get(ssoStartPath)
	}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {rig.owner}, "password": {rig.password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := rig.browserAt("192.0.2.70").do(r); w.Code != http.StatusSeeOther {
		t.Errorf("after %d SSO starts from as many addresses, the owner's right password from a new address answers %d", maxTracked, w.Code)
	}
}

// With --public-url https Brine knows it is served over HTTPS and marks the
// SSO session cookie Secure. The password's session cookie is left without it
// unless --secure-cookies is also given, so the owner's session, the strongest
// one, goes out over plain HTTP if the browser ever asks that way.
func TestPasswordSessionCookieIsSecureWhenBrineIsHTTPS(t *testing.T) {
	rig := newSSORig(t, func(c *OIDCConfig) { c.PublicURL = "https://brine.example" })
	b := rig.browser()
	b.signIn()
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {rig.owner}, "password": {rig.password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := rig.browserAt("192.0.2.80").do(r)
	for _, c := range w.Result().Cookies() {
		if c.Name == SessionCookie && !c.Secure {
			t.Errorf("the password session cookie is not Secure though --public-url is https (the SSO one is)")
		}
	}
}

// A people.json changed while Brine runs is not written over, so nothing in it
// could be revoked: nothing it admits stays admitted.
func TestPeopleChangedOutsideStopBeingAdmitted(t *testing.T) {
	t.Parallel()
	rig := newPeopleRig(t)
	secret, err := rig.create("ci", RoleDeployer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tokens, _ := rig.tokens()
	path := filepath.Join(rig.dir, peopleFile)
	changed := rig.document() + "\n" // the same people and tokens
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	rig.serve(rig.request(http.MethodPost, "/settings/tokens/revoke"), func(r *http.Request) { err = rig.a.RevokeToken(r, tokens[0].ID) })
	if !errors.Is(err, ErrTokensUnavailable) {
		t.Error("revoke:", err)
	}
	if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
		t.Error("the token is still admitted:", code)
	}
	if rig.document() != changed {
		t.Error("the document was written over")
	}
}

// Where "next" may lead.
func TestNextStaysOnBrine(t *testing.T) {
	rig := newSSORig(t)
	for i, next := range []string{
		"//evil.example", "/\\evil.example", "\\/evil.example", "https://evil.example", "/%2F%2Fevil.example", "/%5Cevil.example",
		"/.//evil.example", "/..//evil.example", "/\t/evil.example", "/%09/evil.example", "///evil.example", "/?x=//evil.example",
		"/login/oidc?next=//evil.example", "javascript:alert(1)", " /x", "/x\r\nSet-Cookie: a=b", "http:evil.example", "/@evil.example", "/;@evil.example",
	} {
		b := rig.browserAt(fmt.Sprintf("192.0.2.%d", 100+i))
		w := b.finish(b.begin(next))
		to, err := url.Parse(w.Header().Get("Location"))
		if err != nil || to.Host != "" || to.Scheme != "" || !strings.HasPrefix(w.Header().Get("Location"), "/") || strings.HasPrefix(w.Header().Get("Location"), "//") || strings.ContainsAny(w.Header().Get("Location"), "\\\r\n\t") {
			t.Errorf("SSO next=%q leads to %q", next, w.Header().Get("Location"))
		}
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {rig.owner}, "password": {rig.password}, "next": {next}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		loc := rig.browserAt(fmt.Sprintf("192.0.3.%d", 100+i)).do(r).Header().Get("Location")
		to, err = url.Parse(loc)
		if err != nil || to.Host != "" || to.Scheme != "" || !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.ContainsAny(loc, "\\\r\n\t") {
			t.Errorf("password next=%q leads to %q", next, loc)
		}
	}
}

// A callback started in another browser, or sent twice, or sent
// across sites without the cookie, signs nobody in; a sign-in gives a new
// session and ends the one the browser had.
func TestCallbackIsBoundToItsBrowser(t *testing.T) {
	rig := newSSORig(t)
	attacker, victim := rig.browserAt("192.0.2.90"), rig.browserAt("192.0.2.91")
	answer := attacker.begin("")
	// Login CSRF: the attacker's code and state in the victim's browser.
	if w := victim.finish(answer); w.Header().Get("Location") != "/login?sso=failed" || victim.cookies[SessionCookie] != "" {
		t.Error("the attacker's callback signed the victim's browser in")
	}
	// The victim's own flow with the attacker's code.
	victimAnswer := victim.begin("")
	mixed := url.Values{"code": answer["code"], "state": victimAnswer["state"]}
	if w := victim.finish(mixed); w.Header().Get("Location") != "/login?sso=failed" {
		t.Error("another flow's code was accepted (PKCE and nonce should refuse it):", w.Header().Get("Location"))
	}
	// Fixation: a session cookie planted before sign-in is not the one after.
	b := rig.browserAt("192.0.2.92")
	b.cookies[SessionCookie] = "planted"
	b.signIn()
	if b.cookies[SessionCookie] == "planted" || b.cookies[SessionCookie] == "" {
		t.Error("the planted session cookie survived sign-in")
	}
	old := b.cookies[SessionCookie]
	b.signIn()
	stale := rig.browserAt("192.0.2.93")
	stale.cookies[SessionCookie] = old
	if stale.signedIn() {
		t.Error("the earlier session still works after signing in again")
	}
}

// The audit log says whose a person's token is, and a token's name cannot be
// made to read as another.
func TestATokensAuditNameSaysWhoseItIs(t *testing.T) {
	rig := newSSORig(t)
	bob := rig.bob()
	for _, name := range []string{"d\u0435ploy", "Deploy", "a b", "ci (sso:alice)", "token:ci"} {
		if _, err := rig.token(bob.b, "", name, RoleDeployer); !errors.Is(err, ErrTokenInput) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	secret, err := rig.token(bob.b, "", "deploy.ci_1", RoleDeployer)
	if err != nil {
		t.Fatal(err)
	}
	var actor string
	rig.bearer(secret, func(r *http.Request) { actor = Identity(r) })
	if actor != "token:deploy.ci_1 (sso:bob)" {
		t.Errorf("actor %q", actor)
	}
}

// Expired tokens do not count towards the limits.
func TestExpiredTokensDoNotCountTowardsTheLimits(t *testing.T) {
	t.Parallel()
	rig := newPeopleRig(t)
	var offset time.Duration
	rig.a.now = func() time.Time { return time.Now().Add(offset) }
	for i := range maxTokens {
		offset += attemptWindow / maxAttempts // past the password's limit
		if _, err := rig.create(fmt.Sprintf("old-%d", i), RoleViewer, time.Hour); err != nil {
			t.Fatal(i, err)
		}
	}
	offset += attemptWindow
	if _, err := rig.create("one-more", RoleViewer, time.Hour); !errors.Is(err, ErrTokenLimit) {
		t.Fatal(err)
	}
	offset += 2 * time.Hour
	if _, err := rig.create("after", RoleViewer, time.Hour); err != nil {
		t.Fatal("expired tokens still count:", err)
	}
}

// A slow provider is read once for everyone waiting, not once each in turn.
func TestASlowProviderIsAskedOnceForThoseWaiting(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		<-release
		http.Error(w, "not yet", http.StatusServiceUnavailable)
	}))
	defer slow.Close()
	p := &provider{issuer: slow.URL, client: slow.Client()}
	var waiting sync.WaitGroup
	for range 5 {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			if _, err := p.discover(context.Background()); err == nil {
				t.Error("the provider answered an error")
			}
		}()
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.discover(gone); !errors.Is(err, context.Canceled) {
		t.Error("a request that left still waits:", err)
	}
	time.AfterFunc(200*time.Millisecond, func() { close(release) })
	waiting.Wait()
	if n := asked.Load(); n != 1 {
		t.Errorf("the provider was asked %d times", n)
	}
}
