package webhooks

import (
	"cmp"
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
		return storage(e)
	}
	staging := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-new")
	// What an interrupted start left behind was never in use.
	if e := os.RemoveAll(staging); e != nil {
		return storage(e)
	}
	if e := os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		return storage(e)
	}
	if e := os.Mkdir(staging, 0700); e != nil {
		return storage(e)
	}
	defer os.RemoveAll(staging)
	key := make([]byte, 32)
	defer clear(key)
	rand.Read(key)
	if e := os.WriteFile(filepath.Join(staging, KeyFile), key, 0600); e != nil {
		return storage(e)
	}
	svc, e := Open(Config{Directory: staging, EncryptionKey: key})
	if e != nil {
		return e
	}
	if e := svc.Close(); e != nil {
		return storage(e)
	}
	return storage(os.Rename(staging, dir))
}

// OpenExisting never interprets lost state as first-time provisioning. Production
// startup uses this API, after Provision.
func OpenExisting(cfg Config) (*Service, error) {
	for _, name := range []string{"webhooks.db", "webhooks.lock"} {
		info, e := os.Lstat(filepath.Join(cfg.Directory, name))
		if e != nil || !info.Mode().IsRegular() {
			return nil, storage(cmp.Or(e, errUnsafe))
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
		return storage(e)
	}
	defer db.Close()
	_, e = db.ExecContext(ctx, "VACUUM INTO ?", destination)
	return storage(e)
}
