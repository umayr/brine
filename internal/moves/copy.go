package moves

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// transfer streams one item from the old host to the new one. It holds one chunk
// at a time: the next is read once the new host has taken the last. An error of the
// host with the ID old says so.
func transfer(ctx context.Context, old string, from, to agentapi.HostServiceClient, ref *agentapi.MoveItemRef, progress func(uint64)) error {
	ctx, alive, stop := watch(ctx)
	defer stop()
	in, err := from.ReadMoveData(ctx, &agentapi.ReadMoveDataRequest{Item: ref})
	if err != nil {
		return on(old, err)
	}
	out, err := to.WriteMoveData(ctx)
	if err != nil {
		return err
	}
	send := func(m *agentapi.WriteMoveDataRequest) error {
		err := out.Send(m)
		if errors.Is(err, io.EOF) { // the new host has answered already
			_, err = written(out, ref)
			if err == nil {
				err = &Reason{Code: "answer_unexpected", Detail: "the new host took the copy for complete before its end"}
			}
		}
		return err
	}
	if err := send(&agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_Begin{Begin: ref}}); err != nil {
		return err
	}
	var bytes uint64
	for {
		m, err := in.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) { // without an end it is no copy
				err = io.ErrUnexpectedEOF
			}
			return on(old, err)
		}
		alive()
		switch {
		case m.GetRefusal() != nil:
			return on(old, &hostdeploy.Refused{Refusal: m.GetRefusal()})
		case m.GetEnd() != nil:
			if err := send(&agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_End{End: m.GetEnd()}}); err != nil {
				return err
			}
			_, err := written(out, ref)
			return err
		}
		if err := send(&agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_Chunk{Chunk: m.GetChunk()}}); err != nil {
			return err
		}
		bytes += uint64(len(m.GetChunk()))
		progress(bytes)
	}
}

func written(out agentapi.HostService_WriteMoveDataClient, ref *agentapi.MoveItemRef) (*agentapi.MoveState, error) {
	answer, err := out.CloseAndRecv()
	if err != nil {
		return nil, err
	}
	return stateOf(answer.GetAnswer(), ref.GetMoveId(), "marked")
}

// verify has the new host read an item back and compare it.
func verify(ctx context.Context, to agentapi.HostServiceClient, ref *agentapi.MoveItemRef, progress func(uint64)) error {
	ctx, alive, stop := watch(ctx)
	defer stop()
	in, err := to.VerifyMoveData(ctx, &agentapi.VerifyMoveDataRequest{Item: ref})
	if err != nil {
		return err
	}
	for {
		m, err := in.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
		alive()
		if m.GetAnswer() != nil {
			_, err := stateOf(m.GetAnswer(), ref.GetMoveId(), "marked")
			return err
		}
		progress(m.GetReadBytes())
	}
}

// watch ends a copy in which nothing moves, should a host not do so itself.
func watch(ctx context.Context) (_ context.Context, alive, stop func()) {
	const limit = agentapi.MoveStall + time.Minute
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(limit, cancel)
	return ctx, func() { timer.Reset(limit) }, func() { timer.Stop(); cancel() }
}

// measuring shows what the survey reads.
func (s *Service) measuring(stack string, i *agentapi.MoveItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.live[stack]; l != nil {
		*l = Live{Item: i.GetName(), Bytes: i.GetSizeBytes()}
	}
}

// progress shows how far the copy of an item is, or with reading its comparison.
func (s *Service) progress(stack string, item Item, reading bool) func(uint64) {
	return func(bytes uint64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		l := s.live[stack]
		if l == nil {
			return
		}
		if l.since.IsZero() {
			l.since = s.now()
		}
		if l.Item != item.Name || l.Reading != reading || bytes < l.Bytes {
			l.Item, l.Reading, l.Bytes = item.Name, reading, 0
		}
		l.moved += bytes - l.Bytes
		l.Bytes, l.Trouble = bytes, ""
	}
}

// remaining is how long the copies still take at the speed so far, or 0 while
// that says little. Everything is written once and read back once.
func remaining(m Move, l Live, now time.Time) time.Duration {
	took := now.Sub(l.since)
	if m.Step != Copy || l.since.IsZero() || took < 15*time.Second || l.moved < 16<<20 {
		return 0
	}
	var left uint64
	for _, i := range m.Items {
		if i.Size == nil {
			return 0
		}
		todo := 2 * *i.Size
		switch {
		case i.State == "verified":
			todo = 0
		case i.State == "written":
			todo = *i.Size
		}
		if i.Name == l.Item {
			todo -= min(todo, l.Bytes)
		}
		left += todo
	}
	return time.Duration(float64(left) / float64(l.moved) * float64(took))
}
