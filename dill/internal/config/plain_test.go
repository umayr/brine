package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestPlainReport(t *testing.T) {
	t.Parallel()
	const report = "–– Pkl Error ––\nType constraint `restart == \"on-failure\"` violated.\nValue: 3\n\n" +
		"    restart == \"on-failure\"\n    │       │\n    \"no\"    false\n\n" +
		"878 | restartRetries: Int(isBetween(0, 2147483647), restart == \"on-failure\")?\n      ^^^\n" +
		"at dill#Service.restartRetries (package://pkg.ushd.ca/dill@0.38.0#/dill.pkl, line 878)\n\n" +
		"4 | restartRetries = 3\n    ^\nat a#services[\"web.x\"].restartRetries (file:///p/a.pkl, line 4)\n\n" +
		"133 | renderer.renderDocument(value)\n      ^^^\nat pkl.base#Module.output.text (https://example.org/base.pkl#L133)\n\n" +
		"137 | text.encodeToBytes(\"UTF-8\")\n      ^^^\nat pkl.base#Module.output.bytes (https://example.org/base.pkl#L137)\n"
	got := plainReport(report)
	if !strings.Contains(got, "\nrestartRetries needs restart = \"on-failure\".\nValue: 3\n") || strings.Contains(got, "pkl.base") ||
		strings.Contains(got, "renderer") || !strings.Contains(got, "4 | restartRetries = 3\n    ^\nat a#services") || strings.Contains(got, "878 |") {
		t.Errorf("%s", got)
	}
	for source, want := range map[string]string{
		"isBetween(1, 65535)":                            "p must be from 1 to 65535.",
		"this >= 0.01":                                   "p must be at least 0.01.",
		"isDistinctBy((m) -> m.target)":                  "p has two entries with the same target.",
		`startsWith("/")`:                                "p must be a full path, which starts with a slash.",
		`this == "/" || !endsWith("/")`:                  "p must not end with a slash.",
		`!split("/").contains("..")`:                     "p must not have .. as a part of the path.",
		"hostIp == null":                                 "p cannot be used together with hostIp.",
		"maxSize != null":                                "p needs maxSize to be set.",
		`network != "host"`:                              `p cannot be used with network = "host".`,
		`!(network is ServiceNetwork)`:                   "p cannot be used with the network of another service.",
		`matches(Regex(#"[A-Za-z0-9][A-Za-z0-9_.-]+"#))`: "p may only have letters, digits, _, . and -, and starts with a letter or digit.",
		`matches(Regex(#"[a-z][a-z0-9-]{0,62}"#))`:       "p may only have lowercase letters, digits and -, starts with a lowercase letter, and has at most 63 characters.",
		`matches(Regex(#"[a-z0-9][a-z0-9-]{0,62}"#))`:    "p may only have lowercase letters, digits and -, starts with a lowercase letter or digit, and has at most 63 characters.",
		"own.rule(this)":                                 "Type constraint `own.rule(this)` violated.",
	} {
		if got := plainReport("Type constraint `" + source + "` violated.\n\nat dill#Port.p (x)"); !strings.HasPrefix(got, want+"\n") {
			t.Errorf("%s: %s", source, got)
		}
	}
	const entry = "Type constraint `!isEmpty` violated.\n\nat dill#Service.environment (package://pkg.ushd.ca/dill@0.38.0#/dill.pkl)\n\nat a#services[\"s\"].environment[\"\"] (y)\n\nat a#services[\"s\"].environment (y)"
	if got := plainReport(entry); !strings.HasPrefix(got, "an entry of environment must not be empty.\n") {
		t.Errorf("%s", got)
	}
	// A report of another layout stays as it is.
	unknown, err := os.ReadFile("../../testdata/pkl-diagnostics/unparseable.stderr")
	if err != nil || plainReport(string(unknown)) != string(unknown) {
		t.Errorf("%v %s", err, plainReport(string(unknown)))
	}
}

// The words are matched against the schema's own rules, so ask Pkl.
func TestRefusedNamesActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	const (
		secret = "secrets may only have lowercase letters, digits and -, starts with a lowercase letter, and has at most 63 characters."
		port   = "ports may only have lowercase letters, digits and -, starts with a lowercase letter or digit, and has at most 63 characters."
	)
	for body, want := range map[string]string{
		`secrets { ["my_secret"] {} }`:                       secret,
		`secrets { ["1st"] {} }`:                             secret,
		`secrets { ["` + strings.Repeat("a", 64) + `"] {} }`: secret,
		`ports { ["my_port"] { target = 80 } }`:              port,
	} {
		_, err := pklService(t, body)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "Type constraint") {
			t.Errorf("%s: %v", body, err)
		}
	}
}
