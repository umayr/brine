package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Part is a run of a merged file: Text that is settled, or both sides of a place
// where the two changes meet.
type Part struct {
	Conflict     bool
	Text         string
	Mine, Theirs string
}

var errMerge = errors.New("Git could not merge the files")

// Merge puts what theirs changed of base onto mine, line by line, as git
// merge-file does. Every text comes out with its lines ended by one newline.
func (r *Runner) Merge(ctx context.Context, base, mine, theirs string) ([]Part, error) {
	dir, err := os.MkdirTemp("", "brine-merge-*")
	if err != nil {
		return nil, errMerge
	}
	defer os.RemoveAll(dir)
	// A marker is longer than any run of its character that begins a line of the
	// texts, so no line of theirs is taken for one.
	marker := 7
	for name, text := range map[string]string{"base": base, "mine": mine, "theirs": theirs} {
		text = Lines(text)
		for line := range strings.Lines(text) {
			if c := line[0]; c == '<' || c == '=' || c == '>' {
				marker = max(marker, len(line)-len(strings.TrimLeft(line, string(c)))+1)
			}
		}
		if os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600) != nil {
			return nil, errMerge
		}
	}
	cmd := exec.CommandContext(ctx, r.Binary, "merge-file", "-p", fmt.Sprintf("--marker-size=%d", marker), "mine", "base", "theirs")
	cmd.Dir = dir
	// Nobody's settings change what the markers hold.
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	out, err := cmd.Output()
	// The exit status counts the conflicts, up to 127.
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 1 || exit.ExitCode() > 127) {
		return nil, errMerge
	}
	return parts(string(out), marker), nil
}

// Lines ends every line of text, the last one too, with one newline.
func Lines(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text
}

func parts(merged string, marker int) (out []Part) {
	ours := strings.Repeat("<", marker) + " "
	middle := strings.Repeat("=", marker) + "\n"
	end := strings.Repeat(">", marker) + " "
	var now Part
	side := &now.Text
	flush := func() {
		if now.Conflict || now.Text != "" {
			out = append(out, now)
		}
		now = Part{}
	}
	for line := range strings.Lines(merged) {
		switch {
		case !now.Conflict && strings.HasPrefix(line, ours):
			flush()
			now.Conflict, side = true, &now.Mine
		case now.Conflict && line == middle:
			side = &now.Theirs
		case now.Conflict && strings.HasPrefix(line, end):
			flush()
			side = &now.Text
		default:
			*side += line
		}
	}
	flush()
	return out
}
