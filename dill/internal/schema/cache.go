package schema

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/dill"
	"github.com/umayr/brine/dill/internal/loader"
)

// Where Pkl keeps the packages of the schema's host in its cache.
const (
	layout = "package-2"
	host   = "pkg.ushd.ca"
)

// maxRuns bounds the evaluations of one recipe. Each but the first is for a
// version that only another file of it names.
const maxRuns = 10

var (
	named   = regexp.MustCompile(`pkg\.ushd\.ca/dill@([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})\b`)
	refused = regexp.MustCompile("Refusing to (?:load module|read resource) `(?:project)?package://" + named.String() + "[^\n]*")
)

// Evaluate has run evaluate the recipe at path with this program's schema under
// every version it names, and returns Pkl's report with a version that cannot be
// read told in plain words.
//
// Pkl uses what its package cache holds unchecked, so each evaluation gets a
// cache of its own, with nothing but the schema in it. run gives Pkl that folder
// as --cache-dir, and packages in its --allowed-modules and --allowed-resources,
// so that no other package is loaded.
func Evaluate(path string, run func(cache, packages string) (report string, err error)) (string, error) {
	c, err := newCache()
	if err != nil {
		return "", fmt.Errorf("Pkl's package cache: %w", err)
	}
	defer os.RemoveAll(c.dir)
	text, _ := os.ReadFile(path) // Pkl says what is wrong with it
	for _, m := range named.FindAllStringSubmatch(string(text), -1) {
		if err := c.add(m[1]); err != nil {
			return "", err
		}
	}
	for runs := 1; ; runs++ {
		report, err := run(c.dir, c.allowed())
		if others, _ := filepath.Glob(filepath.Join(c.dir, "package-*", host, "dill@*")); len(others) != len(c.versions) {
			return "", fmt.Errorf("this Pkl keeps its packages in another way than Pkl %s, and so did not use Dill's own schema: use that version", loader.PklVersion)
		}
		m := refused.FindStringSubmatch(report)
		if err == nil || m == nil || slices.Contains(c.versions, m[1]) || runs == maxRuns {
			return report, err
		}
		if why := unreadable(m[1]); why != "" {
			return strings.Replace(report, m[0], why, 1), err
		}
		if err := c.add(m[1]); err != nil {
			return "", err
		}
	}
}

// cache is a package cache for one evaluation.
type cache struct {
	dir      string
	versions []string // of the schema, in it
}

func newCache() (*cache, error) {
	dir, err := os.MkdirTemp("", "dill-pkl-*")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, layout, host), 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &cache{dir: dir}, nil
}

// add writes the schema into the cache as a version, unless it cannot stand in
// for that one.
func (c *cache) add(version string) error {
	if unreadable(version) != "" || slices.Contains(c.versions, version) {
		return nil
	}
	archive, err := archived()
	if err != nil {
		return err
	}
	name := "dill@" + version
	metadata, err := json.Marshal(map[string]any{
		"name": "dill", "version": version, "packageUri": address + version,
		"packageZipUrl":       "https://" + host + "/" + name + ".zip",
		"packageZipChecksums": map[string]string{"sha256": fmt.Sprintf("%x", sha256.Sum256(archive))},
		"dependencies":        struct{}{}, "authors": []string{},
	})
	if err != nil {
		return err
	}
	folder := filepath.Join(c.dir, layout, host, name)
	c.versions = append(c.versions, version)
	return errors.Join(os.Mkdir(folder, 0o700),
		os.WriteFile(filepath.Join(folder, name+".json"), metadata, 0o600),
		os.WriteFile(filepath.Join(folder, name+".zip"), archive, 0o600))
}

// allowed is the pattern of the packages Pkl may load: the schema, as the
// versions in the cache.
func (c *cache) allowed() string {
	if len(c.versions) == 0 {
		return ""
	}
	return `(?:project)?package://pkg\.ushd\.ca/dill@(?:` + strings.ReplaceAll(strings.Join(c.versions, "|"), ".", `\.`) + `)(?:::[^#]*)?(?:#|$)`
}

// archived is the schema as the zip of a package.
var archived = sync.OnceValues(func() ([]byte, error) {
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	err := errors.Join(w.AddFS(dill.Schema), w.Close())
	return out.Bytes(), err
})
