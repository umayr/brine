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

// UseVersion sets SchemaURI for this build of Brine. Call it once, at the start.
func UseVersion(version string) { SchemaURI = schemaURI(version) }

// schemaURI is the schema that a release publishes with itself; any other build
// has none of its own and uses the newest published one.
func schemaURI(version string) string {
	schema := PublishedSchema
	if m := releaseVersion.FindStringSubmatch(version); m != nil {
		schema = m[1]
	}
	return "package://pkg.ushd.ca/dill@" + schema + "#/dill.pkl"
}
