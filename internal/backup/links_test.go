package backup

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// handWritten is a snapshot made from a manifest alone, as format 1 has it: a
// link is in the manifest and not among the files.
func handWritten(t *testing.T, links map[string]string) string {
	t.Helper()
	snapshot := t.TempDir()
	manifest := Manifest{Format: 1, Sources: []Dir{{Role: "data"}, {Role: "other"}}}
	for _, name := range []string{"data", "data/sub", "data/sub/deep", "other"} {
		manifest.Entries = append(manifest.Entries, Entry{Path: name, Type: typeDir, Mode: 0700})
		must(t, os.MkdirAll(filepath.Join(snapshot, filesName, name), 0700))
	}
	for name, target := range links {
		manifest.Entries = append(manifest.Entries, Entry{Path: name, Type: typeSymlink, Target: target})
	}
	slices.SortFunc(manifest.Entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	data, err := json.Marshal(manifest)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(snapshot, manifestName), data, 0600))
	return snapshot
}

// made is the links found below target, by name, with their targets.
func made(t *testing.T, target string) map[string]string {
	t.Helper()
	links := map[string]string{}
	must(t, filepath.WalkDir(target, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		name, err := filepath.Rel(target, path)
		if err == nil {
			links[filepath.ToSlash(name)], err = os.Readlink(path)
		}
		return err
	}))
	return links
}

func TestRestoreMakesOnlyLinksThatStayInside(t *testing.T) {
	for _, c := range []struct {
		name  string
		links map[string]string
		out   []string
	}{
		{name: "inside", links: map[string]string{"data/sub/a": "deep", "data/sub/b": "./deep/../deep/", "data/sub/missing": "gone"}},
		{name: "above but in the role", links: map[string]string{"data/sub/deep/a": "../..", "data/sub/deep/b": "../../sub"}},
		{name: "out by dot dot", links: map[string]string{"data/a": "..", "data/sub/b": "../../other", "data/sub/c": "../../data/sub"},
			out: []string{"data/a", "data/sub/b", "data/sub/c"}},
		{name: "absolute", links: map[string]string{"data/a": "/etc", "data/sub/b": "/"}, out: []string{"data/a", "data/sub/b"}},
		{name: "no target", links: map[string]string{"data/a": ""}, out: []string{"data/a"}},
		{name: "in place of a role", links: map[string]string{"spare": "data"}, out: []string{"spare"}},
		// up stays inside, and what goes on from where it ends does not.
		{name: "through a link", links: map[string]string{"data/sub/up": "..", "data/sub/a": "up/..", "data/sub/b": "up/sub/deep", "data/sub/c": "a/x"},
			out: []string{"data/sub/a", "data/sub/c"}},
		{name: "through a link to deeper", links: map[string]string{"data/short": "sub/deep", "data/a": "short/../..", "data/b": "short/../../.."},
			out: []string{"data/b"}},
		{name: "circle", links: map[string]string{"data/a": "b", "data/b": "a", "data/c": "c", "data/d": "a/x", "data/e": "e/.."},
			out: []string{"data/a", "data/b", "data/c", "data/d", "data/e"}},
		{name: "the same link twice", links: map[string]string{"data/l": "sub", "data/a": "l/../l/deep"}},
		{name: "up past an unlisted name", links: map[string]string{"data/sub/up": "..", "data/a": "SUB/up/..", "data/b": "gone/..", "data/c": "sub/UP", "data/d": "c/.."},
			out: []string{"data/a", "data/b", "data/d"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "restored")
			_, out, err := Restore(handWritten(t, c.links), target)
			must(t, err)
			if !slices.Equal(out, c.out) {
				t.Fatalf("left out %v, want %v", out, c.out)
			}
			got := made(t, target)
			for name, to := range c.links {
				kept, ok := got[name]
				if ok == slices.Contains(c.out, name) || ok && kept != to {
					t.Errorf("%s: made %v with %q", name, ok, kept)
				}
			}
		})
	}
}

func TestRestoreDrillNamesTheLinksItLeftOut(t *testing.T) {
	src, root := fixture(t)
	outside := filepath.Join(root, "elsewhere")
	repo := filepath.Join(src.Dirs[0].Path, "stacks", "demo", "repo")
	must(t, os.Symlink(outside, filepath.Join(repo, "away")))
	destination := filepath.Join(root, "backups")
	name, err := Take(context.Background(), destination, src)
	must(t, err)
	manifest, err := Verify(filepath.Join(destination, name))
	must(t, err)

	var report strings.Builder
	target := filepath.Join(root, "drill")
	// What follows the restore is not of interest, and fails on Linux: Brine
	// loads no accounts from below a folder that others may write to, as /tmp is.
	_ = Drill(context.Background(), filepath.Join(destination, name), target, &report)
	for _, want := range []string{
		"restored " + strconv.Itoa(len(manifest.Entries)-1) + " entries",
		"not restored, this link leads outside the restore or nowhere: \"data/stacks/demo/repo/away\"\n",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, &report)
		}
	}
	if strings.Contains(report.String(), outside) || strings.Contains(report.String(), "repo/link") {
		t.Errorf("report:\n%s", &report)
	}
	if got := made(t, target); len(got) != 1 || got["data/stacks/demo/repo/link"] != "run.sh" {
		t.Error(got)
	}
}
