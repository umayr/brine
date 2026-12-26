package hostdeploy

import "errors"

// NotSent is a refusal of a call that had sent its request to no host yet, so
// that nothing can have changed because of it. An error that is also returned
// once the request may be on its way, or of a request sent earlier, is not one:
// ErrNotReviewed, ErrNotFound, ErrUnreadable and ErrNotDeployable among them.
type NotSent struct{ words string }

func (e *NotSent) Error() string { return e.words }

// NewNotSent declares such a refusal.
func NewNotSent(words string) error { return &NotSent{words} }

// named is an error with the fixed word that stands for it.
type named struct {
	error
	word    string
	apiOnly bool
}

func (e *named) Unwrap() error { return e.error }

func (e *named) Word(api bool) string {
	if e.apiOnly && !api {
		return ""
	}
	return e.word
}

// Named gives an error, where it is declared, the fixed word that journals, logs,
// alerts and callers of the API are told.
func Named(word string, err error) error { return &named{err, word, false} }

// NamedForAPI is Named with a word only for callers of the API, who can act on
// it: the others are told deploy_refused.
func NamedForAPI(word string, err error) error { return &named{err, word, true} }

// WordOf is the word of the first error in err that has one, or "". api is for a
// caller of the API.
func WordOf(err error, api bool) string {
	var e interface{ Word(api bool) string }
	if errors.As(err, &e) {
		return e.Word(api)
	}
	return ""
}

// alsoError is an error that is another kind of error too, in its own words.
type alsoError struct {
	error
	kind error
}

func (e alsoError) Unwrap() []error { return []error{e.error, e.kind} }
