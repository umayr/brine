package webhooks

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
)

// KeyFile is the encryption key's name in the state folder.
const KeyFile = "key"

// Provision makes dir with a new key and an empty store when nothing is there. A
// folder that is there is left alone, whatever it holds: lost state is never
// taken as first use. The folder appears whole or not at all.
func Provision(dir string) error {
	if _, e := os.Lstat(dir); !errors.Is(e, fs.ErrNotExist) {
		if e != nil {
			return errStorage
		}
		return nil
	}
	staging := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-new")
	// What an interrupted start left behind was never in use.
	if os.RemoveAll(staging) != nil || os.MkdirAll(filepath.Dir(dir), 0700) != nil || os.Mkdir(staging, 0700) != nil {
		return errStorage
	}
	defer os.RemoveAll(staging)
	key := make([]byte, 32)
	defer clear(key)
	if _, e := rand.Read(key); e != nil {
		return errStorage
	}
	if os.WriteFile(filepath.Join(staging, KeyFile), key, 0600) != nil {
		return errStorage
	}
	svc, e := Open(Config{Directory: staging, EncryptionKey: key})
	if e != nil {
		return e
	}
	if svc.Close() != nil || os.Rename(staging, dir) != nil {
		return errStorage
	}
	return nil
}

// OpenExisting never interprets lost state as first-time provisioning. Production
// startup uses this API, after Provision.
func OpenExisting(cfg Config) (*Service, error) {
	for _, name := range []string{"webhooks.db", "webhooks.lock"} {
		info, e := os.Lstat(filepath.Join(cfg.Directory, name))
		if e != nil || !info.Mode().IsRegular() {
			return nil, errStorage
		}
	}
	return Open(cfg)
}

// BackupFile copies a database that no service holds, for a backup taken while
// webhooks are off.
func BackupFile(ctx context.Context, path, destination string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_pragma": {"busy_timeout(5000)"}}.Encode()}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return errStorage
	}
	defer db.Close()
	if _, e := db.ExecContext(ctx, "VACUUM INTO ?", destination); e != nil {
		return errStorage
	}
	return nil
}
