package dill

import (
	"unicode"
	"unicode/utf8"
)

// StatusError is one reason code and fixed message from a failed operation.
type StatusError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	maxStatusErrors       = 8
	maxStatusErrorCode    = 64
	maxStatusErrorMessage = 200
)

// ValidStatusErrors accepts only the bounded shape Dill sends: 1 to 8 entries,
// an upper-case code and a printable message of at most 200 bytes.
func ValidStatusErrors(errs []StatusError) bool {
	if len(errs) == 0 || len(errs) > maxStatusErrors {
		return false
	}
	for _, e := range errs {
		if e.Code == "" || len(e.Code) > maxStatusErrorCode || len(e.Message) > maxStatusErrorMessage || !utf8.ValidString(e.Message) {
			return false
		}
		for i := 0; i < len(e.Code); i++ {
			c := e.Code[i]
			if !(c >= 'A' && c <= 'Z' || (i > 0 && (c >= '0' && c <= '9' || c == '_'))) {
				return false
			}
		}
		for _, r := range e.Message {
			if !unicode.IsPrint(r) {
				return false
			}
		}
	}
	return true
}
