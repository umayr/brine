//go:build integration

package integration

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	run := flag.Lookup("test.run").Value
	// A test that starts this program again says which test it wants.
	if name := os.Getenv("DILL_TEST_FEATURE"); name != "" && run.String() == "" {
		tests, err := testsOf(name)
		if err == nil {
			err = run.Set("^(" + strings.Join(tests, "|") + ")$")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "DILL_TEST_FEATURE:", err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}
