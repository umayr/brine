package engine

import (
	"strings"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/host"
)

// LoginAnswer reports whether an engine's error text is a definite
// authentication refusal. Anything unclear is not.
func LoginAnswer(text string) bool {
	text = strings.ToLower(text)
	for _, answer := range host.LoginAnswers {
		if strings.Contains(text, answer) {
			return true
		}
	}
	return false
}

// PullNeedsLogin is LoginAnswer for the error of an engine call.
func PullNeedsLogin(err error) bool {
	return err != nil && (cerrdefs.IsUnauthorized(err) || LoginAnswer(err.Error()))
}
