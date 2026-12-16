package auth

import (
	"encoding/json"
	"path/filepath"
	"slices"
)

// AccountInventory lists the owner, members and scoped-key identifiers stored in
// a data directory. It never creates credentials and returns no secret.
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
	accounts := []string{}
	data, exists, err := state.read()
	if err != nil {
		return nil, ErrCredentialUnavailable
	}
	if exists {
		var credentials Credentials
		if json.Unmarshal(data, &credentials) != nil {
			return nil, ErrCredentialUnavailable
		}
		accounts = append(accounts, "owner "+credentials.User)
	}
	members, err := readMembers(state)
	if err != nil {
		return nil, err
	}
	for _, member := range members.Members {
		accounts = append(accounts, member.Role+" "+member.Login)
	}
	keys, err := readKeyring(state)
	if err != nil {
		return nil, err
	}
	for _, key := range keys.Keys {
		accounts = append(accounts, "api key "+key.ID)
	}
	slices.Sort(accounts)
	return accounts, nil
}
