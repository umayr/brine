package pkl

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSchemaURI(t *testing.T) {
	published := "package://pkg.ushd.ca/dill@" + PublishedSchema + "#/dill.pkl"
	for version, want := range map[string]string{
		"v0.32.0":             "package://pkg.ushd.ca/dill@0.32.0#/dill.pkl",
		"v1.2.30":             "package://pkg.ushd.ca/dill@1.2.30#/dill.pkl",
		"":                    published,
		"dev":                 published,
		"ci":                  published,
		"47563275":            published,
		"v0.32.0-dirty":       published,
		"v0.32.0-3-g47563275": published,
	} {
		if got := schemaURI(version); got != want {
			t.Errorf("version %q: %s, want %s", version, got, want)
		}
	}
	if SchemaURI != published {
		t.Errorf("without a version: %s", SchemaURI)
	}
}

// PublishedSchema must follow each release. A tag on this very commit does not
// count: the release itself is built before its schema is published.
func TestPublishedSchemaIsTheLastRelease(t *testing.T) {
	out, err := exec.Command("git", "tag", "--merged", "HEAD^", "--sort=-v:refname", "--list", "v*").Output()
	tags := strings.Fields(string(out))
	if err != nil || len(tags) == 0 {
		if os.Getenv("CI") != "" {
			t.Fatalf("this needs the release tags: fetch the whole history (%v)", err)
		}
		t.Skip("no release tags here")
	}
	// Before v0.32.0 the schema was released from Dill's own repository.
	want := "0.31.0"
	for _, tag := range tags {
		if m := releaseVersion.FindStringSubmatch(tag); m != nil {
			if !olderThanMerged(m[1]) {
				want = m[1]
			}
			break
		}
	}
	if PublishedSchema != want {
		t.Errorf("PublishedSchema is %s, but the last release published %s: set it to that", PublishedSchema, want)
	}
}

// olderThanMerged reports a release from before Brine published the schema.
func olderThanMerged(version string) bool {
	major, rest, _ := strings.Cut(version, ".")
	minor, _, _ := strings.Cut(rest, ".")
	return major == "0" && (len(minor) < 2 || len(minor) == 2 && minor < "32")
}
