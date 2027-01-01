package secrets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type infisicalProvider struct {
	cfg          InfisicalConfig
	origin       url.URL
	client       *http.Client
	name         string // the connection's name, for one sign-in per batch
	clientID     string // in-memory credential, when hasDirect
	clientSecret string
	hasDirect    bool
}

func (infisicalProvider) capabilities() Capabilities {
	return Capabilities{Kind: KindInfisical, VersionPin: true}
}

// credentials are the client ID and secret, from memory or from the files the
// configuration names.
func (p infisicalProvider) credentials(ctx context.Context) (clientID, clientSecret string, err error) {
	if p.hasDirect {
		return p.clientID, p.clientSecret, nil
	}
	clientID, err = readCredential(ctx, p.cfg.ClientIDFile)
	if err != nil {
		return "", "", err
	}
	clientSecret, err = readCredential(ctx, p.cfg.ClientSecretFile)
	if err != nil {
		return "", "", err
	}
	return clientID, clientSecret, nil
}

// probe verifies the connection by signing in: it reads no secret.
func (p infisicalProvider) probe(ctx context.Context) error {
	_, err := p.signIn(ctx)
	return err
}

func (p infisicalProvider) acquire(ctx context.Context, s Selector) (Value, error) {
	ref := s.Infisical
	folder := p.cfg.Folder
	if ref.Folder != "" {
		if folder != "/" && ref.Folder != folder && !strings.HasPrefix(ref.Folder, folder+"/") {
			return Value{}, ErrDenied
		}
		folder = ref.Folder
	}
	kept, _ := ctx.Value(signInsKey{}).(signIns)
	key := p.signInKey()
	if token := kept[key]; token != "" {
		// A token can end, or allow only so many reads: then sign in again.
		if v, err := p.read(ctx, folder, ref, token); err != ErrDenied {
			return v, err
		}
	}
	token, err := p.signIn(ctx)
	if err != nil {
		return Value{}, err
	}
	if kept != nil {
		kept[key] = token
	}
	return p.read(ctx, folder, ref, token)
}

// signInKey is this connection's identity for one sign-in: the same name,
// address, authority and credential share an access token; anything else does
// not, so a token got at one address is never sent to another.
func (p infisicalProvider) signInKey() string {
	h := sha256.New()
	write := func(s string) { _, _ = io.WriteString(h, s); _, _ = io.WriteString(h, "\x00") }
	write(p.name)
	write(p.origin.String())
	write(p.cfg.CAPem)
	if p.cfg.CAFile != nil {
		write(p.cfg.CAFile.Path)
	}
	write(p.cfg.ClientIDFile.Path)
	write(p.cfg.ClientSecretFile.Path)
	write(p.clientID)
	write(p.clientSecret)
	return hex.EncodeToString(h.Sum(nil))
}

type signInsKey struct{}

// signIns are the access tokens of the connections already signed in to, by
// connection identity.
type signIns map[string]string

// OneSignIn makes acquisitions with the returned context sign in to each
// Infisical connection once, not for every secret. The tokens go with the
// context. It is for one goroutine at a time.
func OneSignIn(ctx context.Context) context.Context {
	return context.WithValue(ctx, signInsKey{}, signIns{})
}

func (p infisicalProvider) signIn(ctx context.Context) (string, error) {
	clientID, clientSecret, err := p.credentials(ctx)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
	}{clientID, clientSecret})
	if err != nil {
		return "", ErrUnavailable
	}
	var login struct {
		AccessToken string `json:"accessToken"`
	}
	if err := requestJSON(ctx, p.client, http.MethodPost, p.origin, "/api/v1/auth/universal-auth/login", nil, "", "", payload, &login); err != nil {
		return "", err
	}
	if !validCredential(login.AccessToken) {
		return "", ErrInvalidResponse
	}
	return login.AccessToken, nil
}

func (p infisicalProvider) read(ctx context.Context, folder string, ref *InfisicalSelector, token string) (Value, error) {
	query := url.Values{
		"projectId":              {p.cfg.ProjectID},
		"environment":            {p.cfg.Environment},
		"secretPath":             {folder},
		"type":                   {"shared"},
		"includeImports":         {"false"},
		"expandSecretReferences": {"false"},
	}
	if ref.Revision != 0 {
		query.Set("version", strconv.FormatUint(ref.Revision, 10))
	}
	var response struct {
		Secret *struct {
			Key     string  `json:"secretKey"`
			Value   *string `json:"secretValue"`
			Version uint64  `json:"version"`
			Hidden  bool    `json:"secretValueHidden"`
		} `json:"secret"`
	}
	if err := requestJSON(ctx, p.client, http.MethodGet, p.origin, "/api/v4/secrets/"+ref.Key, query, "Authorization", "Bearer "+token, nil, &response); err != nil {
		return Value{}, err
	}
	if response.Secret == nil || response.Secret.Key != ref.Key || response.Secret.Version == 0 || response.Secret.Value == nil || response.Secret.Hidden {
		return Value{}, ErrInvalidResponse
	}
	if ref.Revision != 0 && response.Secret.Version != ref.Revision {
		return Value{}, ErrVersionMismatch
	}
	v, err := stringValue(*response.Secret.Value)
	v.revision = strconv.FormatUint(response.Secret.Version, 10)
	return v, err
}
