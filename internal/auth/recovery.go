package auth

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func validNewPassword(p string) bool {
	return utf8.ValidString(p) && len(p) <= 1024 && utf8.RuneCountInString(p) >= 15 && strings.TrimSpace(p) != "" && !strings.ContainsRune(p, 0)
}

// ResetStoredOwnerPassword is an offline operation. The caller must stop Brine
// first: the live process caches the active credentials and sessions.
func ResetStoredOwnerPassword(dir, password string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !validNewPassword(password) {
		return ErrCredentialInput
	}
	state, err := lockCredentialState(dir, false)
	if err != nil {
		return ErrCredentialUnavailable
	}
	defer state.close()
	data, exists, err := state.read()
	if err != nil || !exists {
		return ErrCredentialUnavailable
	}
	stored, ok := recoveryCredentials(data)
	if !ok {
		return ErrCredentialUnavailable
	}
	if stored.Password == password {
		return ErrCredentialNoChange
	}
	stored.Password = password
	data, err = encodeCredentials(stored)
	if err != nil {
		return ErrCredentialUnavailable
	}
	return state.write(data)
}

// Only rewrite a complete, unambiguous document of the known format. Never
// erase a future version's fields, resolve duplicate names, or fill defaults.
func recoveryCredentials(data []byte) (Credentials, bool) {
	var c Credentials
	if !utf8.Valid(data) {
		return c, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return c, false
	}
	fields := map[string]*string{"user": &c.User, "password": &c.Password, "api_token": &c.APIToken}
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		dest := fields[name]
		if err != nil || !ok || dest == nil || d.Decode(dest) != nil || *dest == "" {
			return c, false
		}
		delete(fields, name)
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') || len(fields) != 0 {
		return c, false
	}
	_, err = d.Token()
	return c, err == io.EOF
}
