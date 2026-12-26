// dill-import is an optional offline translator of Compose and Quadlet files to
// Pkl.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	importer "github.com/umayr/brine/dill/internal/import"
	"github.com/umayr/brine/dill/internal/schema"
)

// version is set at build time via -ldflags "-X main.version=<tag>".
var version = "dev"

func main() {
	schema.UseRelease("Dill", version)
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

const usage = `usage: dill-import compose [--schema URI] [--compose-project NAME] [--pin-volumes] [--project-dir DIR] FILE (use - for stdin)
       dill-import quadlet [--schema URI] [--pin-volumes] [--project-dir DIR] FOLDER|FILE...`

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "quadlet" {
		return runQuadlet(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "compose" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("compose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	amends := fs.String("schema", schema.URI(), "Pkl schema amends URI or path")
	project := fs.String("compose-project", "", "Compose project name the stack was deployed under (default: the file's top-level name)")
	pin := fs.Bool("pin-volumes", false, "emit Compose-managed named volumes as external references to the existing <project>_<key> volumes")
	dir := fs.String("project-dir", "", "with --pin-volumes: the absolute folder of the Compose file on the engine's host, which its relative bind mounts are in")
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "compose requires exactly one input file (or - for stdin)")
		return 2
	}
	if *project != "" && !importer.ComposeProjectName.MatchString(*project) {
		fmt.Fprintln(stderr, "dill-import: --compose-project must be a Compose project name (lowercase letters, digits, '_' or '-', starting with a letter or digit)")
		return 2
	}
	reader := stdin
	if fs.Arg(0) != "-" {
		f, err := os.Open(fs.Arg(0))
		if err != nil {
			fmt.Fprintln(stderr, "dill-import: cannot open input:", err)
			return 1
		}
		defer f.Close()
		reader = f
	}
	result, err := importer.ConvertWithOptions(reader, *amends, importer.Options{Project: *project, PinVolumes: *pin, ProjectDir: *dir})
	if err != nil {
		if errors.Is(err, importer.ErrProjectRequired) {
			fmt.Fprintln(stderr, "dill-import: --pin-volumes requires --compose-project NAME (or a top-level name: in the Compose file)")
			return 2
		}
		fmt.Fprintln(stderr, "dill-import:", err)
		return 2
	}
	return write(result, stdout, stderr)
}

func write(result []byte, stdout, stderr io.Writer) int {
	n, err := stdout.Write(result)
	if err == nil && n != len(result) {
		err = io.ErrShortWrite
	}
	if err != nil {
		fmt.Fprintln(stderr, "dill-import: cannot write output:", err)
		return 1
	}
	return 0
}
