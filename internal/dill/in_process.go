package dill

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/umayr/brine/dill/host"
)

// validateInProcess checks the file at pklPath, or text in its place, with
// Dill's host package inside Brine. It answers as Validate and ValidateContent
// do: nil, an *EvaluatorError, or an error with Dill's message. A valid recipe's
// job names come with it.
//
// The project is the file's own folder, the one Brine uploads to an agent, and
// evaluation is confined to it as an agent's is: an import from outside the
// folder fails here although the dill program allows it.
func (r *Runner) validateInProcess(ctx context.Context, pklPath string, text *string) ([]string, error) {
	if r.ResolveStack == nil {
		return nil, errors.New("deployment identity unavailable")
	}
	stack, err := r.ResolveStack(pklPath)
	if err != nil || stack == "" {
		return nil, errors.New("deployment identity unavailable")
	}
	var variables map[string]string
	if r.Variables != nil {
		if variables, err = r.Variables.Effective(stack); err != nil {
			return nil, errors.New("configuration variables unavailable")
		}
	}
	recipe := host.Recipe{Root: filepath.Dir(pklPath), Entrypoint: filepath.Base(pklPath), Variables: variables}
	// Container names are checked against the name Brine deploys the stack
	// as, which the dill program gets from -p.
	options := *r.InProcess
	options.Stack = stack
	result, err := host.Validate(ctx, options, recipe, text)
	if err != nil {
		var failed *host.Error
		if errors.As(err, &failed) {
			if outside, ok := OutsideFolder(failed.Detail, recipe.Root); ok {
				return nil, errors.New(outside)
			}
		}
		return nil, inProcessError("validate", err)
	}
	if result.Valid {
		return result.Jobs, nil
	}
	message := result.Detail
	if message == "" {
		message = "invalid configuration"
	}
	if outside, ok := OutsideFolder(message, recipe.Root); ok {
		return nil, errors.New(outside)
	}
	if result.Reason == host.ReasonEvaluationFailed && len(result.Diagnostics) > 0 {
		diagnostics := make([]Diagnostic, 0, len(result.Diagnostics))
		for _, d := range result.Diagnostics {
			diagnostics = append(diagnostics, Diagnostic{File: d.File, Line: d.Line, Column: d.Column, Message: d.Message})
		}
		return nil, &EvaluatorError{Message: message, Diagnostics: diagnostics}
	}
	return nil, errors.New(message)
}

// formatInProcess formats text with Dill's host package inside Brine, as Fmt
// does with the dill program.
func (r *Runner) formatInProcess(ctx context.Context, text string) (string, error) {
	formatted, err := host.Format(ctx, *r.InProcess, text)
	if err != nil {
		return "", inProcessError("format", err)
	}
	return formatted, nil
}

// inProcessError turns a call that could not run into Brine's words; verb is
// validate or format. Detail is Dill's, with configuration values already
// removed.
func inProcessError(verb string, err error) error {
	var failed *host.Error
	if !errors.As(err, &failed) {
		return fmt.Errorf("Dill could not %s", verb)
	}
	switch failed.Reason {
	case host.ReasonEvaluationFailed:
		if failed.Detail != "" {
			return errors.New(failed.Detail)
		}
	case host.ReasonTimeout:
		return fmt.Errorf("Dill took too long to %s", verb)
	case host.ReasonCancelled:
		return fmt.Errorf("stopped before Dill could %s", verb)
	case host.ReasonInvalidRequest:
		if failed.Detail != "" {
			return fmt.Errorf("Dill cannot %s this file: %s", verb, failed.Detail)
		}
	}
	if failed.Detail != "" {
		return fmt.Errorf("Dill could not %s: %s", verb, failed.Detail)
	}
	return fmt.Errorf("Dill could not %s (%s)", verb, failed.Reason)
}
