package dill

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func listing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		out = append(out, path+" "+info.Mode().String()+" "+info.ModTime().Format(time.RFC3339Nano))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A check works on a copy: nothing in the stack's folder is touched, and links
// that lead outside are not followed.
func TestCheckWritesNothingInTheFolder(t *testing.T) {
	runner := inProcessRunner(t, inProcessPkl(t))
	folder := filepath.Dir(inProcessProject(t, inProcessSchema(t), inProcessCases["valid"]))
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []error{
		os.Mkdir(filepath.Join(folder, "sub"), 0o700),
		os.WriteFile(filepath.Join(folder, "sub", "name.pkl"), []byte("name = \"nginx:alpine\"\n"), 0o600),
		os.WriteFile(filepath.Join(folder, "large.bin"), make([]byte, copyMaxFile+1), 0o600),
		os.Symlink(outside, filepath.Join(folder, "out.pkl")),
		os.Symlink(filepath.Join(folder, "sub", "name.pkl"), filepath.Join(folder, "in.pkl")),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	path := filepath.Join(folder, "compose.pkl")
	c, err := runner.Copy(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.partial {
		t.Error("the large file was not noted as left out")
	}
	if body, err := os.ReadFile(filepath.Join(c.root, "in.pkl")); err != nil || !strings.Contains(string(body), "nginx") {
		t.Errorf("a link inside the folder: %q %v", body, err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sub", "name.pkl"), []byte("name = \"changed\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(c.root, "in.pkl")); strings.Contains(string(body), "changed") {
		t.Error("the copy's link leads back into the stack's folder")
	}
	before := listing(t, folder)

	text := strings.Replace(inProcessCases["valid"], `"nginx:alpine"`, `import("in.pkl").name`, 1)
	checked, err := c.CheckLive(context.Background(), text)
	if err != nil || checked.Verdict != VerdictClean {
		t.Fatalf("got %+v %v", checked, err)
	}
	checked, err = c.CheckLive(context.Background(), inProcessCases["type"])
	if err != nil || checked.Verdict != VerdictUnchecked {
		t.Fatalf("a bad draft of a partly copied folder: %+v %v", checked, err)
	}
	text = strings.Replace(inProcessCases["valid"], `"nginx:alpine"`, `import("out.pkl").secret`, 1)
	err = c.Validate(context.Background(), &text)
	if err == nil || !strings.Contains(err.Error(), "outside its stack's folder, "+c.folder) || strings.Contains(err.Error(), c.temp) {
		t.Fatal(err)
	}
	if err := runner.Validate(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if after := listing(t, folder); !slices.Equal(before, after) {
		t.Fatalf("the folder changed:\n%v\n%v", before, after)
	}

	// A file typed in the editor takes the place of a link, not of what it leads to.
	if err := errors.Join(c.Replace("out.pkl", "secret = \"nginx:alpine\"\n", false), c.Replace("in.pkl", "", true)); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(context.Background(), &text); err != nil {
		t.Error("the file that was put in the copy is not read:", err)
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != "secret = 1\n" {
		t.Errorf("a file outside was written: %q %v", body, err)
	}
	if _, err := os.Lstat(filepath.Join(c.root, "in.pkl")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a removed file is still in the copy")
	}
	c.Close()
	if _, err := os.Stat(c.temp); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the copy was left behind")
	}
}

func TestOnlyTheNewestCheckWaits(t *testing.T) {
	var queue turns
	release, err := queue.take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wait := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			release, err := queue.take(context.Background())
			if err == nil {
				release()
			}
			done <- err
		}()
		return done
	}
	older := wait()
	select {
	case err := <-older:
		t.Fatal("it did not wait:", err)
	case <-time.After(50 * time.Millisecond):
	}
	newer := wait()
	if err := <-older; !errors.Is(err, ErrSuperseded) {
		t.Fatal("the older one:", err)
	}
	release()
	if err := <-newer; err != nil {
		t.Fatal("the newer one:", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	release, _ = queue.take(context.Background())
	defer release()
	cancel()
	if _, err := queue.take(ctx); !errors.Is(err, ErrSuperseded) {
		t.Fatal("a stopped request still waited:", err)
	}
}
