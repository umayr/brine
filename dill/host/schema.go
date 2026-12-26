package host

import (
	"io"

	"github.com/umayr/brine/dill/internal/schema"
)

// UseRelease says which program embeds Dill, which a recipe that is too new
// tells the user to upgrade, and its version as git describe gives it. Call it
// once, at the start.
func UseRelease(program, version string) { schema.UseRelease(program, version) }

// SchemaURI is the schema a new recipe amends. Every recipe is evaluated with
// the one inside this program.
func SchemaURI() string { return schema.URI() }

// ServeModules is Pkl's external reader of the calling program's own modules,
// such as brine:settings: it answers on out until Pkl closes it on in.
func ServeModules(in io.Reader, out io.Writer, scheme string, module func(uri string) (string, error)) error {
	return schema.Serve(in, out, scheme, module)
}
