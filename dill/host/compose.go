package host

import (
	"strings"

	importer "github.com/umayr/brine/dill/internal/import"
	"github.com/umayr/brine/dill/internal/schema"
)

// MaxComposeBytes is the largest Compose file [ConvertCompose] reads.
const MaxComposeBytes = importer.MaxInputBytes

// What [ConvertCompose] takes and returns, as dill-import uses them.
type (
	ComposeOptions  = importer.Options
	ComposeResult   = importer.Result
	ComposeProblem  = importer.Problem
	ComposeProblems = importer.Problems
	ComposeVariable = importer.Variable
	ComposeSecret   = importer.Secret
	ComposeEnvFile  = importer.EnvFile
)

// What [ConvertCompose] refuses before it reads the services.
var (
	ErrComposeProject         = importer.ErrProject
	ErrComposeProjectRequired = importer.ErrProjectRequired
	ErrComposeFolder          = importer.ErrFolder
	ErrComposeDocuments       = importer.ErrDocuments
)

// ValidComposeProject reports whether Compose takes name for a project.
func ValidComposeProject(name string) bool { return importer.ComposeProjectName.MatchString(name) }

// What [ConvertQuadlet] takes and returns besides.
type (
	QuadletFile = importer.QuadletFile
	Quadlet     = importer.Quadlet
)

// ErrQuadletInvalid reports Quadlet files that convert to a recipe Dill does
// not take.
var ErrQuadletInvalid = importer.ErrQuadletInvalid

// IsQuadlet reports whether text is one or more Quadlet files and not Compose.
func IsQuadlet(text string) bool { return importer.IsQuadlet(text) }

// SplitQuadlet takes apart text that holds several Quadlet files, each under a
// line with its name.
func SplitQuadlet(text string) []QuadletFile { return importer.SplitQuadlet(text) }

// QuadletStop is the command for the host that stops units and keeps systemd
// from starting them again, or false for names it will not put in a command.
func QuadletStop(units, files []string) (string, bool) { return importer.QuadletStop(units, files) }

// ConvertQuadlet translates a set of Quadlet files into a recipe, as
// ConvertCompose does a Compose file. PinVolumes says their units run now, and
// ProjectDir is their folder on the host.
func ConvertQuadlet(files []QuadletFile, schemaURI string, options ComposeOptions) (ComposeResult, error) {
	if schemaURI == "" {
		schemaURI = schema.URI()
	}
	return importer.ConvertQuadlet(files, schemaURI, options)
}

// ConvertCompose translates the text of one Compose file into a recipe, as
// dill-import does. It reads no file, needs no engine and runs no program, and
// its time is bounded by the size of the text and the limits on its structure.
//
// schemaURI is what the recipe amends; empty means [SchemaURI].
// A file that cannot be translated faithfully gives a [ComposeProblems] with
// all that was found and no recipe. No error holds a value from the text.
func ConvertCompose(text, schemaURI string, options ComposeOptions) (ComposeResult, error) {
	if schemaURI == "" {
		schemaURI = schema.URI()
	}
	return importer.ConvertReport(strings.NewReader(text), schemaURI, options)
}
