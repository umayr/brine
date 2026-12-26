package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	importer "github.com/umayr/brine/dill/internal/import"
	"github.com/umayr/brine/dill/internal/schema"
)

// units are the files of a folder that are read. A drop-in file is read too, so
// that it is named as left out.
var units = []string{".container", ".pod", ".volume", ".network", ".kube", ".build", ".image", ".artifact", ".timer"}

// maxDepth is how far under a folder files are looked for.
const maxDepth = 5

type reader struct {
	files []importer.QuadletFile
	paths []string // where each was read from
	size  int
}

func (r *reader) read(from, name string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", from)
	}
	data, err := io.ReadAll(io.LimitReader(f, importer.MaxInputBytes+1))
	if err != nil {
		return err
	}
	r.size += len(data)
	if r.size > importer.MaxInputBytes || len(r.files) >= importer.MaxQuadletFiles {
		return fmt.Errorf("the files are more than %d or larger than 1 MiB together", importer.MaxQuadletFiles)
	}
	r.files, r.paths = append(r.files, importer.QuadletFile{Name: name, Text: string(data)}), append(r.paths, from)
	return nil
}

// folder reads the unit files of a folder and the folders in it, as Quadlet
// does. named gives a file's name from its path under the folder.
func (r *reader) folder(dir, under string, depth int, named func(string) string) error {
	entries, err := os.ReadDir(filepath.Join(dir, under))
	if err != nil {
		return err
	}
	for _, e := range entries {
		rel := filepath.Join(under, e.Name())
		full := filepath.Join(dir, rel)
		info, err := os.Stat(full)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // a link to nothing
		case err != nil:
			return err
		case info.IsDir():
			if depth < maxDepth {
				if err := r.folder(dir, rel, depth+1, named); err != nil {
					return err
				}
			}
		case slices.Contains(units, filepath.Ext(rel)) || filepath.Ext(rel) == ".conf" && strings.HasSuffix(under, ".d"):
			if err := r.read(full, named(rel)); err != nil {
				return err
			}
		}
	}
	return nil
}

// quadletPlace reports whether systemd reads Quadlet files from dir, so that its
// path on this machine says where the files are.
func quadletPlace(dir string) bool {
	dir += "/"
	for _, part := range []string{"/.config/containers/systemd/", "/etc/containers/systemd/", "/run/containers/systemd/", "/usr/share/containers/systemd/"} {
		if strings.HasPrefix(dir, part) || part == "/.config/containers/systemd/" && strings.Contains(dir, part) {
			return true
		}
	}
	return false
}

func runQuadlet(args []string, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("quadlet", flag.ContinueOnError)
	set.SetOutput(stderr)
	amends := set.String("schema", schema.URI(), "Pkl schema amends URI or path")
	pin := set.Bool("pin-volumes", false, "the units run now: keep their volumes, networks and container names, and say how to stop them")
	dir := set.String("project-dir", "", "the absolute folder of the files on the engine's host (default: where they are read from, when systemd reads it)")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if set.NArg() == 0 {
		fmt.Fprintln(stderr, "quadlet requires a folder or files")
		return 2
	}
	failed := func(err error) int {
		fmt.Fprintln(stderr, "dill-import:", err)
		return 1
	}
	var r reader
	for _, arg := range set.Args() {
		info, err := os.Stat(arg)
		if err != nil {
			return failed(err)
		}
		at, err := filepath.Abs(arg)
		if err != nil {
			return failed(err)
		}
		if !info.IsDir() {
			at = filepath.Dir(at)
		}
		host := *dir
		if host == "" && quadletPlace(filepath.ToSlash(at)) {
			host = filepath.ToSlash(at)
		}
		named := func(rel string) string { return path.Join(host, filepath.ToSlash(rel)) }
		if info.IsDir() {
			err = r.folder(arg, "", 0, named)
		} else {
			err = r.read(arg, named(filepath.Base(arg)))
		}
		if err != nil {
			return failed(err)
		}
	}
	options := importer.Options{Engine: "podman", PinVolumes: *pin, ProjectDir: *dir, EnvFiles: map[string]string{}}
	result, err := importer.ConvertQuadlet(r.files, *amends, options)
	// An env file is read where the set was: beside the unit that names it.
	if missing := result.EnvFiles; len(missing) > 0 {
		for _, file := range missing {
			if filepath.IsAbs(file.Name) || strings.ContainsAny(file.Name, "%$") {
				continue
			}
			for _, from := range slices.Clone(r.paths) {
				beside := filepath.Join(filepath.Dir(from), file.Name)
				if info, statErr := os.Stat(beside); statErr == nil && info.Mode().IsRegular() {
					content, readErr := os.ReadFile(beside)
					if readErr != nil || len(content) > importer.MaxInputBytes {
						return failed(fmt.Errorf("%s cannot be read, or is larger than 1 MiB", beside))
					}
					options.EnvFiles[file.Name] = string(content)
					break
				}
			}
		}
		if len(options.EnvFiles) > 0 {
			result, err = importer.ConvertQuadlet(r.files, *amends, options)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "dill-import:", err)
		if len(result.EnvFiles) > 0 {
			fmt.Fprintln(stderr, "dill-import: give each env file as an argument too")
		}
		return 2
	}
	if code := write(result.Pkl, stdout, stderr); code != 0 {
		return code
	}
	say(result, stderr)
	return 0
}

// say tells what to do with the recipe. Values of env files are never printed.
func say(result importer.Result, stderr io.Writer) {
	var names []string
	for _, v := range result.Variables {
		names = append(names, v.Name)
	}
	if len(names) > 0 {
		fmt.Fprintf(stderr, "dill-import: the recipe reads these variables; give them with dill --env-file: %s\n", strings.Join(names, ", "))
	}
	if result.Quadlet.Unfinished {
		fmt.Fprintln(stderr, "dill-import: the recipe is not complete: read the comments about secrets")
	}
	if len(result.Quadlet.Units) > 0 {
		if command, ok := importer.QuadletStop(result.Quadlet.Units, result.Quadlet.Files); ok {
			fmt.Fprintf(stderr, "dill-import: systemd runs these containers now. Before dill up, run on the host:\n  %s\n", command)
		} else {
			fmt.Fprintf(stderr, "dill-import: systemd runs these containers now. Before dill up, stop %s and move their files out of the Quadlet folder, then run systemctl daemon-reload\n", strings.Join(result.Quadlet.Units, " "))
		}
	}
}
