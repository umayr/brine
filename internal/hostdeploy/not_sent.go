package hostdeploy

// NotSent is a refusal of a call that had sent its request to no host yet, so
// that nothing can have changed because of it. An error that is also returned
// once the request may be on its way, or of a request sent earlier, is not one:
// ErrNotReviewed, ErrNotFound, ErrUnreadable and ErrNotDeployable among them.
type NotSent struct{ words string }

func (e *NotSent) Error() string { return e.words }

// NewNotSent declares such a refusal.
func NewNotSent(words string) error { return &NotSent{words} }
