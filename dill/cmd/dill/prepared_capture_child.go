package main

import (
	"context"
	"io"

	"github.com/umayr/brine/dill/internal/prepared"
)

// runPreparedCaptureChild is a combined-binary private subprocess entrypoint.
// It publishes only validated bound evidence; the named read-only profile
// prohibits engine mutations, but retains normal coordination metadata.
func runPreparedCaptureChild(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, prepared.MaxRecordBytes+1))
	if err != nil {
		return protocolExit{2}
	}
	owned, err := prepared.DecodeCaptureOwnership(raw)
	if err != nil {
		return protocolExit{2}
	}
	bound, err := captureNamedPreparedUpdate(ctx, args, owned)
	if err != nil {
		return err
	}
	body, err := prepared.EncodeCaptureUpdate(bound)
	if err != nil {
		return protocolExit{1}
	}
	if n, err := out.Write(body); err != nil || n != len(body) {
		return protocolExit{1}
	}
	return nil
}
