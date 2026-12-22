package prepared

import (
	"bytes"
	"encoding/json"

	"github.com/umayr/brine/dill/internal/operation"
)

// The combined agent and its private preparation subprocess exchange only
// canonical value-free ownership and bound action evidence. Neither document
// is a candidate record, a prepared approval, or permission to apply.
func EncodeCaptureOwnership(owned operation.ManagedExpectation) ([]byte, error) {
	if owned.Mode != "update" || len(owned.Resources) < 2 || len(owned.Resources) > maxServices+1 || !owned.Valid() {
		return nil, ErrEvidence
	}
	return encodeCapture(owned)
}

func DecodeCaptureOwnership(data []byte) (operation.ManagedExpectation, error) {
	var owned operation.ManagedExpectation
	if len(data) == 0 || len(data) > MaxRecordBytes || json.Unmarshal(data, &owned) != nil {
		return operation.ManagedExpectation{}, ErrEvidence
	}
	canonical, err := EncodeCaptureOwnership(owned)
	if err != nil || !bytes.Equal(canonical, data) {
		return operation.ManagedExpectation{}, ErrEvidence
	}
	return owned, nil
}

func EncodeCaptureUpdate(update BoundUpdate) ([]byte, error) {
	if !update.valid() || update.Target.Engine != "docker" {
		return nil, ErrEvidence
	}
	return encodeCapture(update)
}

func DecodeCaptureUpdate(data []byte) (BoundUpdate, error) {
	var update BoundUpdate
	if len(data) == 0 || len(data) > MaxRecordBytes || json.Unmarshal(data, &update) != nil {
		return BoundUpdate{}, ErrEvidence
	}
	canonical, err := EncodeCaptureUpdate(update)
	if err != nil || !bytes.Equal(canonical, data) {
		return BoundUpdate{}, ErrEvidence
	}
	return update, nil
}

func encodeCapture(value any) ([]byte, error) {
	out, err := json.Marshal(value)
	if err != nil || len(out) > MaxRecordBytes {
		return nil, ErrEvidence
	}
	return out, nil
}
