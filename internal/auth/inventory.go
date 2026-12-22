package auth

import "path/filepath"

// AccountInventory names the owner stored in a data directory. It never creates
// credentials and returns no secret.
func AccountInventory(dataDir string) ([]string, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, ErrCredentialUnavailable
	}
	state, err := lockCredentialState(abs, false)
	if err != nil {
		return nil, ErrCredentialUnavailable
	}
	defer state.close()
	data, exists, err := state.read()
	if err != nil {
		return nil, ErrCredentialUnavailable
	}
	if !exists {
		return []string{}, nil
	}
	stored, err := parseCredentials(data)
	if err != nil {
		return nil, ErrCredentialUnavailable
	}
	return []string{"owner " + stored.User}, nil
}
