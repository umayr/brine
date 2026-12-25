package engine

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
	"strings"
)

// ReadPullProgress reads the progress of a pull, newline-delimited JSON records,
// to its end: what a reported error said, and whether it ended cleanly. A record
// it does not know makes completion uncertain; later reported errors still
// count. A clean end is no evidence that the image is in local inventory.
func ReadPullProgress(r io.Reader) (reported string, complete bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var seenProgress, unrecognized bool
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record struct {
			Status      string
			Error       string
			ErrorDetail struct{ Message string }
		}
		if json.Unmarshal([]byte(line), &record) != nil {
			unrecognized = true
			continue
		}
		if record.Error != "" || record.ErrorDetail.Message != "" {
			return cmp.Or(record.ErrorDetail.Message, record.Error), false
		}
		if record.Status != "" {
			seenProgress = true
		} else {
			unrecognized = true
		}
	}
	return "", seenProgress && !unrecognized && scanner.Err() == nil
}
