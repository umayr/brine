package host_test

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// The reason codes are a contract: a consumer branches on the strings, so none
// is renamed or removed, and a new one is added here on purpose.
var contractReasons = []string{
	"broker_managed", "cancelled", "data_left_behind", "data_unknown", "engine_error", "engine_too_old", "engine_unavailable",
	"evaluation_failed", "fenced", "image_unavailable", "internal", "interrupted",
	"invalid_config", "invalid_request", "job_failed", "job_required", "not_found",
	"ownership_conflict", "privilege_required", "request_id_reused", "review_changed",
	"secret_file_external", "secret_file_unavailable", "secret_files_unsupported",
	"secret_unavailable", "snapshot_failed", "stack_blocked", "stack_busy", "state_unavailable", "timeout",
	"unhealthy", "unsupported", "bind_conflict", "update_interrupted",
	"check_failed", "images_unknown",
	"stack_moving", "move_state", "copy_failed", "copy_differs",
	"file_refused", "read_failed",
}

func TestReasonCodesAreAContract(t *testing.T) {
	source, err := os.ReadFile("errors.go")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, m := range regexp.MustCompile(`\sReason = "([a-z_]+)"`).FindAllStringSubmatch(string(source), -1) {
		declared = append(declared, m[1])
	}
	sort.Strings(declared)
	want := append([]string(nil), contractReasons...)
	sort.Strings(want)
	if strings.Join(declared, " ") != strings.Join(want, " ") {
		t.Fatalf("the reasons in errors.go changed:\n have %v\n want %v", declared, want)
	}
}

// A consumer that does not know a newer reason treats it as invalid_config, as
// it always did, and still shows Detail.
func TestNewerInvalidConfigReasonsFallBack(t *testing.T) {
	for reason, base := range map[host.Reason]host.Reason{
		host.ReasonSecretUnavailable: host.ReasonInvalidConfig,
		host.ReasonDataLeftBehind:    host.ReasonInvalidConfig,
		host.ReasonInvalidConfig:     host.ReasonInvalidConfig,
		host.ReasonBindConflict:      host.ReasonBindConflict,
		host.ReasonEngineError:       host.ReasonEngineError,
	} {
		if got := reason.Base(); got != base {
			t.Errorf("%s.Base() = %s, want %s", reason, got, base)
		}
	}
}
