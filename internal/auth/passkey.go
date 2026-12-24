package auth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Passkeys (WebAuthn). Brine asks for no attestation, so what a browser says
// when a passkey is made proves nothing and is not read, beyond the passkey's ID
// and public key: a first signature by that key proves it works. Checking a
// signature is all that is left, which the standard library does.

// Assertion is a passkey's answer to a challenge.
type Assertion struct {
	ID                []byte `json:"id"`
	ClientData        []byte `json:"client_data"`
	AuthenticatorData []byte `json:"authenticator_data"`
	Signature         []byte `json:"signature"`
}

// passkeyKey reads a public key of the two kinds Brine asks browsers for:
// ES256 and RS256.
func passkeyKey(der []byte) crypto.PublicKey {
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil
	}
	switch key := key.(type) {
	case *ecdsa.PublicKey:
		if key.Curve == elliptic.P256() {
			return key
		}
	case *rsa.PublicKey:
		if bits := key.N.BitLen(); bits >= 2048 && bits <= 4096 {
			return key
		}
	}
	return nil
}

// proves reports whether the passkey with that public key, made for host,
// signed challenge on a page of Brine at one of the addresses.
func (s *Assertion) proves(publicKey []byte, host string, challenge []byte, addresses []string) bool {
	var client struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	if len(challenge) == 0 || json.Unmarshal(s.ClientData, &client) != nil || client.Type != "webauthn.get" || client.CrossOrigin ||
		subtle.ConstantTimeCompare([]byte(client.Challenge), []byte(base64.RawURLEncoding.EncodeToString(challenge))) != 1 {
		return false
	}
	origin, err := url.Parse(client.Origin)
	if err != nil || origin.Hostname() != host || !slices.Contains(addresses, origin.Host) ||
		(origin.Scheme != "https" && !(origin.Scheme == "http" && host == "localhost")) {
		return false
	}
	// The hash of the host, then flags, of which the first says that someone
	// was there, then a counter. Synced passkeys do not count, so it is not kept.
	about := s.AuthenticatorData
	hostHash := sha256.Sum256([]byte(host))
	if len(about) < sha256.Size+5 || !bytes.Equal(about[:sha256.Size], hostHash[:]) || about[sha256.Size]&1 == 0 {
		return false
	}
	client256 := sha256.Sum256(s.ClientData)
	signed := sha256.Sum256(slices.Concat(about, client256[:]))
	switch key := passkeyKey(publicKey).(type) {
	case *ecdsa.PublicKey:
		return ecdsa.VerifyASN1(key, signed[:], s.Signature)
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, signed[:], s.Signature) == nil
	}
	return false
}

// addresses are the hosts, with their ports, that a browser may be at to use
// Brine: that of --public-url first, if there is one, and the request's.
func (a *Authenticator) addresses(r *http.Request) []string {
	var out []string
	if a.oidc != nil {
		if public, err := url.Parse(a.oidc.cfg.PublicURL); err == nil {
			out = append(out, public.Host)
		}
	}
	out = append(out, r.Host)
	for i, host := range out {
		out[i] = strings.TrimSuffix(strings.ToLower(host), ":443")
	}
	return out
}

// passkeyHost is the name a passkey added by r belongs to, or "" where Brine is
// reached by number, which passkeys do not work for.
func (a *Authenticator) passkeyHost(r *http.Request) string {
	host := (&url.URL{Host: a.addresses(r)[0]}).Hostname()
	if net.ParseIP(host) != nil {
		return ""
	}
	return host
}
