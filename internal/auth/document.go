package auth

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
)

// errDocumentChanged means a private document is no longer the one that was
// last read or written.
var errDocumentChanged = errors.New("document changed outside Brine")

// readDocument reads the private file name in the data folder dir.
func readDocument(dir, name string, limit int) (data []byte, exists bool, err error) {
	state, err := lockCredentialState(dir, false)
	if err != nil {
		return nil, false, err
	}
	defer state.close()
	state.name, state.limit = name, limit
	return state.read()
}

// replaceDocument writes what next returns over the document whose digest is
// given (that of nothing when there is none yet) and returns the new digest. An
// error of next is returned as it is, and nothing is written.
func replaceDocument(dir, name string, limit int, digest [sha256.Size]byte, next func() (any, error)) ([sha256.Size]byte, error) {
	state, err := lockCredentialState(dir, false)
	if err != nil {
		return digest, err
	}
	defer state.close()
	state.name, state.limit = name, limit
	// Without a document there is no data, whose digest is that of nothing.
	data, _, err := state.read()
	if err != nil {
		return digest, err
	}
	if sha256.Sum256(data) != digest {
		return digest, errDocumentChanged
	}
	value, err := next()
	if err != nil {
		return digest, err
	}
	if data, err = json.MarshalIndent(value, "", "  "); err != nil {
		return digest, err
	}
	data = append(data, '\n')
	// It is published even if the directory could not be synced.
	if err = state.write(data); err != nil && !errors.Is(err, errCredentialDurability) {
		return digest, err
	}
	return sha256.Sum256(data), nil
}
