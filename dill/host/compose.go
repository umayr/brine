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

// ConvertCompose translates the text of one Compose file into a recipe, as
// dill-import does. It reads no file, needs no engine and runs no program, and
// its time is bounded by the size of the text and the limits on its structure.
//
// schemaURI is what the recipe amends; empty means the newest published schema.
// A file that cannot be translated faithfully gives a [ComposeProblems] with
// all that was found and no recipe. No error holds a value from the text.
func ConvertCompose(text, schemaURI string, options ComposeOptions) (ComposeResult, error) {
	if schemaURI == "" {
		schemaURI = schema.URI
	}
	return importer.ConvertReport(strings.NewReader(text), schemaURI, options)
}
