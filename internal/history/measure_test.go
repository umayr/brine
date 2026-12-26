package history

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// BenchmarkThousandVersions says what the history of a stack that was saved a
// thousand times costs. Run it once: go test -bench Thousand -benchtime 1x.
func BenchmarkThousandVersions(b *testing.B) {
	for b.Loop() {
		data := b.TempDir()
		h := open(b, data)
		// Ten files of about 4 KiB, of which a save changes one line of one.
		files := map[string]File{}
		for f := range 10 {
			var text strings.Builder
			for line := range 100 {
				fmt.Fprintf(&text, "setting%d_%d = \"some value %d\"\n", f, line, line*f)
			}
			files[fmt.Sprintf("file%d.pkl", f)] = File{Content: []byte(text.String())}
		}
		var saves []time.Duration
		for n := range 1000 {
			name := fmt.Sprintf("file%d.pkl", n%10)
			lines := strings.Split(string(files[name].Content), "\n")
			lines[n*7%100] = fmt.Sprintf("setting = \"changed by save %d\"", n)
			files[name] = File{Content: []byte(strings.Join(lines, "\n"))}
			start := time.Now()
			keep(b, h, web, files)
			saves = append(saves, time.Since(start))
		}
		slices.Sort(saves)
		took := func(name string, do func() error) {
			start := time.Now()
			if err := do(); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(time.Since(start).Microseconds())/1000, name)
		}
		b.ReportMetric(float64(saves[500].Microseconds())/1000, "ms/save-median")
		b.ReportMetric(float64(saves[950].Microseconds())/1000, "ms/save-95%")
		b.ReportMetric(float64(saves[999].Microseconds())/1000, "ms/save-most")
		took("ms/save-unchanged", func() error { keep(b, h, web, files); return nil })
		took("ms/list-newest", func() error { _, err := h.List(b.Context(), web, 0, 10); return err })
		took("ms/list-oldest", func() error { _, err := h.List(b.Context(), web, 990, 10); return err })
		took("ms/read-newest", func() error { _, _, err := h.Read(b.Context(), web, 1000); return err })
		took("ms/read-oldest", func() error { _, _, err := h.Read(b.Context(), web, 1); return err })
		size := int64(0)
		err := filepath.WalkDir(filepath.Join(data, "history"), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				var info os.FileInfo
				if info, err = d.Info(); err == nil {
					size += info.Size()
				}
			}
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(size)/1024, "KiB")
		took("ms/clear", func() error { return h.Clear(b.Context(), web) })
	}
}
