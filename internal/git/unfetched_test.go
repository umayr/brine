package git

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A submodule or an LFS pointer in the stack's folder is named rather than
// deployed as an empty folder or as the pointer's text.
func TestUnfetchedNamesSubmodulesAndLFSPointers(t *testing.T) {
	dir, ctx, r := repo(t), context.Background(), New()
	check := func(folder, want string) {
		t.Helper()
		err := r.Unfetched(ctx, dir, folder)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("folder %q: %v, want %q", folder, err, want)
		}
	}
	put(t, filepath.Join(dir, "app", "compose.pkl"), "x")
	gitCmd(t, dir, "add", ".")
	check("", "")
	put(t, filepath.Join(dir, "lfs", "model.bin"), "version https://git-lfs.github.com/spec/v1\noid sha256:00\nsize 1\n")
	gitCmd(t, dir, "add", ".")
	check("lfs", "lfs/model.bin is a Git LFS pointer")
	check("app", "") // elsewhere in the repository is not the stack's
	head := strings.TrimSpace(gitCmd(t, dir, "rev-parse", "HEAD"))
	gitCmd(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub/vendor")
	check("sub", "sub/vendor is a Git submodule")
}
