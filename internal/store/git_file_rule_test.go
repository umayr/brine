package store_test

import (
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestGitFileRule(t *testing.T) {
	for name, ok := range map[string]bool{
		"compose.pkl": true, "prometheus.yml": true, "rules/disk.yml": true, "a/b/c/d.conf": true, "PklProject": true,
		"sub/meta.json": true, ".env.example": false, "conf/.env.example": false, "app.env.sample": true,
		"": false, ".": false, "..": false, "../x.yml": false, "a/../x.yml": false, "a//x.yml": false, "/etc/passwd": false,
		"a/": false, `a\b.yml`: false, `..\x.pkl`: false, ".hidden": false, "a/.hidden": false,
		".git": false, ".git/config": false, "a/.git/config": false, ".GIT/config": false, ".Git": false, "a/.gIt/hooks/pre-push": false,
		"meta.json": false, "META.JSON": false, "lib/x.pkl": false, "lib/PklProject": false,
		".env": false, "app.env": false, "certs/server.pem": false, "api.key": false, "id_rsa": false, "conf/ID_ED25519": false, "store.p12": false,
		"a/b/c/d/e/f/g/h/i": false,
	} {
		if err := store.ValidateGitFile(name); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}
