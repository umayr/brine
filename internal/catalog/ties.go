package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Tie is what a stack made from an app keeps of it: whose the app is, and its
// recipe and inputs as they were used. It holds no value of anybody's.
//
// It is a file of its own: an earlier Brine refuses a stack's metadata that has
// a field it does not know.
type Tie struct {
	// Stack is when the stack was made, so that a later stack of the same name
	// is not taken for it.
	Stack  time.Time `json:"stack_created_at"`
	Source string    `json:"source"`
	App    string    `json:"app"`
	Recipe string    `json:"recipe"`
	Inputs []Input   `json:"inputs"`
	// Skipped is the Digest of a recipe the owner chose not to take.
	Skipped string `json:"skipped,omitempty"`
}

// Digest names the app's recipe and inputs, which are what a stack takes of it.
func (a App) Digest() string {
	data, _ := json.Marshal(struct {
		Recipe string
		Inputs []Input
	}{a.Recipe, a.Inputs}) // cannot fail
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Differs reports whether app is other than what the stack was made from. Apps
// have no version, so no order is told of them.
func (t Tie) Differs(app App) bool {
	return app.Digest() != (App{Recipe: t.Recipe, Inputs: t.Inputs}).Digest()
}

var errTie = errors.New("what the stack was made from cannot be read")

func (s *Sources) tieFile(stack string) string {
	return filepath.Join(filepath.Dir(s.file), "catalog-stacks", filepath.Base(stack)+".json")
}

// Tie is what the stack made at created keeps, and false when it was made from
// no app.
func (s *Sources) Tie(stack string, created time.Time) (Tie, bool, error) {
	data, err := os.ReadFile(s.tieFile(stack))
	if errors.Is(err, fs.ErrNotExist) {
		return Tie{}, false, nil
	}
	var t Tie
	if err != nil || json.Unmarshal(data, &t) != nil {
		return Tie{}, false, errTie
	}
	if !t.Stack.Equal(created) {
		return Tie{}, false, nil
	}
	return t, true, nil
}

// DropTie forgets what a deleted stack was made from.
func (s *Sources) DropTie(stack string) error {
	if err := os.Remove(s.tieFile(stack)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SaveTie keeps t for the stack. The caller holds the stack.
func (s *Sources) SaveTie(stack string, t Tie) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	name := s.tieFile(stack)
	failed := errors.New("what the stack was made from could not be saved")
	if os.MkdirAll(filepath.Dir(name), 0o700) != nil {
		return failed
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".tie-*") // mode 0600
	if err != nil {
		return failed
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if errors.Join(err, f.Sync(), f.Close()) != nil || os.Rename(f.Name(), name) != nil {
		return failed
	}
	return nil
}
