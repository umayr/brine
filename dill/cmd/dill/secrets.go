package main

import (
	"errors"
	"io"

	"github.com/sirupsen/logrus"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/log"
)

func hasSecretGrants(c *config.DillConfig) bool {
	return config.HasSecretDeclarations(c)
}

// One CLI invocation owns the diagnostic scope. Successful evaluation can
// reveal grants after parsing; cleanup still needs fixed errors/log suppression
// without acquiring bindings, policy or source availability.
type secretDiagnostics struct {
	safe    bool
	restore func()
}

func (d *secretDiagnostics) enable() {
	if d != nil && !d.safe {
		d.safe = true
		d.restore = silenceSecretLogs()
	}
}
func (d *secretDiagnostics) close() {
	if d != nil && d.restore != nil {
		d.restore()
	}
}

func (o commandOptions) secretMode() bool {
	return o.SafeSecrets || (o.secretDiagnostics != nil && o.secretDiagnostics.safe)
}

// CLI execution is single-command scoped. Both Dill and SDK diagnostics are
// silenced before evaluating any secret-enabled input, including debug mode.
func silenceSecretLogs() func() {
	restore := logger.Suppress()
	l := logrus.StandardLogger()
	old := l.Out
	l.SetOutput(io.Discard)
	return func() { l.SetOutput(old); restore() }
}
func fixedSecretError(err error) error {
	if err != nil && !errors.Is(err, errPlanHasChanges) {
		return config.ErrSecretUnavailable
	}
	return err
}

func validateTrustedStack(o commandOptions, c *config.DillConfig) error {
	if c == nil {
		return config.ErrSecretUnavailable
	}
	if (o.secretMode() || hasSecretGrants(c)) && (o.StackNameSet || o.StackName != "") && (o.StackName == "" || (c.Name != "" && c.Name != o.StackName)) {
		return config.ErrSecretUnavailable
	}
	return nil
}

type discardPullSink struct{}

func (discardPullSink) Write(p []byte) (int, error) { return len(p), nil }
func (discardPullSink) Begin()                      {}
func (discardPullSink) Done()                       {}
func secretPullSink(string) dag.PullSink            { return discardPullSink{} }
