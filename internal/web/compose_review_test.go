package web

import (
	"reflect"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/dill"
)

// What has to be acted on is apart, and each file is named once over its notes.
func TestReviewSortsWhatIsShownAtOnce(t *testing.T) {
	c := composeResult{Stack: "shop", Running: true, Quadlet: true, Result: host.ComposeResult{
		Volumes: []string{"systemd-data"},
		Quadlet: &host.Quadlet{Lacks: []string{"the secret key of web"}},
		Notes: []string{dill.PodmanOnDocker, "web.container: AutoUpdate on line 3 is left out.", "The volume v must exist.",
			"web: /srv gets no new SELinux label.", "db.container: left out of [Service]."},
	}}
	c.review()
	if len(c.Warnings) != 3 {
		t.Errorf("warnings: %+v", c.Warnings)
	}
	var files []string
	for _, g := range c.Groups {
		files = append(files, g.File)
	}
	if want := []string{"", "web.container", "db.container"}; !reflect.DeepEqual(files, want) {
		t.Errorf("files %q, want %q", files, want)
	}
	if want := []string{"AutoUpdate on line 3 is left out.", "/srv gets no new SELinux label."}; !reflect.DeepEqual(c.Groups[1].Notes, want) {
		t.Errorf("notes of web: %q", c.Groups[1].Notes)
	}
	// Two about the volumes and names, one with no file, three of files and one about Plan.
	if c.NotesTitle != "7 notes on the conversion" {
		t.Error(c.NotesTitle)
	}
}
