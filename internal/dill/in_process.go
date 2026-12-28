package dill

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/store"
)

// stackOf is the recipe's stack, the name it is deployed as and the variables
// it is evaluated with.
func (r *Runner) stackOf(pklPath string) (store.StackID, string, map[string]string, error) {
	unavailable := errors.New("deployment identity unavailable")
	if r.ResolveStack == nil {
		return "", "", nil, unavailable
	}
	id, stack, err := r.ResolveStack(pklPath)
	if err != nil || id == "" || stack == "" {
		return "", "", nil, unavailable
	}
	var variables map[string]string
	if r.Variables != nil {
		if variables, err = r.Variables.Effective(id); err != nil {
			return "", "", nil, errors.New("configuration variables unavailable")
		}
	}
	return id, stack, variables, nil
}

// evaluate checks the copy with Dill's host package inside Brine. Its messages
// name the project's files within it, and never where the copy is.
//
// The project is the file's own folder, the one Brine uploads to an agent, and
// evaluation is confined to it as an agent's is, but for modules of the stack's
// Git repository: any other import from outside the folder fails here although
// the dill program allows it.
func (c *Copy) evaluate(ctx context.Context, text *string) (host.Validation, error) {
	recipe, err := c.recipe(ctx, text)
	if err != nil {
		return host.Validation{}, err
	}
	// Container names are checked against the name Brine deploys the stack
	// as, which the dill program gets from -p.
	options := *c.runner.InProcess
	options.Stack, options.MemoryLimit = c.stack, c.memory
	result, err := host.Validate(ctx, options, recipe, text)
	if err != nil {
		return result, inFolder(err, c.root, c.folder)
	}
	inside := strings.NewReplacer("file://"+(&url.URL{Path: c.root}).EscapedPath()+"/", "", "file://"+c.root+"/", "", c.root+"/", "", c.root, c.folder)
	result.Detail = inside.Replace(result.Detail)
	for i := range result.Diagnostics {
		result.Diagnostics[i].Message = inside.Replace(result.Diagnostics[i].Message)
	}
	return result, nil
}

// inFolder puts a check that could not run in Brine's words. root is what was
// evaluated and folder what it stands for.
func inFolder(err error, root, folder string) error {
	if failed, ok := errors.AsType[*host.Error](err); ok {
		failed = &host.Error{Reason: failed.Reason, Detail: strings.ReplaceAll(failed.Detail, root, folder)}
		if outside, ok := OutsideFolder(failed.Detail, folder); ok {
			return errors.New(outside)
		}
		return inProcessError("validate", failed)
	}
	return inProcessError("validate", err)
}

// answer is what Validate says about a recipe in folder that Dill looked at.
func answer(result host.Validation, folder string) ([]string, error) {
	if result.Valid {
		return result.Jobs, nil
	}
	message := result.Detail
	if message == "" {
		message = "invalid configuration"
	}
	if outside, ok := OutsideFolder(message, folder); ok {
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
