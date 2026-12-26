package hostdeploy

import "errors"

// Worded is an error of Brine's own that says its fixed word, for journals, logs,
// alerts and callers of the API, where it is declared.
type Worded struct {
	word, words string
	apiOnly     bool
}

func (e *Worded) Error() string { return e.words }

// Is answers WordOf.
func (e *Worded) Is(target error) bool { return tells(target, e.word, e.apiOnly) }

func (e *Worded) forAPI() { e.apiOnly = true }

// NotSent is a refusal of a call that had sent its request to no host yet, so
// that nothing can have changed because of it. An error that is also returned
// once the request may be on its way, or of a request sent earlier, is not one:
// ErrNotReviewed, ErrNotFound, ErrUnreadable and ErrNotDeployable among them.
type NotSent struct{ Worded }

// NewNotSent declares such a refusal. word is "" where it has none of its own.
func NewNotSent(word, words string) error { return &NotSent{Worded{word: word, words: words}} }

// NewWorded declares an error that has a word but is not such a refusal, or is
// not known to be one.
func NewWorded(word, words string) error { return &Worded{word: word, words: words} }

// ForAPI keeps the word of an error just declared for a caller of the API, who
// can act on it: journals, logs and alerts say deploy_refused.
func ForAPI(err error) error {
	err.(interface{ forAPI() }).forAPI()
	return err
}

// WordOf is the first word in err that its reader is told, or "". api is for a
// caller of the API.
func WordOf(err error, api bool) string {
	sought := &wordSought{api: api}
	errors.Is(err, sought) // asks every error in err, until one says its word
	return sought.word
}

type wordSought struct {
	api  bool
	word string
}

func (*wordSought) Error() string { return "a fixed word" }

// tells is the Is of an error with a word.
func tells(target error, word string, apiOnly bool) bool {
	sought, ok := target.(*wordSought)
	if !ok || word == "" || apiOnly && !sought.api {
		return false
	}
	sought.word = word
	return true
}

// alsoError is an error that is another kind of error too, in its own words.
type alsoError struct {
	error
	kind error
}

func (e alsoError) Unwrap() []error { return []error{e.error, e.kind} }
