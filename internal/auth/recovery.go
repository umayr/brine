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
	var previous string
	if json.Unmarshal(stored["password"], &previous) != nil {
		return ErrCredentialUnavailable
	}
	if previous == password {
		return ErrCredentialNoChange
	}
	stored["password"], err = json.Marshal(password)
	if err != nil {
		return ErrCredentialUnavailable
	}
	data, err = json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return ErrCredentialUnavailable
	}
	return state.write(append(data, '\n'))
}

// Only rewrite a complete, unambiguous document of the known format. Never
// erase a future version's fields, resolve duplicate names, or fill defaults.
func recoveryCredentials(data []byte) (map[string]json.RawMessage, bool) {
	c := make(map[string]json.RawMessage, 3)
	if !utf8.Valid(data) {
		return c, false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return c, false
	}
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		var raw json.RawMessage
		var value string
		if err != nil || !ok || (name != "user" && name != "password" && name != "api_token") || c[name] != nil || d.Decode(&raw) != nil || json.Unmarshal(raw, &value) != nil || value == "" {
			return c, false
		}
		// Retain the raw string: decoding and re-encoding an unpaired surrogate is lossy.
		c[name] = raw
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') || len(c) != 3 {
		return c, false
	}
	_, err = d.Token()
	return c, err == io.EOF
}
