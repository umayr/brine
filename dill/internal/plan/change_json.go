package plan

import (
	"encoding/json"
	"errors"
)

// ChangeKind is written as a string in the plan's JSON. Decode the same closed
// vocabulary, never numbers or unknown defaults.
func (k *ChangeKind) UnmarshalJSON(raw []byte) error {
	var name string
	if k == nil || json.Unmarshal(raw, &name) != nil {
		return errors.New("invalid plan change kind")
	}
	var value ChangeKind
	switch name {
	case "create":
		value = KindCreate
	case "recreate":
		value = KindRecreate
	case "restart":
		value = KindRestart
	case "remove":
		value = KindRemove
	case "noop":
		value = KindNoop
	default:
		return errors.New("invalid plan change kind")
	}
	*k = value
	return nil
}
