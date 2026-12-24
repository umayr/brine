package hostdeploy

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/umayr/brine/internal/agentapi"
)

// How much of a failed container's output is shown.
const (
	outputLines      = 20
	outputBytes      = 4 << 10
	outputReadBytes  = 1 << 20
	outputContainers = 3
	outputTimeout    = 5 * time.Second
)

// Output is a failed job or unready container of a request, and the last lines
// it wrote. Unavailable means they could not be read, which is not the same as
// none.
type Output struct {
	Kind, Name, Detail string
	Lines              []string
	Unavailable        bool
}

// Of names the resource, such as "job seed".
func (o Output) Of() string { return o.Kind + " " + o.Name }

// Output reads from the host the last lines of what failed to run or become
// ready in rec. Logs can hold secrets: they are for the owner who is looking
// now, and are never put in a record, the audit log, an event or an alert. A
// host that names no container, and a container that has since been removed,
// give no lines.
func (s *Service) Output(ctx context.Context, rec *Record) []Output {
	res := ResultOf(rec)
	var out []Output
	ctx, cancel := context.WithTimeout(ctx, outputTimeout)
	defer cancel()
	for _, r := range res.GetResources() {
		if r.GetState() != "failed" || r.GetReason() != "job_failed" && r.GetReason() != "unhealthy" {
			continue
		}
		o := Output{Kind: r.GetResource().GetKind(), Name: r.GetResource().GetName(), Detail: r.GetDetail()}
		if id := r.GetContainerId(); id != "" {
			lines, err := s.LastLines(ctx, rec.Host, id, outputLines, outputBytes)
			o.Lines, o.Unavailable = lines, err != nil
		}
		if out = append(out, o); len(out) == outputContainers {
			break
		}
	}
	return out
}

// LastLines reads the last lines of a container's log on a host: at most lines
// of them and size bytes, without terminal codes.
func (s *Service) LastLines(ctx context.Context, host, id string, lines uint32, size int) ([]string, error) {
	client, err := s.Dir.Client(host)
	if err != nil {
		return nil, err
	}
	stream, err := client.StreamContainerLogs(ctx, &agentapi.StreamContainerLogsRequest{ContainerId: id, Tail: lines})
	if err != nil {
		return nil, err
	}
	var data []byte
	cut := false
	for read := 0; ; {
		message, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return printable(data, cut), nil
		}
		if err != nil {
			return nil, err
		}
		// Stopping early would show lines that are not the last.
		if read += len(message.GetData()); read > outputReadBytes {
			return nil, errors.New("too much output")
		}
		if data = append(data, message.GetData()...); len(data) > size {
			data, cut = data[len(data)-size:], true
		}
	}
}

var terminalCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// printable splits output into lines without terminal codes or other control
// characters. cut says the start was dropped.
func printable(data []byte, cut bool) []string {
	text := strings.ToValidUTF8(terminalCodes.ReplaceAllString(string(data), ""), "�")
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if text == "" {
		return nil
	}
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for i, line := range lines {
		lines[i] = strings.Map(func(r rune) rune {
			if r != '\t' && unicode.IsControl(r) {
				return -1
			}
			return r
		}, line)
	}
	if cut && len(lines) > 0 {
		lines[0] = "…" + lines[0]
	}
	return lines
}
