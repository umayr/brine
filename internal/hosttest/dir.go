package hosttest

import (
	"os"
	"path/filepath"
)

// tempDir makes a private folder for one agent under root.
func tempDir(root, name string) (string, error) {
	agents := filepath.Join(root, "agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(agents, safe(name)+"-")
}

func safe(name string) string {
	out := []rune{}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			out = append(out, r)
		}
	}
	return string(out)
}
