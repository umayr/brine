package auth

import "path/filepath"

// AccountInventory names the owner, the personal tokens and the second factors stored in a data
// directory. It never creates credentials and returns no secret.
func AccountInventory(dataDir string) ([]string, error) {
	accounts, err := ownerInventory(dataDir)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, ErrTokensUnavailable
	}
	stored, _, err := readPeople(abs)
	if err != nil {
		return nil, err
	}
	for _, t := range stored.Tokens {
		accounts = append(accounts, "token "+t.Name+" ("+t.Role+")")
	}
	data, exists, err := readDocument(abs, factorsFile, maxFactorsBytes)
	if err != nil {
		return nil, ErrFactorsUnavailable
	}
	if exists {
		factors, err := parseFactors(data)
		if err != nil {
			return nil, ErrFactorsUnavailable
		}
		for _, one := range factors.Factors {
			accounts = append(accounts, "second factor "+one.Name)
		}
	}
	return accounts, nil
}

func ownerInventory(dataDir string) ([]string, error) {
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
