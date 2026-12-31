package hostdeploy

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadProjectBoundsWhatItReads(t *testing.T) {
	read := func(sizes ...int) (Project, error) {
		var names []string
		files := map[string]string{"compose.pkl": ""}
		for i, size := range sizes {
			files[string(rune('a'+i))] = strings.Repeat("x", size)
		}
		for name := range files {
			names = append(names, name)
		}
		return ReadProject(Source{Archive: func() (io.ReadCloser, error) {
			return ArchiveFiles(names, func(name string) (string, error) { return files[name], nil })
		}}, "compose.pkl")
	}
	const part = MaxProject / 4
	if p, err := read(part, part, part, part); err != nil || len(p.Content) != 5 {
		t.Fatal("at the bound:", len(p.Content), err)
	}
	// Each file is within its own bound; together they are not.
	if _, err := read(part, part, part, part, 1); !errors.Is(err, ErrProjectTooLarge) {
		t.Fatal("over the bound:", err)
	}
	// A file that is not kept counts too.
	if _, err := read(MaxProject + 1); !errors.Is(err, ErrProjectTooLarge) {
		t.Fatal("one large file:", err)
	}
}
