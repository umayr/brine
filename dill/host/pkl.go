package host

import (
	"context"

	"github.com/umayr/brine/dill/internal/loader"
)

// FindPkl is the Pkl program for a long-lived caller, and the version it says it
// is: name if given, else DILL_PKL_PATH, else the one inside the calling
// program, unpacked below dir, and in a program without one, pkl in PATH. It
// runs what it finds. Nothing is downloaded.
func FindPkl(ctx context.Context, name, dir string) (path, version string, err error) {
	if path, err = loader.Find(ctx, name, dir); err != nil {
		return "", "", err
	}
	if version, err = loader.Version(ctx, path); err != nil {
		return "", "", err
	}
	return path, version, nil
}

// AboutPkl names the Pkl the calling program uses and where it is, for its
// --version. It writes nothing. dir is as for FindPkl.
func AboutPkl(ctx context.Context, dir string) string { return loader.About(ctx, dir) }

// PklLicenses is the licence and notice texts that come with Pkl.
func PklLicenses() string { return loader.Licenses() }
