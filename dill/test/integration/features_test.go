//go:build integration

package integration

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// features names what the tests are about, and the files that test it.
// DILL_TEST_FEATURE runs the tests of one feature. The Full checks workflow runs
// each in a job of its own on each engine, side by side.
var features = map[string][]string{
	"deploys": {
		"cutover", "dag_order", "dependency_conditions", "dependency_policy", "dill_integration", "host", "host_apply", "host_checks",
		"host_cli_lock", "host_creates", "host_login", "host_pinned", "host_steps", "idempotency", "image_lock", "lifecycle_hooks",
		"ownership", "parallel_instance", "realstack",
	},
	"removal": {"host_delete_data", "host_remove"},
	"failures": {
		"cancellation", "conformance", "cut_short", "failed_start", "host_apply_faults", "host_rollback", "host_rollback_files", "probe",
		"restart", "rollback",
	},
	"saved-data": {"host_offsite", "host_restore", "host_snapshot", "host_snapshot_image", "host_snapshot_remove", "sqlite_restore"},
	"networks": {
		"network_addressing", "network_attachments", "network_modes", "network_owner", "network_owner_removal", "network_owner_restart",
		"network_owner_secret", "port_bindings", "stack_network", "stopped_ports",
	},
	"storage": {
		"anonymous_volume", "compose_external_volume", "declared_volumes", "host_bind_root", "host_files", "host_folder_owner", "host_move",
		"host_reboot", "host_ship_binds", "host_storage_marker", "propagation_hostname", "relabel", "secret_beside_mount", "secret_files",
	},
	"containers": {
		"capabilities_conformance", "entrypoint", "image_defaults", "image_healthcheck", "job_entrypoint", "job_mounts", "job_outcomes",
		"process_fields", "resources", "runtime_fields", "security_fields",
	},
}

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

var testFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(\w+ \*testing\.T\)`)

// testsOf names the tests of a feature. It fails when a file is of no feature or
// of two, or a feature has no job on an engine, as some tests would then run nowhere.
func testsOf(feature string) ([]string, error) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		return nil, err
	}
	var tests []string
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		found := testFunc.FindAllSubmatch(source, -1)
		if len(found) == 0 {
			continue
		}
		name, in := strings.TrimSuffix(file, "_test.go"), 0
		for of, files := range features {
			if !slices.Contains(files, name) {
				continue
			}
			in++
			if of == feature {
				for _, f := range found {
					tests = append(tests, string(f[1]))
				}
			}
		}
		if in != 1 {
			return nil, fmt.Errorf("%s is in %d features of features_test.go, not in one", file, in)
		}
	}
	names := slices.Sorted(maps.Keys(features))
	if len(tests) == 0 {
		return nil, fmt.Errorf("no feature %q; there are %s", feature, strings.Join(names, ", "))
	}
	workflow, err := os.ReadFile("../../../.github/workflows/dill.yml")
	if err != nil {
		return nil, err
	}
	if jobs := "feature: [" + strings.Join(names, ", ") + "]"; strings.Count(string(workflow), jobs) != 2 {
		return nil, fmt.Errorf("dill.yml does not say %q for both engines, so a feature has no job", jobs)
	}
	return tests, nil
}
