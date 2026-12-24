package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DecodeStrict reads one JSON object into v and refuses a field v does not have.
// Its error names the field, under prefix, and holds no value from the request.
func DecodeStrict(r io.Reader, v any, prefix string) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	var wrong *json.UnmarshalTypeError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &wrong) && wrong.Field != "":
		kind := wrong.Type.Kind().String()
		if kind == "struct" {
			kind = "object"
		}
		return fmt.Errorf("%s%s: must be a %s", prefix, wrong.Field, strings.TrimPrefix(kind, "ptr "))
	}
	if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return fmt.Errorf("%s%s: unknown field", prefix, strings.Trim(field, `"`))
	}
	return errors.New("the body must be one JSON object")
}
