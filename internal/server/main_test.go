package server

import (
	"os"
	"testing"
)

// config.Default places the data directory, and so the always-on audit log,
// under the home directory. Tests must never write there.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "brine-server-test-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
