// Package schema names the published version of Dill's schema.
package schema

// Published is the newest published version of the schema. Set it to the new
// version after a release: a test of Brine fails until then.
const Published = "0.41.0"

// URI is the published schema a new recipe amends.
const URI = "package://pkg.ushd.ca/dill@" + Published + "#/dill.pkl"
