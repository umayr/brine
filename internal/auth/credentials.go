package auth

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/internal/auth/rounds"
)

// storedCredentials is credentials.json. It holds hashes, never a password, a
// token or a key.
type storedCredentials struct {
	User       string       `json:"user"`
	Password   passwordHash `json:"password_hash"`
	APIToken   []byte       `json:"api_token_hash"`
	MetricsKey []byte       `json:"metrics_key_hash,omitempty"`
}

type passwordHash struct {
	Salt []byte `json:"salt"`
	Key  []byte `json:"key"`
}

func (h passwordHash) empty() bool { return len(h.Salt) == 0 && len(h.Key) == 0 }

func hashPassword(password string) (passwordHash, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return passwordHash{}, fmt.Errorf("generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds.Password, passwordKeyLength)
	if err != nil {
		return passwordHash{}, fmt.Errorf("derive password key: %w", err)
	}
	return passwordHash{Salt: salt, Key: key}, nil
}

// hashToken is for the random API token and metrics key, which need no salt or
// stretching.
func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// ErrCredentialDocument means credentials.json is there and cannot be used.
var ErrCredentialDocument = errors.New("credentials.json is damaged, or a newer Brine wrote it")

// parseCredentials refuses a document it does not fully understand, so that a
// damaged one is never read as missing values to fill in.
func parseCredentials(data []byte) (storedCredentials, error) {
	var c storedCredentials
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	validHash := func(h []byte) bool { return len(h) == 0 || len(h) == sha256.Size }
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF ||
		!c.Password.empty() && (len(c.Password.Salt) != 16 || len(c.Password.Key) != passwordKeyLength) ||
		!validHash(c.APIToken) || !validHash(c.MetricsKey) {
		return storedCredentials{}, ErrCredentialDocument
	}
	return c, nil
}

func CredentialsPath(dataDir string) string {
	return filepath.Join(dataDir, "credentials.json")
}

// ErrDataLocked means another process held the data folder's lock for longer
// than startup waits for it.
var ErrDataLocked = errors.New("the data folder is locked by another process (another Brine running?)")

// Generated holds the secrets made at this start. Only their hashes are stored,
// so this is the one chance to show them.
type Generated struct{ User, Password, APIToken string }

// NewWithCredentials resolves startup credentials and enables in-app management
// only for fields supplied by the private file, not flags or environment. The
// returned path is empty when flags and environment supply everything.
func NewWithCredentials(cfg Config, dataDir string) (*Authenticator, Generated, string, error) {
	var none Generated
	if cfg.NoAuth {
		a, err := New(cfg)
		return a, none, "", err
	}
	if strings.TrimSpace(cfg.User) == "" {
		cfg.User = ""
	}
	managed := ManagedFields{
		Username: cfg.User == "",
		Password: cfg.Password == "",
		APIToken: cfg.APIToken == "",
	}
	// Explicit password and token need no persistence at all.
	if cfg.Password != "" && cfg.APIToken != "" {
		if cfg.User == "" {
			cfg.User = "admin"
		}
		a, err := New(cfg)
		return a, none, "", err
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, none, "", fmt.Errorf("data dir is required")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, none, "", fmt.Errorf("resolve credential directory")
	}
	state, err := openCredentialState(abs)
	if err != nil {
		return nil, none, "", err
	}
	defer state.close()
	data, exists, err := state.read()
	if err != nil {
		return nil, none, "", err
	}
	var stored storedCredentials
	if exists {
		if stored, err = parseCredentials(data); err != nil {
			return nil, none, "", err
		}
	}
	// Explicit flags/env win over the file.
	if cfg.User != "" {
		stored.User = cfg.User
	}
	if strings.TrimSpace(stored.User) == "" {
		stored.User = "admin"
	}
	password := stored.Password
	if cfg.Password != "" {
		if password, err = hashPassword(cfg.Password); err != nil {
			return nil, none, "", err
		}
	}
	token := stored.APIToken
	if cfg.APIToken != "" {
		token = hashToken(cfg.APIToken)
	}

	generated := Generated{User: stored.User}
	if len(password.Key) == 0 {
		if generated.Password, err = randomSecret(24); err != nil {
			return nil, none, "", err
		}
		if password, err = hashPassword(generated.Password); err != nil {
			return nil, none, "", err
		}
	}
	if len(token) == 0 {
		if generated.APIToken, err = randomSecret(32); err != nil {
			return nil, none, "", err
		}
		token = hashToken(generated.APIToken)
	}

	// Explicit overrides on a complete document are not written back as a side
	// effect of startup.
	if !exists || generated.Password != "" || generated.APIToken != "" {
		if len(stored.Password.Key) == 0 {
			stored.Password = password
		}
		if len(stored.APIToken) == 0 {
			stored.APIToken = token
		}
		if data, err = encodeCredentials(stored); err != nil {
			return nil, none, "", err
		}
		if err = state.write(data); err != nil {
			return nil, none, "", err
		}
	}

	a := newAuthenticator(cfg)
	a.login = loginCredential{user: stored.User, passwordHash: password}
	a.tokenHash, a.metricsHash = token, stored.MetricsKey
	a.management = &credentialManagement{dir: abs, fields: managed, digest: sha256.Sum256(data)}
	a.unused.Store(generated.Password != "")
	return a, generated, CredentialsPath(abs), nil
}

func encodeCredentials(creds storedCredentials) ([]byte, error) {
	data, err := json.MarshalIndent(creds, "", "  ")
	return append(data, '\n'), err
}

func randomSecret(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
