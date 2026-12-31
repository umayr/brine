package hostdeploy

import (
	"context"
	"errors"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
)

// A held person has access to chosen stacks. What a host or an engine says in its
// own words about one of them may name a container, a volume or a network of
// another, so they are given its codes and states, and none of the words.

// ownWords are the fields, of any message of a host's, that hold its own words,
// or list containers that are not the stack's.
var ownWords = map[protoreflect.Name]bool{
	"detail": true, "remedy": true, "message": true, "why": true, "error": true,
	"held": true, "diagnostics": true,
}

// Shown is m, a host's answer, as ctx's request may see it. m is not changed.
func Shown[M proto.Message](ctx context.Context, m M) M {
	if !auth.Held(ctx) || !m.ProtoReflect().IsValid() {
		return m
	}
	out := proto.Clone(m).(M)
	unsay(out.ProtoReflect())
	return out
}

func unsay(m protoreflect.Message) {
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case ownWords[f.Name()]:
			m.Clear(f)
		case f.IsMap():
			if f.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, x protoreflect.Value) bool { unsay(x.Message()); return true })
			}
		case f.Message() == nil:
		case f.IsList():
			for i := range v.List().Len() {
				unsay(v.List().Get(i).Message())
			}
		default:
			unsay(v.Message())
		}
		return true
	})
}

// ShownRecord is rec as ctx's request may see it. rec is not changed. What of it
// cannot be read is left out rather than shown as it is.
func ShownRecord(ctx context.Context, rec *Record) *Record {
	if rec == nil || !auth.Held(ctx) {
		return rec
	}
	out := *rec
	out.decoded = nil
	out.OtherVolumes, out.HostRemovals = nil, nil
	if len(rec.Plan) > 0 {
		out.Plan = []byte("{}")
		if plan, err := PlanOf(rec); err == nil {
			if said, err := protojson.Marshal(Shown(ctx, plan)); err == nil {
				out.Plan = said
			}
		}
	}
	if len(rec.Result) > 0 {
		out.Result = nil
		if res := ResultOf(rec); res != nil {
			if said, err := protojson.Marshal(Shown(ctx, res)); err == nil {
				out.Result = said
			}
		}
	}
	return &out
}

// ShownError is err as ctx's request may see it: a refusal keeps its code.
func ShownError(ctx context.Context, err error) error {
	var refused *Refused
	if !auth.Held(ctx) || !errors.As(err, &refused) {
		return err
	}
	return &Refused{Refusal: Shown[*agentapi.Refusal](ctx, refused.Refusal)}
}
