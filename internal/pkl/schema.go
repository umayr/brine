package pkl

import (
	"regexp"

	"github.com/umayr/brine/dill/host"
)

// PublishedSchema is the newest published version of Dill's schema. Dill holds
// the number, in dill/internal/schema.
const PublishedSchema = host.PublishedSchema

// SchemaURI is the Dill schema a new stack amends.
var SchemaURI = schemaURI("")

var releaseVersion = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)$`)

// OwnSchemaVersion is the version that this build of Brine publishes the schema
// it was built from as, or empty for a build that is not a release.
var OwnSchemaVersion = ""

// NewSchemaVersion is the version SchemaURI names.
func NewSchemaVersion() string {
	if OwnSchemaVersion != "" {
		return OwnSchemaVersion
	}
	return PublishedSchema
}

// VersionURI is the address of a published version of the schema.
func VersionURI(version string) string {
	return "package://pkg.ushd.ca/dill@" + version + "#/dill.pkl"
}

var amendsPublished = regexp.MustCompile(`(?m)^amends "package://pkg\.ushd\.ca/dill@[0-9.]+#/dill\.pkl"`)

// AmendingNewest is recipe amending the version that a new stack does.
func AmendingNewest(recipe string) string {
	return amendsPublished.ReplaceAllLiteralString(recipe, `amends "`+SchemaURI+`"`)
}

// UseVersion sets SchemaURI for this build of Brine. Call it once, at the start.
func UseVersion(version string) {
	SchemaURI = schemaURI(version)
	OwnSchemaVersion = ""
	if m := releaseVersion.FindStringSubmatch(version); m != nil {
		OwnSchemaVersion = m[1]
	}
}

// schemaURI is the schema that a release publishes with itself; any other build
// has none of its own and uses the newest published one.
func schemaURI(version string) string {
	schema := PublishedSchema
	if m := releaseVersion.FindStringSubmatch(version); m != nil {
		schema = m[1]
	}
	return VersionURI(schema)
}
