package web

import (
	"bufio"
	"strings"
	"testing"
	"time"
)

// What a container prints cannot end a line, move the cursor or turn the text
// around, and a line is cut at its length.
func TestLogLinesAreCleanedAndCut(t *testing.T) {
	stamp := "2026-01-02T03:04:05.5Z "
	for name, tc := range map[string]struct{ in, want string }{
		"colour":          {"\x1b[31mred\x1b[0m", "red"},
		"title":           {"\x1b]0;other\x07after", "after"},
		"carriage return": {"real\r2026 db | forged\r", "real 2026 db | forged"},
		"separators":      {"a\u2028b\u0085c", "a b c"},
		"direction":       {"a\u202eb\u2066c", "abc"},
		"control":         {"a\x00\x08b\tc", "ab\tc"},
		"not text":        {"a\xffb", "a�b"},
	} {
		at, got, err := readLogLine(bufio.NewReader(strings.NewReader(stamp+tc.in+"\n")), true)
		if err != nil || got != tc.want || at.Nanosecond() != 5e8 {
			t.Errorf("%s: %q %v %v", name, got, at, err)
		}
	}
	r := bufio.NewReaderSize(strings.NewReader(stamp+strings.Repeat("é", maxLogLine)+"\nnext"), maxLogLine+64)
	if _, got, err := readLogLine(r, true); err != nil || len(got) > maxLogLine+len(logCut) || !strings.HasSuffix(got, logCut) || strings.Contains(got, "�") {
		t.Fatalf("long line: %d %v", len(got), err)
	}
	if _, got, err := readLogLine(r, true); err != nil || got != "next" {
		t.Fatalf("the line after a long one: %q %v", got, err)
	}
	// Where the engine gives no times, a time the container wrote is its text.
	if at, got, _ := readLogLine(bufio.NewReader(strings.NewReader(stamp+"own\n")), false); !at.IsZero() || got != stamp+"own" {
		t.Errorf("untimed: %v %q", at, got)
	}
}

func TestLogQueueOrdersSkipsAndCounts(t *testing.T) {
	var q logQueue
	base := time.Now().Add(-time.Hour)
	line := func(n int) logLine {
		return logLine{at: base.Add(time.Duration(n) * time.Second), timed: true, text: "x"}
	}
	q.push(line(3), time.Now())
	q.push(line(1), time.Now())
	q.push(line(2), time.Now())
	if got, _ := q.take(time.Now(), time.Minute, false); len(got) != 0 {
		t.Fatalf("taken before the hold: %v", got)
	}
	got, _ := q.take(time.Now().Add(time.Second), time.Second, false)
	if len(got) != 3 || !got[0].at.Before(got[1].at) || !got[1].at.Before(got[2].at) {
		t.Fatalf("order: %v", got)
	}
	// One that comes later is given when it comes.
	q.push(line(0), time.Now())
	if got, _ := q.take(time.Now(), 0, false); len(got) != 1 {
		t.Fatalf("late line: %v", got)
	}
	for i := range maxQueuedLines + 7 {
		q.push(line(i), time.Now())
	}
	if got, skipped := q.take(time.Now(), 0, true); len(got) != maxQueuedLines || skipped != 7 || q.bytes != 0 {
		t.Fatalf("bounded: %d lines, %d skipped, %d bytes", len(got), skipped, q.bytes)
	}
	long := logLine{text: strings.Repeat("x", maxQueuedBytes/4+1)}
	for range 5 {
		q.push(long, time.Now())
	}
	if got, skipped := q.take(time.Now(), 0, true); len(got) != 3 || skipped != 2 {
		t.Fatalf("bounded by size: %d lines, %d skipped", len(got), skipped)
	}
}
