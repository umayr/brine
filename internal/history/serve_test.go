package history

import (
	"errors"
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
		said := gitIn(t, repositories(t, data)[0], "", "log", "--format=%B", "-1", branch)
		if strings.TrimRight(said, "\n") != c.want {
			t.Errorf("%d: %q", i, said)
		}
		if list, err := h.List(t.Context(), web, 0, 1); err != nil || !same(list[0], v) {
			t.Errorf("%d: %+v %v", i, list, err)
		}
	}
	for how, want := range map[How]string{API: "Saved through the API by x", Agent: "An agent's draft, accepted by x",
		UpdateRule: "Changed by the update rule by x", Restore: "Version 3 restored by x", Outside: "Changed outside Brine by x"} {
		if got := string(message(Version{How: how, From: 3}, "x")); got != want+"\n" {
			t.Errorf("%s: %q", how, got)
		}
	}
}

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
