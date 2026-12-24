package pkl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
)

// A draft is evaluated without the network, so it cannot download even the
// schema a new stack amends. Brine and its agents download that themselves.

const (
	fetchTimeout = 20 * time.Second
	fetchAgain   = time.Minute
)

var fetches struct {
	sync.Mutex
	done  map[string]bool
	tried map[string]time.Time
}

// FetchSchema downloads the schema that text names into the cache of options, if
// it is one that this Brine gives to new stacks: no other address is asked, and
// nothing of text is evaluated. It does so once for each cache. One that cannot
// be had is left to the evaluation, which then says that it needs the network.
func FetchSchema(ctx context.Context, options host.ValidateOptions, text string) {
	for _, uri := range []string{SchemaURI, VersionURI(PublishedSchema)} {
		if strings.Contains(text, `"`+uri+`"`) {
			fetchSchema(ctx, options, uri)
		}
	}
}

func fetchSchema(ctx context.Context, options host.ValidateOptions, uri string) {
	key := options.PklCacheDir + "\x00" + uri
	fetches.Lock()
	defer fetches.Unlock()
	if fetches.done[key] || time.Since(fetches.tried[key]) < fetchAgain {
		return
	}
	if fetches.done == nil {
		fetches.done, fetches.tried = map[string]bool{}, map[string]time.Time{}
	}
	fetches.tried[key] = time.Now()
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	fetches.done[key] = evaluates(ctx, options, "amends \""+uri+"\"\n\nconfig {\n  name = \"schema\"\n  services { [\"none\"] { image = \"none\" } }\n}\n")
}

func evaluates(ctx context.Context, options host.ValidateOptions, recipe string) bool {
	temp, err := os.MkdirTemp("", "brine-schema-*")
	if err != nil {
		return false
	}
	defer os.RemoveAll(temp)
	root, err := filepath.EvalSymlinks(temp)
	if err != nil || os.WriteFile(filepath.Join(root, "compose.pkl"), []byte(recipe), 0o600) != nil {
		return false
	}
	result, err := host.Validate(ctx, options, host.Recipe{Root: root, Entrypoint: "compose.pkl"}, nil)
	return err == nil && result.Valid
}
