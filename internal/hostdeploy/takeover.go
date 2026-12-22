package hostdeploy

import (
	"context"
	"errors"
	"slices"
)

// ErrNoTakeOver refuses a request that names volumes to take over where the
// host asks for no take-over: what the caller saw is not what is there now.
var ErrNoTakeOver = errors.New("the host has no existing volumes to take over now")

type takeOverKey struct{}

// WithTakeOverVolumes marks the requests made under ctx as confirming a
// take-over of exactly these volumes, which the caller read in a refusal. Only
// the API's owner routes set it, from a field of the request: nothing
// automatic has names to send. No names confirm nothing.
func WithTakeOverVolumes(ctx context.Context, volumes []string) context.Context {
	if len(volumes) == 0 {
		return ctx
	}
	return context.WithValue(ctx, takeOverKey{}, slices.Sorted(slices.Values(volumes)))
}

// TakeOverVolumes are the volumes ctx confirms, sorted, and nil for none.
func TakeOverVolumes(ctx context.Context) []string {
	volumes, _ := ctx.Value(takeOverKey{}).([]string)
	return volumes
}

// ConfirmTakeOver is NeedsTakeOver, passed where ctx names exactly the volumes
// the record would take over. Volumes that could not be read are never
// confirmed, and neither is a take-over of containers alone, which names none.
func (r *Record) ConfirmTakeOver(ctx context.Context) error {
	named := TakeOverVolumes(ctx)
	switch {
	case named == nil:
		return r.NeedsTakeOver()
	case !r.TakeOver:
		return ErrNoTakeOver
	case r.VolumesUnknown || !slices.Equal(named, r.TakeOverVolumes):
		return r.NeedsTakeOver()
	}
	return nil
}
