package deploys

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// A record holds a host's own words, which may name what another stack has. The
// web and the API read records by these, which give each as ctx's request may
// see it. Brine's own work reads them as they are.

// SeenRecords is [Service.Records] as ctx's request may see them.
func (s *Service) SeenRecords(ctx context.Context, id store.StackID) ([]*hostdeploy.Record, error) {
	records, err := s.Records(id)
	return shownRecords(ctx, records), err
}

// SeenRecord is one record of the stack.
func (s *Service) SeenRecord(ctx context.Context, id store.StackID, request string) (*hostdeploy.Record, error) {
	record, err := s.Requests.Store.Load(id, request)
	return hostdeploy.ShownRecord(ctx, record), err
}

// SeenAll are all records kept under the stack's name, of a deleted one too.
func (s *Service) SeenAll(ctx context.Context, id store.StackID) ([]*hostdeploy.Record, error) {
	records, err := s.Requests.Store.List(id)
	return shownRecords(ctx, records), err
}

// SeenSince are those made since born.
func (s *Service) SeenSince(ctx context.Context, id store.StackID, born time.Time) ([]*hostdeploy.Record, error) {
	records, err := s.Requests.Store.ListSince(id, born)
	return shownRecords(ctx, records), err
}

// SeenUnresolved is the request the stack sent that is still unresolved.
func (s *Service) SeenUnresolved(ctx context.Context, id store.StackID, born time.Time) (*hostdeploy.Record, error) {
	record, err := s.Requests.Store.UnresolvedSince(id, born)
	return hostdeploy.ShownRecord(ctx, record), err
}

func shownRecords(ctx context.Context, records []*hostdeploy.Record) []*hostdeploy.Record {
	for i, record := range records {
		records[i] = hostdeploy.ShownRecord(ctx, record)
	}
	return records
}
