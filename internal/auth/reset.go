package auth

import (
	"errors"
	"path/filepath"
)

// ResetStoredOwnerPassword gives the owner a new password and removes the
// metrics key. It is an offline operation: the caller must stop Brine first,
// because the live process caches the credentials and sessions. A password is
// returned whenever it was stored, even with an error.
func ResetStoredOwnerPassword(dir string) (user, password string, err error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", "", ErrCredentialInput
	}
	state, err := lockCredentialState(dir, false)
	if err != nil {
		return "", "", ErrCredentialUnavailable
	}
	defer state.close()
	data, exists, err := state.read()
	if err != nil || !exists {
		return "", "", ErrCredentialUnavailable
	}
	// Only a complete document is rewritten; nothing missing is made up here.
	stored, err := parseCredentials(data)
	if err != nil || stored.User == "" || stored.Password.empty() || len(stored.APIToken) == 0 {
		return "", "", ErrCredentialUnavailable
	}
	secret, err := randomSecret(24)
	if err != nil {
		return "", "", ErrCredentialUnavailable
	}
	if stored.Password, err = hashPassword(secret); err != nil {
		return "", "", ErrCredentialUnavailable
	}
	stored.MetricsKey = nil
	if data, err = encodeCredentials(stored); err != nil {
		return "", "", ErrCredentialUnavailable
	}
	if err = state.write(data); err != nil && !errors.Is(err, errCredentialDurability) {
		return "", "", ErrCredentialUnavailable
	}
	return stored.User, secret, err
}
