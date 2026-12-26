package pkl

import (
	"regexp"

	"github.com/umayr/brine/dill/host"
)

// SchemaURI is the Dill schema a new stack amends.
var SchemaURI = host.SchemaURI()

// UseVersion tells Dill and SchemaURI the version of this build of Brine. Call
// it once, at the start.
func UseVersion(version string) {
	host.UseRelease("Brine", version)
	SchemaURI = host.SchemaURI()
}

var amendsSchema = regexp.MustCompile(`(?m)^amends "(?:package://pkg\.ushd\.ca/dill@[0-9.]+#/dill\.pkl|dill:schema@[0-9.]+)"`)

// AmendingNewest is recipe amending the version that a new stack does.
func AmendingNewest(recipe string) string {
	return amendsSchema.ReplaceAllLiteralString(recipe, `amends "`+SchemaURI+`"`)
}
