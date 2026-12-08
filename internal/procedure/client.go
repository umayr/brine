// Package procedure calls an operator-provisioned local runner. The protocol
// carries a revision and an idempotency key, never a module, path or credential.
package procedure

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"time"
)

type State string

const (
	Unknown          State = "unknown"
	Succeeded        State = "succeeded"
	Failed           State = "failed"
	Rejected         State = "rejected"
	Running          State = "running"
	Absent           State = "absent"
	InspectedUnknown State = "inspected_unknown"
)

// SlotID binds a durable schedule identity to its local-date slot. Editing
// the revision must not generate a second run for that same schedule/slot.
func SlotID(schedule, slot string) string {
	b, _ := json.Marshal([3]string{"brine.procedure.slot.v1", schedule, slot})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type Client struct{ Socket string }

func (c Client) Run(ctx context.Context, id, revision string, expires time.Time) (State, error) {
	return c.call(ctx, "run", id, revision, expires.Unix())
}
func (c Client) Status(ctx context.Context, id, revision string) (State, error) {
	return c.call(ctx, "status", id, revision, 0)
}
func digest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func (c Client) call(ctx context.Context, op, id, revision string, expires int64) (State, error) {
	if !filepath.IsAbs(c.Socket) || !digest(id) || !digest(revision) {
		return Rejected, errors.New("invalid local Procedure grant")
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	conn, e := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
	if e != nil {
		return Unknown, errors.New("Procedure runner unavailable")
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return Unknown, errors.New("runner deadline unavailable")
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := struct {
		Version  int    `json:"version"`
		Op       string `json:"op"`
		ID       string `json:"id"`
		Revision string `json:"revision"`
		Expires  int64  `json:"expires,omitempty"`
	}{1, op, id, revision, expires}
	if e = json.NewEncoder(conn).Encode(req); e != nil {
		return Unknown, errors.New("Procedure submission unconfirmed")
	}
	b, e := io.ReadAll(io.LimitReader(conn, 513))
	if e != nil || len(b) > 512 {
		return Unknown, errors.New("Procedure receipt unavailable")
	}
	// Parse exactly two unique fields; never turn an ambiguous receipt into success.
	dec := json.NewDecoder(bytes.NewReader(b))
	start, e := dec.Token()
	if e == nil && start == json.Delim('{') {
		var version int
		var state State
		seen := map[string]bool{}
		for dec.More() {
			k, e := dec.Token()
			key, ok := k.(string)
			if e != nil || !ok || seen[key] {
				break
			}
			seen[key] = true
			switch key {
			case "version":
				e = dec.Decode(&version)
			case "state":
				e = dec.Decode(&state)
			default:
				e = errors.New("unknown field")
			}
			if e != nil {
				break
			}
		}
		end, e := dec.Token()
		if e == nil && end == json.Delim('}') && len(seen) == 2 && version == 1 && dec.Decode(new(any)) == io.EOF {
			switch state {
			case Unknown, Succeeded, Failed, Rejected, Running, InspectedUnknown:
				return state, nil
			case Absent:
				if op == "status" {
					return state, nil
				}
			}
		}
	}
	return Unknown, errors.New("invalid Procedure receipt")
}
