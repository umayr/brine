package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/git"
)

// gitIn runs Git in a repository as only a test does.
func gitIn(t *testing.T, repository, in string, args ...string) string {
	t.Helper()
	out, err := git.New().Isolated(t.Context(), repository, nil, strings.NewReader(in), args...)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A repository whose messages are only the JSON, as they were written before, is
// read, added to and listed.
func TestMessagesOfOneLine(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	first := keep(t, h, web, text("one"))
	second := keep(t, h, web, text("two"))
	repository := repositories(t, data)[0]

	var stream strings.Builder
	block := func(content string) { fmt.Fprintf(&stream, "data %d\n%s\n", len(content), content) }
	stream.WriteString("reset refs/heads/main\n")
	for i, v := range []Version{first, second} {
		message, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&stream, "commit refs/heads/main\ncommitter Brine <brine@localhost> %d +0000\n", v.At.Unix())
		block(string(message))
		for name, f := range text([]string{"one", "two"}[i]) {
			fmt.Fprintf(&stream, "M 100644 inline %s\n", name)
			block(string(f.Content))
		}
	}
	stream.WriteString("done\n")
	gitIn(t, repository, "", "update-ref", "-d", branch)
	gitIn(t, repository, stream.String(), "fast-import", "--quiet", "--done")

	reads(t, h, web, 1, text("one"))
	third := keep(t, h, web, text("three"))
	if got := numbers(t, h, web); fmt.Sprint(got) != "[3 2 1]" || third.Number != 3 {
		t.Fatal(got)
	}
	reads(t, h, web, 2, text("two"))
	list, err := h.List(t.Context(), web, 0, -1)
	if err != nil || !same(list[1], second) || list[0].Changed != 1 || list[2].Changed != 2 {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestACommitSaysWhoInItsFirstLine(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	for i, c := range []struct {
		name, want string
	}{
		{"admin", "Saved in the browser by admin"},
		{"eve\n\n{\"number\":9}\r\n", `Saved in the browser by eve {"number":9}`},
		{"a\u2028b\x00c\u202ed", "Saved in the browser by a b c d"},
		{strings.Repeat("é", 4000), "Saved in the browser by " + strings.Repeat("é", maxSummaryName) + "…"},
		{"\n\t", "Saved in the browser"},
	} {
		h.Name = func(string) string { return c.name }
		v := keep(t, h, web, text(c.name+"."))
		message := gitIn(t, repositories(t, data)[0], "", "log", "--format=%B", "-1", branch)
		lines := strings.Split(strings.TrimRight(message, "\n"), "\n")
		if len(lines) != 3 || lines[0] != c.want || lines[1] != "" || !json.Valid([]byte(lines[2])) {
			t.Errorf("%d: %q", i, lines)
		}
		if list, err := h.List(t.Context(), web, 0, 1); err != nil || !same(list[0], v) {
			t.Errorf("%d: %+v %v", i, list, err)
		}
	}
	for how, want := range map[How]string{API: "Saved through the API by x", Agent: "An agent's draft, accepted by x",
		UpdateRule: "Changed by the update rule by x", Restore: "Version 3 restored by x", Outside: "Changed outside Brine by x"} {
		got, err := message(Version{How: how, From: 3}, "x")
		if first, _, _ := strings.Cut(string(got), "\n"); err != nil || first != want {
			t.Errorf("%s: %q %v", how, first, err)
		}
	}
}

func pktLine(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }

func TestFetchSendsOnlyWhatMainReaches(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	if _, err := h.Advertise(t.Context(), web, "version=2"); !errors.Is(err, ErrNoHistory) {
		t.Fatal(err)
	}
	keep(t, h, web, text("one"))
	repository := repositories(t, data)[0]
	old := strings.TrimSpace(gitIn(t, repository, "", "rev-parse", branch))
	keep(t, h, web, text("two"))
	// Another branch is neither advertised nor given.
	gitIn(t, repository, "commit refs/heads/other\ncommitter a <a@example.com> 0 +0000\ndata 1\nx\ndone\n", "fast-import", "--quiet", "--done")
	other := strings.TrimSpace(gitIn(t, repository, "", "rev-parse", "refs/heads/other"))

	said, err := h.Advertise(t.Context(), web, "")
	if err != nil || !strings.Contains(string(said), "refs/heads/main") || strings.Contains(string(said), "other") || strings.Contains(string(said), other) {
		t.Fatalf("%q %v", said, err)
	}
	for _, protocol := range []string{"version=3", "version=2:x=1", "GIT_DIR=/"} {
		if _, err := h.Advertise(t.Context(), web, protocol); !errors.Is(err, git.ErrProtocol) {
			t.Error(protocol, err)
		}
	}
	fetch := func(want string) (string, error) {
		body := pktLine("command=fetch\n") + "0001" + pktLine("want "+want+"\n") + pktLine("done\n") + "0000"
		answer, err := h.Fetch(t.Context(), web, "version=2", []byte(body))
		if err != nil {
			return "", err
		}
		defer answer.Close()
		out, err := io.ReadAll(answer)
		return string(out), err
	}
	if got, err := fetch(old); err != nil || !strings.Contains(got, "PACK") {
		t.Fatal(got, err)
	}
	for _, want := range []string{other, strings.Repeat("0", 40), "main", strings.ToUpper(old)} {
		if _, err := fetch(want); !errors.Is(err, ErrGone) {
			t.Error(want, err)
		}
	}
	for _, body := range []string{"00", "zzzz", "0003", "0009a", pktLine("want-ref refs/heads/main\n"), pktLine("command=object-info\n")} {
		if _, err := h.Fetch(t.Context(), web, "version=2", []byte(body)); !errors.Is(err, ErrNotFetch) {
			t.Errorf("%q: %v", body, err)
		}
	}
	// The files an answer is written to have no name.
	left, err := filepath.Glob(filepath.Join(data, "history", "fetch-*"))
	if err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	// What was cleared is not sent any more.
	if err := h.Clear(t.Context(), web); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(old); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
	if _, err := os.Stat(repository); err == nil {
		t.Fatal("the old repository is still there")
	}
}
