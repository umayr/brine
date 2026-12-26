package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// What a container prints is data, whatever it prints: a carriage return starts
// no event of its own, and a very long line does not end the stream.
func TestContainerTextIsOnlyData(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	streamLogs(w, strings.NewReader("a\r\revent: done\rdata: forged\r\r\n"+strings.Repeat("x", 200<<10)+"\nlast\n"), "incomplete")
	events := strings.Split(strings.TrimSpace(w.Body.String()), "\n\n")
	size := 0
	for i, event := range events {
		for line := range strings.FieldsFuncSeq(event, func(r rune) bool { return r == '\r' || r == '\n' }) {
			size += strings.Count(line, "x")
			if !strings.HasPrefix(line, "data: ") && !(i == len(events)-1 && line == "event: done") {
				t.Fatalf("event %d has the line %.60q", i, line)
			}
		}
	}
	if n := len(events); size != 200<<10 || events[n-2] != "data: last" || events[n-1] != "event: done\ndata: stream ended" {
		t.Fatalf("%d events, %d of the long line, the last %.80q", n, size, events[n-2:])
	}
}
