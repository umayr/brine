package schema

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/umayr/brine/dill"
	"github.com/umayr/brine/dill/internal/loader"
)

// Where Pkl keeps the packages of the schema's host in its cache.
const (
	layout = "package-2"
	host   = "pkg.ushd.ca"
)

// maxRuns bounds the runs of Pkl to one end. Each but the first is for a version
// that only another file of the recipe names.
const maxRuns = 10

var (
	named   = regexp.MustCompile(`pkg\.ushd\.ca/dill@([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})\b`)
	refused = regexp.MustCompile("Refusing to (?:load module|read resource) `(?:project)?package://" + named.String() + "[^\n]*")
	// What Pkl puts before the words of the reader.
	readerFailed = regexp.MustCompile("I/O error loading module `" + scheme + ":[^`]*`\\.\nIOException: ")
	// What a recipe is built on, besides the schema and Pkl's own modules.
	builtOn = regexp.MustCompile(`\b(?:amends|extends|import\*?)[\s(]*"([^"]*)"`)
	ownName = regexp.MustCompile(`^(?:` + scheme + `:|pkl:|package://pkg\.ushd\.ca/dill@)`)
)

// Source is where Pkl gets the schema from, for one run. All of it must be given
// to Pkl.
type Source struct {
	Cache    string // the folder for --cache-dir
	Reader   string // the option for the short names
	Modules  string // a pattern for --allowed-modules
	Packages string // a pattern for --allowed-modules and --allowed-resources
}

// Evaluate has run do a command of Pkl's on the recipe at path, with this
// program's schema under every version its files name, and returns Pkl's report
// with a version that cannot be read told in plain words.
//
// To Pkl a module is its address, and the types of two addresses do not fit
// each other. So one package holds the schema, and each version that is named, by
// a package or a short name, is a line that amends it.
//
// Pkl uses what its package cache holds unchecked, so each evaluation gets a
// cache of its own, with nothing but the schema in it, and no other package is
// allowed.
func Evaluate(path string, command []string, run func(from Source, command []string) (report string, err error)) (string, error) {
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
	if command[0] == "eval" && slices.ContainsFunc(builtOn.FindAllStringSubmatch(string(text), -1), func(m []string) bool { return !ownName.MatchString(m[1]) }) {
		// An evaluation passes over an import that nothing uses, whatever version
		// that names. All else is for the evaluation to say.
		if report, unreadable, err := c.run([]string{"analyze", "imports"}, false, run); unreadable {
			return report, err
		}
	}
	report, _, err := c.run(command, false, run)
	if err != nil && strings.Contains(report, "\n"+needsVersion("schema")) {
		// Pkl reads what a recipe amends before what it imports, so this ends at
		// the line that amends.
		report, _, err = c.run(command, true, run)
	}
	return report, err
}

// run has do run Pkl until no file names a version that the cache could have and
// does not. unreadable is whether it ended at one that this program cannot read.
// strict refuses a short name without a version everywhere.
func (c *cache) run(command []string, strict bool, do func(Source, []string) (string, error)) (report string, unreadable bool, err error) {
	reader, err := readerOption(strict)
	if err != nil {
		return "", false, err
	}
	for runs := 1; ; runs++ {
		report, err := do(Source{Cache: c.dir, Reader: reader, Modules: scheme + ":", Packages: c.allowed()}, command)
		if others, _ := filepath.Glob(filepath.Join(c.dir, "package-*", host, "dill@*")); len(others) != len(c.versions) {
			return "", false, fmt.Errorf("this Pkl keeps its packages in another way than Pkl %s, and so did not use Dill's own schema: use that version", loader.PklVersion)
		}
		if err != nil && readerFailed.MatchString(report) {
			return readerFailed.ReplaceAllString(report, ""), true, err
		}
		m := refused.FindStringSubmatch(report)
		if err == nil || m == nil || slices.Contains(c.versions, m[1]) || runs == maxRuns {
			return report, false, err
		}
		if why := whyUnreadable(m[1]); why != "" {
			return strings.Replace(report, m[0], why, 1), true, err
		}
		if err := c.add(m[1]); err != nil {
			return "", false, err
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
	c := &cache{dir: dir}
	files, err := schemaFiles()
	if err == nil {
		err = c.put(bundled(), files)
	}
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return c, nil
}

// add gives the cache a version, unless the schema cannot stand in for that one.
func (c *cache) add(version string) error {
	if whyUnreadable(version) != "" || slices.Contains(c.versions, version) {
		return nil
	}
	files, err := schemaFiles()
	if err != nil {
		return err
	}
	for _, file := range modules {
		files[file] = []byte(standIn(file))
	}
	return c.put(version, files)
}

// put writes a package of these files into the cache.
func (c *cache) put(version string, files map[string][]byte) error {
	var zipped bytes.Buffer
	w := zip.NewWriter(&zipped)
	for _, file := range slices.Sorted(maps.Keys(files)) {
		to, err := w.Create(file)
		if err != nil {
			return err
		}
		if _, err := to.Write(files[file]); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	archive := zipped.Bytes()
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

// schemaFiles are the modules inside this program, by name.
func schemaFiles() (map[string][]byte, error) {
	names, err := fs.Glob(dill.Schema, "*.pkl")
	files := map[string][]byte{}
	for _, name := range names {
		data, readErr := dill.Schema.ReadFile(name)
		files[name], err = data, errors.Join(err, readErr)
	}
	return files, err
}

// allowed is the pattern of the packages Pkl may load: those in the cache.
func (c *cache) allowed() string {
	return `(?:project)?package://pkg\.ushd\.ca/dill@(?:` + strings.ReplaceAll(strings.Join(c.versions, "|"), ".", `\.`) + `)(?:::[^#]*)?(?:#|$)`
}
